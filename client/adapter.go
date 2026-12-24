package client

import (
	"context"
	"strings"
	"time"
)

// Adapter 抽象一种本地 agent（claude / copilot / codex / echo）。
// 后续换官方 SDK 时只需新增实现，接口不动（设计文档 2.2）。
type Adapter interface {
	// Probe 检查可用性（二进制存在、登录态等）。失败原因将作为系统消息回帖。
	Probe(ctx context.Context) error
	// Run 执行一次任务，返回最终文本输出。cfg 含 command 覆盖等本地配置。
	Run(ctx context.Context, cfg *AgentConfig, spec RunSpec) (string, error)
}

// RunSpec 由 Runner 组装（server system prompt + 历史转写 + 当前消息）。
type RunSpec struct {
	Cwd            string // 本地工作目录
	SystemPrompt   string // server 组装的 system prompt（含 roster 与协作规则）
	Transcript     string // 会话历史转写
	CurrentMessage string // 触发本次执行的消息
	Timeout        time.Duration
}

// buildPrompt 组装最终注入模型的 prompt：transcript 作为背景，
// 最后一条消息是本次要回应的目标。
func buildPrompt(spec RunSpec, systemPrompt string) string {
	var b strings.Builder
	if systemPrompt != "" {
		b.WriteString(systemPrompt)
		b.WriteString("\n\n")
	}
	b.WriteString("以下是当前会话的最近消息（历史背景）：\n")
	if spec.Transcript != "" {
		b.WriteString(spec.Transcript)
		b.WriteString("\n\n")
	}
	b.WriteString("需要你回应的最新消息：\n")
	b.WriteString(spec.CurrentMessage)
	b.WriteString("\n\n请直接给出你的回复内容（会被原样发布到会话中）：回答或完成上面的任务本身，不要复述任务原文，不要包含解释性的前后缀。")
	return b.String()
}
