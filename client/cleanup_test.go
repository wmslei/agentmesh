package client

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestTmpTTL(t *testing.T) {
	if got := (&Settings{}).TmpTTL(); got != DefaultTmpTTLDays*24*time.Hour {
		t.Fatalf("缺省应为 %d 天，得到 %v", DefaultTmpTTLDays, got)
	}
	if got := (&Settings{TmpTTLDays: -1}).TmpTTL(); got != 0 {
		t.Fatalf("负数应禁用清理，得到 %v", got)
	}
	if got := (&Settings{TmpTTLDays: 3}).TmpTTL(); got != 72*time.Hour {
		t.Fatalf("3 天应为 72h，得到 %v", got)
	}
}

// mkTmpDir 在 store 的 tmp/ 下建一个会话目录并写一个文件，返回目录路径。
func mkTmpDir(t *testing.T, root, name string) string {
	t.Helper()
	dir := filepath.Join(root, "tmp", name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// setOlder 把 path 及树内所有条目的 mtime 拨到 now 之前 age 久。
func setOlder(t *testing.T, path string, age time.Duration) {
	t.Helper()
	old := time.Now().Add(-age)
	_ = filepath.WalkDir(path, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		return os.Chtimes(p, old, old)
	})
}

func TestCleanupTmp(t *testing.T) {
	root := t.TempDir()
	store := &Store{Root: root}

	// tmp/ 不存在 → 不报错、无删除
	removed, err := store.CleanupTmp(24 * time.Hour)
	if err != nil || len(removed) != 0 {
		t.Fatalf("tmp 不存在应静默返回，got removed=%v err=%v", removed, err)
	}

	oldDir := mkTmpDir(t, root, "p-old")
	freshDir := mkTmpDir(t, root, "p-fresh")
	setOlder(t, oldDir, 48*time.Hour) // 比 TTL 旧

	// ttl<=0 禁用：什么都不删
	if removed, err := store.CleanupTmp(0); err != nil || len(removed) != 0 {
		t.Fatalf("ttl=0 应禁用，got removed=%v err=%v", removed, err)
	}

	// TTL=24h：p-old（48h 前）被删，p-fresh 保留
	removed, err = store.CleanupTmp(24 * time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if len(removed) != 1 || removed[0] != "p-old" {
		t.Fatalf("应只删 p-old，得到 %v", removed)
	}
	if _, err := os.Stat(oldDir); !os.IsNotExist(err) {
		t.Fatal("p-old 应已被删除")
	}
	if _, err := os.Stat(freshDir); err != nil {
		t.Fatal("p-fresh 不应被删除")
	}
}

// 活动判定看树内最新文件：目录根 mtime 旧、但内部文件新 → 不删。
func TestCleanupTmpUsesNewestFileInTree(t *testing.T) {
	root := t.TempDir()
	store := &Store{Root: root}

	dir := mkTmpDir(t, root, "p-active")
	setOlder(t, dir, 48*time.Hour) // 整个树先拨旧
	// 再单独把内部文件改新（模拟 agent 刚写过文件）
	fresh := time.Now()
	if err := os.Chtimes(filepath.Join(dir, "f.txt"), fresh, fresh); err != nil {
		t.Fatal(err)
	}

	removed, err := store.CleanupTmp(24 * time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if len(removed) != 0 {
		t.Fatalf("树内有新文件不应删，得到 %v", removed)
	}
}
