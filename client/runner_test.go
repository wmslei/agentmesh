package client

import (
	"context"
	"testing"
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