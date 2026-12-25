package client

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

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

	// 4) 组装并执行
	spec := RunSpec{
		Cwd:            cwd,
		SystemPrompt:   meta.SystemPrompt,
		Transcript:     renderTranscript(msgs),
		CurrentMessage: current.Body,
		Timeout:        10 * time.Minute,
	}
	out, runErr := r.runWithEmptyRetry(ctx, adapter, agentCfg, spec)
	r.State.SetCursor(t.ConversationID, t.Seq)

	// 5) 回帖
	if runErr != nil {
		prefix := "⚠️ 任务执行失败："
		if isTimeoutErr(runErr) {
			prefix = "⚠️ 任务执行超时："
		}
		if perr := r.postAsAgent(t, prefix+runErr.Error()); perr != nil {
			return fmt.Errorf("执行失败(%v)且回帖也失败: %w", runErr, perr)
		}
		return runErr
	}
	if strings.TrimSpace(out) == "" {
		out = "（agent 无输出）"
	}
	return r.postAsAgent(t, out)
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

// renderTranscript 把历史转写为注入 prompt 的文本（设计文档 7.3）。
func renderTranscript(msgs []protocol.Message) string {
	var b strings.Builder
	for _, m := range msgs {
		ts := ""
		if t, err := time.Parse(time.RFC3339, m.CreatedAt); err == nil {
			ts = t.Local().Format("15:04")
		}
		if m.Sender == nil {
			fmt.Fprintf(&b, "[%s] （系统）%s\n", ts, m.Body)
		} else {
			fmt.Fprintf(&b, "[%s] %s: %s\n", ts, m.Sender.Display, m.Body)
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func isTimeoutErr(err error) bool {
	return err != nil && strings.Contains(err.Error(), "超时")
}
