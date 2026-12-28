//go:build !windows

package client

import (
	"context"
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"
)

// cwdLockPollInterval 轮询 flock 的间隔：兼顾退出响应性与 CPU 占用。
const cwdLockPollInterval = 150 * time.Millisecond

// acquireCwdLock 对 lockPath 施加排他 flock，实现"同一工作目录串行"。
//
// flock 对同一进程内指向同一文件的不同 fd 同样互斥（见 flock(2)），
// 因此一把锁同时覆盖两类并发：
//   - 同 client 内：同会话多角色、跨会话同绑定（多个 goroutine）；
//   - 同机跨 client：多个 client 进程绑定到同一目录。
//
// 采用 LOCK_NB + 轮询而非阻塞 flock，是为了尊重 ctx：客户端退出时
// 等待方能尽快让出，而不是卡在不可取消的内核等待上。
func acquireCwdLock(ctx context.Context, lockPath string) (func(), error) {
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("打开工作目录锁文件失败: %w", err)
	}
	for {
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
			return func() {
				_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
				_ = f.Close()
			}, nil
		} else if !errors.Is(err, syscall.EWOULDBLOCK) {
			_ = f.Close()
			return nil, fmt.Errorf("工作目录加锁失败: %w", err)
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, ctx.Err()
		case <-time.After(cwdLockPollInterval):
		}
	}
}