//go:build !windows

package client

import (
	"os/exec"
	"syscall"
	"time"
)

var cancelWaitDelay = 5 * time.Second

// setPgroup 让子进程独立进程组，超时后可整组杀掉，避免遗留孤儿进程。
func setPgroup(cmd *exec.Cmd, cwd string) (*exec.Cmd, error) {
	cmd.Dir = cwd
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return cmd, nil
}
