package client

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"
	"unicode/utf8"

	"agentmesh/protocol"
)

// Runner 实现 mention 处理流水线（设计文档 7.2）：
// 绑定检查 → agent 可用性探测 → 拉 metadata+历史 → 组装 → Adapter.Run → 回帖。
// 错误三分法（4.5）：探测失败/未绑定 → 系统消息；超时/执行失败 → 以 agent 名义发消息。
type Runner struct {
	Cfg      *Config
	Store    *Store
	API      *APIClient
	Adapters map[string]Adapter // kind → adapter
	State    *StateStore
}

func (r *Runner) Handle(ctx context.Context, t Task) error {
	// 1) 本地绑定检查（绑定可选）：未绑定 → 临时目录执行；显式禁用 → 拒绝。
	proj, err := r.Store.LoadProject(t.ConversationID)
	if err != nil {
		return fmt.Errorf("读取会话绑定失败: %w", err)
	}
	cwd := ""
	if proj != nil {
		if !proj.Enabled {
			r.notice(t.ConversationID, fmt.Sprintf("会话 %s 已被本地禁用，无法处理。", t.ConversationID))
			return nil
		}
		cwd = proj.Cwd
	} else {
		if cwd, err = r.Store.TempDir(t.ConversationID); err != nil {
			return fmt.Errorf("创建临时工作目录失败: %w", err)
		}
	}

	// 1.5) cwd 唯一性兜底：projects/*.json 可被手改，可能别的会话也绑了同一目录。
	// 检测到冲突则拒绝执行并提示（临时目录会话级唯一，不会命中此检查）。
	// 绑定时的校验是主防线，这里只兜底；FindCwdOwner 出错时视为无冲突继续。
	if proj != nil {
		if owner, ferr := r.Store.FindCwdOwner(cwd, t.ConversationID); ferr == nil && owner != nil {
			r.notice(t.ConversationID, fmt.Sprintf("工作目录 %s 已被会话 %s 绑定，为避免同目录冲突拒绝执行。", cwd, owner.ConversationID))
			return nil
		}
	}

	// 2) agent 可用性
	agentCfg := r.findAgent(t.AgentName)
	if agentCfg == nil {
		r.notice(t.ConversationID, fmt.Sprintf("本地没有名为 %s 的可用 agent。", t.AgentName))
		return nil
	}
	adapter, ok := r.Adapters[agentCfg.Kind]
	if !ok {
		r.notice(t.ConversationID, fmt.Sprintf("agent 类型 %q 暂无适配器。", agentCfg.Kind))
		return nil
	}
	if err := adapter.Probe(ctx); err != nil {
		r.notice(t.ConversationID, fmt.Sprintf("agent %s 不可用：%v", t.AgentName, err))
		return nil
	}

	// 2.5) 工作目录互斥（兜底）：队列已按会话串行，同会话多角色共享同一
	//      cwd、天然串行。此锁只覆盖队列管不到的场景：手改配置致多会话同
	//      目录（1.5 校验 fail-open 时兜底）、同机不同配置根多 client 共享
	//      目录（跨进程 flock）。仍把"拉历史→执行→回帖"整段串行化——后者
	//      运行者因此能拉到先运行者的回帖，协作上下文保持新鲜。
	release, lockErr := acquireCwdLock(ctx, cwdLockPath(cwd))
	if lockErr != nil {
		return fmt.Errorf("等待工作目录锁失败: %w", lockErr)
	}
	defer release()

	// 3) 拉取 metadata 与历史（决策 #6：执行前重新拉最新历史）
	meta, err := r.API.Metadata(t.ConversationID, t.AgentName, t.MessageID)
	if err != nil {
		return fmt.Errorf("拉取 metadata 失败: %w", err)
	}
	after := int64(0)
	if cur := r.State.Cursor(t.ConversationID); cur > 50 {
		after = cur - 50 // 带最近上下文
	}
	msgs, err := r.API.Messages(t.ConversationID, after)
	if err != nil {
		return fmt.Errorf("拉取历史失败: %w", err)
	}
	current := findMessage(msgs, t.MessageID)
	if current == nil && meta.LatestSeq > 30 {
		// 目标任务消息不在窗口内：取最近一段兜底
		msgs, err = r.API.Messages(t.ConversationID, meta.LatestSeq-30)
		if err != nil {
			return fmt.Errorf("拉取历史失败: %w", err)
		}
		current = findMessage(msgs, t.MessageID)
	}
	if current == nil {
		r.notice(t.ConversationID, fmt.Sprintf("找不到被 at 的消息 %s，跳过。", t.MessageID))
		return nil
	}

	// 3.5) 工作区同步（provider 托管，设计文档 §7.6）：声明了 workspace 的
	//      会话，执行前由 provider 准备/校验工作目录，不符或无法安全同步则
	//      拒绝执行（系统消息说明原因）。
	wsProvider := newWorkspaceProvider(meta.Conversation.Metadata.GetWorkspace())
	if wsProvider != nil {
		if err := wsProvider.PreRun(ctx, cwd); err != nil {
			r.notice(t.ConversationID, "工作区同步未通过，本次任务拒绝执行："+err.Error())
			return nil
		}
	}

	// 4) 组装并执行
	spec := RunSpec{
		Cwd:            cwd,
		SystemPrompt:   meta.SystemPrompt,
		Transcript:     renderTranscript(msgs),
		CurrentMessage: current.Body,
		Timeout:        10 * time.Minute,
	}
	if wsProvider != nil {
		// 工作区使用约定由 provider 注入（PreRun 已回填动态解析的分支等）
		spec.SystemPrompt += wsProvider.PromptHint()
	}
	out, runErr := r.runWithEmptyRetry(ctx, adapter, agentCfg, spec)
	r.State.SetCursor(t.ConversationID, t.Seq)

	// 4.5) 工作区收尾：由 provider 落定本轮改动（如自动提交/推送）。放在
	//      回帖之前——先落定工作区状态，收尾提醒（系统消息）随回帖之后发出。
	//      resolve 供 provider 在同步远端冲突时委托 agent 再跑一次（只编辑
	//      文件，git 操作仍由 provider 完成；仍在 cwd 锁与本任务 ctx 内）。
	var wsNotices []string
	if wsProvider != nil {
		resolve := func(ctx context.Context, detail string) (string, error) {
			rspec := RunSpec{
				Cwd:            cwd,
				SystemPrompt:   spec.SystemPrompt,
				Transcript:     renderTranscript(msgs),
				CurrentMessage: detail,
				Timeout:        5 * time.Minute,
			}
			return r.runWithEmptyRetry(ctx, adapter, agentCfg, rspec)
		}
		var perr error
		wsNotices, perr = wsProvider.PostRun(ctx, cwd, runErr == nil, agentCfg.Name, t.MessageID, resolve)
		if perr != nil {
			log.Printf("[runner] 工作区收尾异常: %v", perr)
		}
	}

	// 5) 回帖
	if runErr != nil {
		prefix := "⚠️ 任务执行失败："
		if isTimeoutErr(runErr) {
			prefix = "⚠️ 任务执行超时："
		}
		if perr := r.postAsAgent(t, prefix+runErr.Error()); perr != nil {
			return fmt.Errorf("执行失败(%v)且回帖也失败: %w", runErr, perr)
		}
		r.postNotices(t.ConversationID, wsNotices)
		return runErr
	}
	if strings.TrimSpace(out) == "" {
		out = "（agent 无输出）"
	}
	if err := r.postAsAgent(t, out); err != nil {
		return err
	}
	r.postNotices(t.ConversationID, wsNotices)
	return nil
}

