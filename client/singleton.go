package client

import "path/filepath"

// singletonLockPath 返回单实例锁文件路径，位于配置根目录下（client.lock）。
// 锁的是 flock/LockFileEx 语义而非文件存在性：进程退出（含崩溃）后内核自动释放，
// 不会留下"陈旧锁"导致后续永远无法启动。
func singletonLockPath(configRoot string) string {
	return filepath.Join(configRoot, "client.lock")
}

// EnsureSingleton 获取指定配置根的单实例锁：同一配置根下只允许一个 client 运行。
// 已有实例在运行时返回错误（调用方应据此退出）；成功时返回的 release 须在进程退出时调用。
// 刻意多开测试可用不同的 AGENTMESH_HOME（不同配置根 → 不同锁文件）。
func EnsureSingleton(configRoot string) (func(), error) {
	return acquireSingletonLock(singletonLockPath(configRoot))
}