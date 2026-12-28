package client

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
)

// cwdLockPath 返回以工作目录 cwd 为键的跨进程锁文件路径。
//
// 放在系统临时目录（而非 ~/.agentmesh）有两个好处：
//  1. 同机不同 client 实例（即使配置目录不同）绑定到同一工作目录时也能互斥；
//  2. 不污染用户的 ~/.agentmesh 与项目仓库。
//
// 用 cwd 的 sha256 前 16 位做文件名，避免路径过长/含特殊字符带来的问题。
// 先 filepath.Clean 归一化，使 "a/b" 与 "a/b/" 这类等价路径命中同一把锁。
func cwdLockPath(cwd string) string {
	sum := sha256.Sum256([]byte(filepath.Clean(cwd)))
	name := "agentmesh-cwd-" + hex.EncodeToString(sum[:])[:16] + ".lock"
	return filepath.Join(os.TempDir(), name)
}