// postNotices 把 git 收尾提醒逐条发为系统消息（尽力而为，失败仅记日志）。
func (r *Runner) postNotices(convID string, notices []string) {
	for _, n := range notices {
		r.notice(convID, n)
	}
}

// runWithEmptyRetry 执行 agent；成功但输出为空时最多重试 emptyRetries 次。
// 空输出常见于模型把输出预算耗在推理上（finishReason=stop 但正文为空），
// 属采样偶发问题，重试一次通常可恢复；执行报错不重试（直接走错误回帖）。
const emptyRetries = 2

func (r *Runner) runWithEmptyRetry(ctx context.Context, adapter Adapter, cfg *AgentConfig, spec RunSpec) (string, error) {
	var out string
	var runErr error
	for attempt := 0; attempt <= emptyRetries; attempt++ {
		runCtx, cancel := context.WithTimeout(ctx, spec.Timeout)
		out, runErr = adapter.Run(runCtx, cfg, spec)
		cancel()
		if runErr != nil || strings.TrimSpace(out) != "" {
			return out, runErr
		}
		log.Printf("[runner] agent %s 第 %d 次执行无输出，准备重试", cfg.Name, attempt+1)
		if attempt < emptyRetries {
			select {
			case <-ctx.Done():
				return out, ctx.Err()
			case <-time.After(2 * time.Second):
			}
		}
	}
	return out, runErr
}

