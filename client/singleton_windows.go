//go:build windows

package client

import (
	"fmt"

	"golang.org/x/sys/windows"
)

// acquireSingletonLock 用 LockFileEx 对 lockPath 施加排他锁，实现"同机同配置根只允许一个 client"。
//
// 与工作目录锁在 Windows 上退化为进程内通道不同，这里是真正的跨进程锁：
// LOCKFILE_FAIL_IMMEDIATELY 表示拿不到锁立即返回错误（fail-fast）。
// 进程退出（含崩溃）时系统自动释放锁，不存在陈旧锁导致永久无法启动的问题。
func acquireSingletonLock(lockPath string) (func(), error) {
	pathPtr, err := windows.UTF16PtrFromString(lockPath)
	if err != nil {
		return nil, fmt.Errorf("锁路径非法: %w", err)
	}
	// 共享模式 0 = 不允许其他进程再打开该文件，保证排他。
	handle, err := windows.CreateFile(pathPtr,
		windows.GENERIC_READ|windows.GENERIC_WRITE,
		0,
		nil,
		windows.OPEN_ALWAYS,
		windows.FILE_ATTRIBUTE_NORMAL,
		0)
	if err != nil {
		return nil, fmt.Errorf("创建单实例锁文件失败: %w", err)
	}
	var ov windows.Overlapped
	// 锁住 1 字节（low=1, high=0），排他 + 立即失败。
	if err := windows.LockFileEx(handle,
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY,
		0, 1, 0, &ov); err != nil {
		_ = windows.CloseHandle(handle)
		return nil, fmt.Errorf("已有 agentmesh 实例在运行（单实例锁被占用）: %w", err)
	}
	return func() {
		var ov windows.Overlapped
		_ = windows.UnlockFileEx(handle, 0, 1, 0, &ov)
		_ = windows.CloseHandle(handle)
	}, nil
}