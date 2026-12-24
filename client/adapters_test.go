package client

import (
	"reflect"
	"testing"
)

func TestCliAdapterArgs(t *testing.T) {
	tests := []struct {
		bin    string
		prompt string
		want   []string
	}{
		{"claude", "P", []string{"-p", "--output-format", "json"}},
		{"codex", "P", []string{"exec", "--skip-git-repo-check", "-"}},
		{"copilot", "P", []string{"-p", "P", "-s", "--no-ask-user"}},
		{"custom", "P", nil},
	}
	for _, tt := range tests {
		a := &cliAdapter{bin: tt.bin}
		if got := a.args(tt.prompt); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%s: got %v, want %v", tt.bin, got, tt.want)
		}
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