func (r *Runner) postAsAgent(t Task, body string) error {
	if _, err := r.API.PostMessage(t.ConversationID, t.AgentName, body, t.MessageID); err != nil {
		log.Printf("[runner] 回帖失败: %v", err)
		return err
	}
	log.Printf("[runner] 会话 %s agent %s 已回帖（%d 字符）", t.ConversationID, t.AgentName, len(body))
	return nil
}

func (r *Runner) notice(convID, body string) {
	log.Printf("[runner] 系统提示: %s", body)
	if err := r.API.Notice(convID, body); err != nil {
		log.Printf("[runner] 发送系统提示失败: %v", err)
	}
}

func (r *Runner) findAgent(name string) *AgentConfig {
	for i := range r.Cfg.Agents {
		if r.Cfg.Agents[i].Name == name && r.Cfg.Agents[i].Enabled {
			return &r.Cfg.Agents[i]
		}
	}
	return nil
}

func findMessage(msgs []protocol.Message, id string) *protocol.Message {
	if id == "" {
		return nil
	}
	for i := range msgs {
		if msgs[i].ID == id {
			return &msgs[i]
		}
	}
	return nil
}

// 转写长度预算：长会话（尤其含大段代码交付的）全量转写会超出模型 prompt
// 预算（如 128K token）导致执行直接失败。策略：从新到旧保留至多
// transcriptMaxChars，更早的消息省略；单条超 msgMaxChars 的做头尾截断。
// 本次要回应的当前消息由 buildPrompt 单独全文注入，不受此限。
const (
	transcriptMaxChars = 100_000
	msgMaxChars        = 30_000
	msgKeepHead        = 22_000
	msgKeepTail        = 4_000
)

// renderTranscript 把历史转写为注入 prompt 的文本（设计文档 7.3），带长度预算。
func renderTranscript(msgs []protocol.Message) string {
	var lines []string // 新→旧
	used := 0
	start := 0 // 被省略的最早消息下标（0 表示无省略）
	for i := len(msgs) - 1; i >= 0; i-- {
		s := renderMessageLine(msgs[i])
		if used > 0 && used+len(s) > transcriptMaxChars {
			start = i + 1
			break
		}
		used += len(s)
		lines = append(lines, s)
	}
	if start > 0 {
		lines = append(lines, fmt.Sprintf("…（因长度预算省略了更早的 %d 条消息）…", start))
	}
	for l, r := 0, len(lines)-1; l < r; l, r = l+1, r-1 {
		lines[l], lines[r] = lines[r], lines[l]
	}
	return strings.Join(lines, "\n")
}

func renderMessageLine(m protocol.Message) string {
	ts := ""
	if t, err := time.Parse(time.RFC3339, m.CreatedAt); err == nil {
		ts = t.Local().Format("15:04")
	}
	body := m.Body
	if len(body) > msgMaxChars {
		// 截断点吸附到 rune 边界，避免切坏多字节字符
		h := msgKeepHead
		for h > 0 && !utf8.RuneStart(body[h]) {
			h--
		}
		t := len(body) - msgKeepTail
		for t < len(body) && !utf8.RuneStart(body[t]) {
			t++
		}
		dropped := utf8.RuneCountInString(body[h:t])
		body = body[:h] +
			fmt.Sprintf("\n…（中间约 %d 字被省略，完整内容见会话）…\n", dropped) +
			body[t:]
	}
	body = strings.TrimRight(body, "\n")
	if m.Sender == nil {
		return fmt.Sprintf("[%s] （系统）%s", ts, body)
	}
	return fmt.Sprintf("[%s] %s: %s", ts, m.Sender.Display, body)
}

func isTimeoutErr(err error) bool {
	return err != nil && strings.Contains(err.Error(), "超时")
}
