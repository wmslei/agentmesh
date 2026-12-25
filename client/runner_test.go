package client

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"agentmesh/protocol"
)

// fakeEmptyAdapter 前 emptyTimes 次返回空输出，之后返回正常内容。
type fakeEmptyAdapter struct {
	emptyTimes int
	calls      int
}

func (f *fakeEmptyAdapter) Probe(ctx context.Context) error { return nil }

func (f *fakeEmptyAdapter) Run(ctx context.Context, cfg *AgentConfig, spec RunSpec) (string, error) {
	f.calls++
	if f.calls <= f.emptyTimes {
		return "", nil
	}
	return "实现代码在这里", nil
}

type fakeErrAdapter struct{}

func (fakeErrAdapter) Probe(ctx context.Context) error { return nil }
func (fakeErrAdapter) Run(ctx context.Context, cfg *AgentConfig, spec RunSpec) (string, error) {
	return "", context.DeadlineExceeded
}

func TestRunWithEmptyRetry(t *testing.T) {
	r := &Runner{}
	cfg := &AgentConfig{Name: "copilot", Kind: "copilot"}
	spec := RunSpec{}

	// 空 1 次后恢复：应重试并拿到内容
	a1 := &fakeEmptyAdapter{emptyTimes: 1}
	out, err := r.runWithEmptyRetry(context.Background(), a1, cfg, spec)
	if err != nil || out != "实现代码在这里" || a1.calls != 2 {
		t.Fatalf("emptyTimes=1: out=%q err=%v calls=%d", out, err, a1.calls)
	}

	// 一直为空：最多尝试 1+emptyRetries 次后返回空（由 Handle 兜底为占位符）
	a2 := &fakeEmptyAdapter{emptyTimes: 100}
	out, err = r.runWithEmptyRetry(context.Background(), a2, cfg, spec)
	if err != nil || out != "" || a2.calls != emptyRetries+1 {
		t.Fatalf("always empty: out=%q err=%v calls=%d", out, err, a2.calls)
	}

	// 执行报错：不重试，直接返回错误
	a3 := &fakeErrAdapter{}
	_, err = r.runWithEmptyRetry(context.Background(), a3, cfg, spec)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
}

func TestRenderTranscriptOrder(t *testing.T) {
	msgs := []protocol.Message{
		{Body: "m1", Sender: &protocol.Sender{Display: "A"}, CreatedAt: "2026-01-01T04:00:00Z"},
		{Body: "m2", Sender: &protocol.Sender{Display: "B"}, CreatedAt: "2026-01-01T04:01:00Z"},
		{Body: "m3", Sender: &protocol.Sender{Display: "C"}, CreatedAt: "2026-01-01T04:02:00Z"},
	}
	out := renderTranscript(msgs)
	if strings.Contains(out, "省略") {
		t.Fatalf("小转写不应有省略标记: %q", out)
	}
	ia, ib, ic := strings.Index(out, "A: m1"), strings.Index(out, "B: m2"), strings.Index(out, "C: m3")
	if ia < 0 || ib < 0 || ic < 0 || !(ia < ib && ib < ic) {
		t.Fatalf("消息应按时间正序: %q", out)
	}
}

func TestRenderTranscriptBudget(t *testing.T) {
	// 8 条 40000 字节的消息（单条超 30000 上限，触发头尾截断），总量超 100000 预算
	var msgs []protocol.Message
	for i := 0; i < 8; i++ {
		body := fmt.Sprintf("MSG%d", i) + strings.Repeat("x", 39989) + fmt.Sprintf("END%d", i)
		msgs = append(msgs, protocol.Message{
			Body: body, Sender: &protocol.Sender{Display: "S"}, CreatedAt: "2026-01-01T04:00:00Z",
		})
	}
	out := renderTranscript(msgs)
	if !strings.Contains(out, "END7") {
		t.Error("最近的消息应完整保留（头尾截断后尾部仍在）")
	}
	if strings.Contains(out, "END0") || strings.Contains(out, "MSG0") {
		t.Error("最早的消息应被预算省略")
	}
	if !strings.Contains(out, "因长度预算省略了更早的") {
		t.Error("应有省略标记")
	}
	if len(out) > transcriptMaxChars+200 {
		t.Errorf("总长 %d 超出预算 %d", len(out), transcriptMaxChars)
	}
}

func TestRenderMessageLineTruncateUTF8(t *testing.T) {
	body := strings.Repeat("设", 20000) // 60000 字节，超单条上限；截断点大概率落在多字节字符中间
	m := protocol.Message{Body: body, Sender: &protocol.Sender{Display: "A"}, CreatedAt: "2026-01-01T04:00:00Z"}
	out := renderMessageLine(m)
	if !utf8.ValidString(out) {
		t.Fatal("截断切坏了多字节字符")
	}
	if !strings.Contains(out, "中间约") {
		t.Error("应有截断标记")
	}
	if !strings.HasPrefix(out, "[") || !strings.HasSuffix(out, "设") {
		t.Errorf("头尾内容应保留: %q", out[:20])
	}
}