package client

import (
	"context"
	"log"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestRunCommandRespectsLogExec(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("/bin/true 仅 POSIX 可用")
	}
	var buf strings.Builder
	old := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(old)
	defer func() { LogExec = false }()

	LogExec = false
	if _, err := runCommand(context.Background(), "/bin/true", []string{"-p", "x"}, "", "/tmp"); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), "exec:") {
		t.Fatalf("LogExec=false 时不应打印: %q", buf.String())
	}

	LogExec = true
	if _, err := runCommand(context.Background(), "/bin/true", []string{"-p", "x"}, "", "/tmp"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "exec: /bin/true -p x") {
		t.Fatalf("LogExec=true 时应打印命令行: %q", buf.String())
	}
}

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