//go:build windows

package client

import (
	"os/exec"
	"time"
)

var cancelWaitDelay = 5 * time.Second

// setPgroup Windows 无进程组语义；CommandContext 的 WaitDelay 兜底。
// TODO: 后续可用 job object 实现整树清理。
func setPgroup(cmd *exec.Cmd, cwd string) (*exec.Cmd, error) {
	cmd.Dir = cwd
	return cmd, nil
}
