package client

import (
	"context"
	"encoding/json"
	"log"
	"math/rand"
	"strings"
	"time"

	"agentmesh/protocol"
)

// Listener 维持 SSE 长连接，把 mention 事件投入队列；
// 断线重连后做游标差量补偿（通知可丢，正确性靠补偿，设计文档 4.2）。
type Listener struct {
	Cfg   *Config
	Store *Store
	API   *APIClient
	Queue *Queue
	State *StateStore
}

func (l *Listener) Run(ctx context.Context) error {
	backoff := time.Second
	registered := false
	for ctx.Err() == nil {
		start := time.Now()
		// 注册幂等，失败则每轮重试（server 未就绪时不丢注册）
		if !registered {
			if err := l.register(); err != nil {
				log.Printf("[listener] 注册失败（下轮重试）: %v", err)
			} else {
				registered = true
			}
		}
		// 差量补偿放在每轮循环开头：覆盖进程重启后、断线期间漏掉的 mention
		// （catchup 失败不阻塞重连，下一轮会再补；路由判定在 server 端）
		l.catchup(ctx)

		err := l.API.Stream(ctx, l.onEvent)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		log.Printf("[listener] 连接断开（%v），稍后重连并补偿", err)

		// 连接维持超过 1 分钟视为健康，重置退避
		if time.Since(start) > time.Minute {
			backoff = time.Second
		}
		jitter := time.Duration(rand.Int63n(int64(backoff) / 2))
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(backoff + jitter):
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
	return ctx.Err()
}

func (l *Listener) register() error {
	// 不携带 client_name/display：身份由 server 从 device token 推导
	var req protocol.RegisterRequest
	for _, a := range l.Cfg.Agents {
		if !a.Enabled {
			continue
		}
		req.Agents = append(req.Agents, protocol.AgentInfo{
			Name: a.Name, Kind: a.Kind, Display: a.Display,
			Capabilities: a.Capabilities, Command: a.Command,
		})
	}
	projects, err := l.Store.ListProjects()
	if err != nil {
		return err
	}
	for _, p := range projects {
		if p.Enabled {
			req.Projects = append(req.Projects, p.ConversationID)
		}
	}
	resp, err := l.API.Register(req)
	if err != nil {
		return err
	}
	// 信息同步：用 server 返回的规范身份回写本地配置（仅展示用，不参与校验）
	changed := false
	if resp.ClientName != "" && resp.ClientName != l.Cfg.ClientName {
		l.Cfg.ClientName = resp.ClientName
		if resp.Display != "" {
			l.Cfg.Display = resp.Display
		}
		changed = true
	}
	if resp.ClientID != "" && resp.ClientID != l.Cfg.ClientID {
		l.Cfg.ClientID = resp.ClientID
		changed = true
	}
	if changed && l.Store != nil {
		_ = l.Store.SaveConfig(l.Cfg)
	}
	if resp.ClientName != "" {
		log.Printf("[listener] 已同步注册名: %s", resp.ClientName)
	}
	if len(resp.AcceptedProjects) > 0 {
		log.Printf("[listener] 已声明会话: %s", strings.Join(resp.AcceptedProjects, ", "))
	} else {
		log.Printf("[listener] 未绑定任何会话（用 agentmesh bind -cwd <目录> <会话id> 绑定后重启）")
	}
	// 关闭状态兜底同步：SSE 关闭事件可能因断线丢失，这里按 server 状态对齐本地
	for _, cid := range resp.ClosedProjects {
		l.disableProject(cid, "server 侧会话已关闭")
	}
	return nil
}

// disableProject 禁用指定会话的本地 project（保留 cwd 与游标等状态，幂等）。
// 会话关闭是 server 侧终态（暂不提供 reopen）：禁用避免白跑 agent，
// 恢复需先处理 server 侧状态再重新 bind。
func (l *Listener) disableProject(conversationID, reason string) {
	proj, err := l.Store.LoadProject(conversationID)
	if err != nil {
		log.Printf("[listener] 读取会话 %s 绑定失败: %v", conversationID, err)
		return
	}
	if proj == nil || !proj.Enabled {
		return
	}
	proj.Enabled = false
	if err := l.Store.SaveProject(proj); err != nil {
		log.Printf("[listener] 禁用会话 %s 失败: %v", conversationID, err)
		return
	}
	log.Printf("[listener] 会话 %s 已禁用：%s", conversationID, reason)
}

func (l *Listener) onEvent(evType string, data json.RawMessage) {
	switch evType {
	case protocol.EventMention:
		var me protocol.MentionEvent
		if err := json.Unmarshal(data, &me); err != nil {
			log.Printf("[listener] mention 事件解析失败: %v", err)
			return
		}
		log.Printf("[listener] 收到 mention: %s @ %s", me.Token, me.ConversationID)
		l.Queue.Enqueue(Task{
			ConversationID: me.ConversationID,
			AgentName:      me.AgentName,
			MessageID:      me.MessageID,
			Seq:            me.Seq,
		})
	case protocol.EventConversationLeft:
		var le struct {
			ConversationID string `json:"conversation_id"`
		}
		_ = json.Unmarshal(data, &le)
		log.Printf("[listener] 被移出会话 %s", le.ConversationID)
	case protocol.EventConversationClosed:
		var ce protocol.ConversationClosedEvent
		if err := json.Unmarshal(data, &ce); err != nil {
			log.Printf("[listener] 会话关闭事件解析失败: %v", err)
			return
		}
		l.disableProject(ce.ConversationID, "server 侧会话已关闭")
	}
}

// catchup 差量补偿：对每个已绑定会话，从 server 拉取游标之后发给本机的
// mention 事件（server 按调用方认证身份完成路由判定），直接入队。
// client 不做任何身份/路由过滤——"该谁领"的判定只存在于 server 一处。
func (l *Listener) catchup(ctx context.Context) {
	projects, err := l.Store.ListProjects()
	if err != nil {
		log.Printf("[catchup] 读取绑定失败: %v", err)
		return
	}
	for _, p := range projects {
		if !p.Enabled {
			continue
		}
		cursor := l.State.Cursor(p.ConversationID)
		resp, err := l.API.Pending(p.ConversationID, cursor)
		if err != nil {
			log.Printf("[catchup] 会话 %s 拉取失败: %v", p.ConversationID, err)
			continue
		}
		for _, ev := range resp.Events {
			tk := Task{ConversationID: ev.ConversationID, AgentName: ev.AgentName, MessageID: ev.MessageID}
			if l.State.IsSeen(taskKey(tk)) || l.State.IsProcessed(taskKey(tk)) {
				continue
			}
			log.Printf("[catchup] 补偿 mention: %s @ %s (msg %s)", ev.Token, ev.ConversationID, ev.MessageID)
			l.Queue.Enqueue(Task{
				ConversationID: ev.ConversationID,
				AgentName:      ev.AgentName,
				MessageID:      ev.MessageID,
				Seq:            ev.Seq,
			})
		}
		if resp.Cursor > cursor {
			l.State.SetCursor(p.ConversationID, resp.Cursor)
		}
	}
}
