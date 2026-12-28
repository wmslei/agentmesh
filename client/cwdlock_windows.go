//go:build windows

package client

import (
	"context"
	"sync"
)

// Windows 没有 flock 语义，退化为进程内互斥：只能防止同一 client 进程内的
// 并发（同会话多角色 / 跨会话同绑定），不能防止跨进程（同机多 client）。
// 跨进程互斥如需支持，可后续用 LockFileEx 实现。
//
// 用"带令牌的 channel"实现可被 ctx 取消的等待：池中有令牌=未锁定，
// 取走令牌=加锁，放回令牌=释放。
var (
	winCwdMu    sync.Mutex
	winCwdLocks = map[string]chan struct{}{}
)

func acquireCwdLock(ctx context.Context, lockPath string) (func(), error) {
	winCwdMu.Lock()
	ch, ok := winCwdLocks[lockPath]
	if !ok {
		ch = make(chan struct{}, 1)
		ch <- struct{}{} // 预置令牌表示未锁定
		winCwdLocks[lockPath] = ch
	}
	winCwdMu.Unlock()

	select {
	case <-ch: // 取走令牌 = 获得锁
		return func() { ch <- struct{}{} }, nil // 放回令牌 = 释放
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}