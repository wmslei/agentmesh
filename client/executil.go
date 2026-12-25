package client

import (
	"context"
	"fmt"
	"log"
	"os/exec"
	"strings"
	"unicode/utf8"
)

// LogExec 控制 runCommand 是否在启动子进程前打印完整命令行（调试用）。
// 由 settings.json 的 log_exec 控制，client 启动时一次性设置，默认关闭。
var LogExec bool

// runCommand 以进程组方式执行命令：stdin 输入 prompt。
// 超时/取消时由 setPgroup+WaitDelay 保证杀掉整个进程组（见 exec_unix.go / exec_windows.go）。
func runCommand(ctx context.Context, name string, args []string, stdin string, cwd string) (string, error) {
	if LogExec {
		log.Printf("exec: %s %s (cwd=%s)", name, summarizeArgs(args), cwd)
	}
	cmd, err := setPgroup(exec.CommandContext(ctx, name, args...), cwd)
	if err != nil {
		return "", err
	}
	cmd.Stdin = strings.NewReader(stdin)
	// 防止子进程挂住 stdout/stderr 导致 Wait 卡死
	cmd.WaitDelay = cancelWaitDelay

	// stdout/stderr 分开收集：正文只取 stdout，避免 CLI 打到 stderr 的
	// 警告/进度信息混入回复；stderr 仅用于报错上下文。
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err = cmd.Run()
	text := stdout.String()
	if err != nil {
		if ctx.Err() != nil {
			return "", fmt.Errorf("超时")
		}
		errText := stderr.String()
		if strings.TrimSpace(errText) == "" {
			errText = text
		}
		return "", fmt.Errorf("命令 %q 退出异常: %v\n%s", name, err, tailLines(errText, 10))
	}
	return text, nil
}

// summarizeArgs 将 argv 渲染为日志行：过长的参数（如完整 prompt）截断，
// 避免刷屏；截断处标注原始长度便于确认内容确实传入了。
// 含空格等特殊字符的参数按 shell 风格加引号，保证日志行边界清晰、可复制重放。
func summarizeArgs(args []string) string {
	const maxArgLen = 80
	parts := make([]string, len(args))
	for i, arg := range args {
		shown := arg
		if len(arg) > maxArgLen {
			// 退到 UTF-8 字符边界，避免截出半个多字节字符
			end := maxArgLen
			for end > 0 && !utf8.RuneStart(arg[end]) {
				end--
			}
			shown = arg[:end] + fmt.Sprintf("…(len=%d)", len(arg))
		}
		parts[i] = shellQuote(shown)
	}
	return strings.Join(parts, " ")
}

// shellQuote 仅在参数含安全字符集以外的内容时加引号：单引号包裹，
// 内部单引号按 shell 惯例以 '\'' 拼接处理。
func shellQuote(a string) string {
	if a == "" {
		return "''"
	}
	needsQuote := false
	for i := 0; i < len(a); i++ {
		c := a[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
			strings.IndexByte("_@%+=:,./-", c) >= 0 {
			continue
		}
		needsQuote = true
		break
	}
	if !needsQuote {
		return a
	}
	return "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
}

func tailLines(s string, n int) string {
	if s == "" {
		return ""
	}
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
