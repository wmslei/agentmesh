package client

import (
	"reflect"
	"strings"
	"testing"
)

func TestCliAdapterArgs(t *testing.T) {
	tests := []struct {
		bin    string
		prompt string
		sys    string
		want   []string
	}{
		{"claude", "P", "", []string{"-p", "--output-format", "json"}},
		{"claude", "P", "S", []string{"-p", "--output-format", "json", "--append-system-prompt", "S"}},
		{"codex", "P", "", []string{"exec", "--skip-git-repo-check", "-"}},
		{"copilot", "P", "", []string{"-p", "P", "-s", "--no-ask-user"}},
		{"custom", "P", "", nil},
	}
	for _, tt := range tests {
		a := &cliAdapter{bin: tt.bin}
		if got := a.args(tt.prompt, tt.sys); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%s: got %v, want %v", tt.bin, got, tt.want)
		}
	}
}

func TestBuildPromptSystemPrompt(t *testing.T) {
	spec := RunSpec{Transcript: "[12:00] admin: 你好", CurrentMessage: "@x:y 干活"}
	// 无 system prompt：保持原格式
	plain := buildPrompt(spec, "")
	if !strings.HasPrefix(plain, "以下是当前会话的最近消息") {
		t.Errorf("无 system prompt 时应以历史背景开头，实际: %.40q", plain)
	}
	// 有 system prompt：前置注入，且正文完整保留
	withSys := buildPrompt(spec, "你是某 agent，遵守协作规则。")
	if !strings.HasPrefix(withSys, "你是某 agent，遵守协作规则。\n\n") {
		t.Errorf("system prompt 应前置注入，实际: %.60q", withSys)
	}
	if !strings.Contains(withSys, "[12:00] admin: 你好") || !strings.Contains(withSys, "@x:y 干活") {
		t.Error("system prompt 注入后历史与当前消息应完整保留")
	}
}

func TestParseClaudeJSON(t *testing.T) {
	resultLine := `{"duration_api_ms":2670,"stop_reason":"end_turn","result":"你好","type":"result"}`
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"纯 JSON 输出", resultLine, "你好"},
		{"警告行混入（自定义模型 unrecognized_model）", "[claude-code:unrecognized_model] {\"model\":\"m\",\"query_source\":\"sdk\"}\n" + resultLine, "你好"},
		{"无 result 字段的 JSON 行被跳过", "{\"type\":\"system\"}\n" + resultLine, "你好"},
		{"完全解析不出时退回原文", "not json at all", "not json at all"},
		{"JSON 但 result 为空时退回原文", `{"result":""}`, `{"result":""}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := parseClaudeJSON(tt.in); got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestNewAdaptersCopilotIsCLI(t *testing.T) {
	a, ok := NewAdapters()["copilot"].(*cliAdapter)
	if !ok {
		t.Fatal("copilot 应为 cliAdapter")
	}
	if !a.promptInArgs {
		t.Fatal("copilot 应把 prompt 作为命令行参数传递")
	}
	if a.bin != "copilot" {
		t.Fatalf("默认二进制应为 copilot，实际 %q", a.bin)
	}
}
