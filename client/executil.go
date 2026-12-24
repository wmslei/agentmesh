package client

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
)

// runCommand 以进程组方式执行命令：stdin 输入 prompt。
// 超时/取消时由 setPgroup+WaitDelay 保证杀掉整个进程组（见 exec_unix.go / exec_windows.go）。
func runCommand(ctx context.Context, name string, args []string, stdin string, cwd string) (string, error) {
	cmd, err := setPgroup(exec.CommandContext(ctx, name, args...), cwd)
	if err != nil {
		return "", err
	}
	cmd.Stdin = strings.NewReader(stdin)
	// 防止子进程挂住 stdout/stderr 导致 Wait 卡死
	cmd.WaitDelay = cancelWaitDelay

	out, err := cmd.CombinedOutput()
	text := string(out)
	if err != nil {
		if ctx.Err() != nil {
			return "", fmt.Errorf("超时")
		}
		return "", fmt.Errorf("命令 %q 退出异常: %v\n%s", name, err, tailLines(text, 10))
	}
	return text, nil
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
