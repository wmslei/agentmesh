package client

import (
	"context"
	"fmt"
	"log"
	"os/exec"
	"strings"
)

// runCommand 以进程组方式执行命令：stdin 输入 prompt。
// 超时/取消时由 setPgroup+WaitDelay 保证杀掉整个进程组（见 exec_unix.go / exec_windows.go）。
func runCommand(ctx context.Context, name string, args []string, stdin string, cwd string) (string, error) {
	log.Printf("exec: %s %s (cwd=%s)", name, summarizeArgs(args), cwd)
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
func summarizeArgs(args []string) string {
	const maxArgLen = 80
	parts := make([]string, len(args))
	for i, a := range args {
		if len(a) > maxArgLen {
			parts[i] = a[:maxArgLen] + fmt.Sprintf("…(len=%d)", len(a))
		} else {
			parts[i] = a
		}
	}
	return strings.Join(parts, " ")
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
