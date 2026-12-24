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
		// （catchup 失败不阻塞重连，下一轮会再补）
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
	return nil
}

func (l *Listener) onEvent(evType string, data json.RawMessage) {
	switch evType {
	case protocol.EventMention:
		var me protocol.MentionEvent
		if err := json.Unmarshal(data, &me); err != nil {
			log.Printf("[listener] mention 事件解析失败: %v", err)
			return
		}
		// 防御：server 按 client_id 精确推送，正常情况下不会收到别人的 mention
		if l.Cfg.ClientID != "" && me.ClientID != "" && me.ClientID != l.Cfg.ClientID {
			log.Printf("[listener] 忽略指向其他客户端的 mention: %s", me.Token)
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
	}
}

// catchup 差量补偿：对每个已绑定会话拉取游标之后的消息，
// 把其中 at 了本机 agent 且未处理过的消息重新入队。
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
		msgs, err := l.API.Messages(p.ConversationID, cursor)
		if err != nil {
			log.Printf("[catchup] 会话 %s 拉取失败: %v", p.ConversationID, err)
			continue
		}
		for _, m := range msgs {
			for _, men := range m.Mentions {
				if !l.mentionsThisClient(men) || !l.targetsLocalAgent(men.AgentName) {
					continue
				}
				if l.State.IsSeen(m.ID) || l.State.IsProcessed(m.ID) {
					continue
				}
				log.Printf("[catchup] 补偿 mention: %s @ %s (msg %s)", men.Token, p.ConversationID, m.ID)
				l.Queue.Enqueue(Task{
					ConversationID: p.ConversationID,
					AgentName:      men.AgentName,
					MessageID:      m.ID,
					Seq:            m.Seq,
				})
			}
			l.State.SetCursor(p.ConversationID, m.Seq)
		}
	}
}

// mentionsThisClient 判断 mention 是否指向本机：优先比对 server 下发的 client_id，
// 旧配置尚无 client_id 时退回比对 client_name。防止把发给其他同名 agent 的消息误当成本机任务。
func (l *Listener) mentionsThisClient(men protocol.Mention) bool {
	if l.Cfg.ClientID != "" {
		return men.ClientID == l.Cfg.ClientID
	}
	return l.Cfg.ClientName != "" && men.ClientName == l.Cfg.ClientName
}

func (l *Listener) targetsLocalAgent(agentName string) bool {
	for _, a := range l.Cfg.Agents {
		if a.Enabled && a.Name == agentName {
			return true
		}
	}
	return false
}
