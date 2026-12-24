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
		{"codex", "P", []string{"exec", "-"}},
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
