//go:build !windows

package client

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// acquireSingletonLock 对 lockPath 施加排他 flock，实现"同机同配置根只允许一个 client"。
//
// 与工作目录锁（acquireCwdLock）不同，这里不等待、不轮询：拿不到锁立即返回错误
// （fail-fast），说明已有实例在运行。flock 由内核在进程退出（含崩溃）时自动释放，
// 不存在陈旧锁文件导致永久无法启动的问题。
func acquireSingletonLock(lockPath string) (func(), error) {
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("创建单实例锁文件失败: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("已有 agentmesh 实例在运行（单实例锁被占用：%s）", lockPath)
		}
		return nil, fmt.Errorf("单实例加锁失败: %w", err)
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}