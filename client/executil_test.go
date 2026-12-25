package client

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSummarizeArgsQuotesAndTruncates(t *testing.T) {
	got := summarizeArgs([]string{
		"-p", "你是 Copilot，运行在设备 my-mac 上", // 含空格与中文 → 加引号
		"--allow-tool", "shell(curl:*)",           // 含括号星号 → 加引号
		"-s",                                       // 安全字符 → 原样
		"",                                         // 空参数 → ''
	})
	want := `-p '你是 Copilot，运行在设备 my-mac 上' --allow-tool 'shell(curl:*)' -s ''`
	if got != want {
		t.Fatalf("summarizeArgs =\n%q\nwant\n%q", got, want)
	}
}

func TestSummarizeArgsEscapesSingleQuote(t *testing.T) {
	got := summarizeArgs([]string{"it's ok"})
	if got != `'it'\''s ok'` {
		t.Fatalf("summarizeArgs = %q", got)
	}
}

func TestSummarizeArgsTruncatesOnRuneBoundary(t *testing.T) {
	// 81 个中文字符（每字 3 字节）：截断处必须落在字符边界上，且标注原始长度
	long := strings.Repeat("天", 81)
	got := summarizeArgs([]string{long})
	if !utf8.ValidString(got) {
		t.Fatalf("truncated output is not valid UTF-8: %q", got)
	}
	if !strings.Contains(got, "…(len=243)") {
		t.Fatalf("missing length annotation: %q", got)
	}
}