package client

import (
	"path/filepath"
	"testing"
)

func TestSingletonLockPath(t *testing.T) {
	root := t.TempDir()
	got := singletonLockPath(root)
	if filepath.Base(got) != "client.lock" || filepath.Dir(got) != root {
		t.Fatalf("锁路径应为 <root>/client.lock, got %s", got)
	}
}

func TestSingletonLockMutualExclusion(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), "client.lock")

	rel1, err := acquireSingletonLock(lockPath)
	if err != nil {
		t.Fatalf("首次加锁应成功: %v", err)
	}

	// 锁被持有 → 第二次立即失败（fail-fast，LOCK_NB 不等待）。
	if rel2, err := acquireSingletonLock(lockPath); err == nil {
		rel2()
		t.Fatal("锁被持有时第二次加锁应立即失败，而不是成功")
	}

	rel1() // 释放

	// 释放后可再次加锁（验证锁确实被释放，而非残留）。
	rel3, err := acquireSingletonLock(lockPath)
	if err != nil {
		t.Fatalf("释放后加锁应成功: %v", err)
	}
	rel3()
}

func TestEnsureSingleton(t *testing.T) {
	root := t.TempDir()
	release, err := EnsureSingleton(root)
	if err != nil {
		t.Fatalf("EnsureSingleton 首次应成功: %v", err)
	}
	// 同一配置根再次 Ensure 应失败。
	if rel2, err := EnsureSingleton(root); err == nil {
		rel2()
		t.Fatal("同一配置根重复 EnsureSingleton 应失败")
	}
	release()
	// 释放后可重新获取。
	if rel3, err := EnsureSingleton(root); err != nil {
		t.Fatalf("释放后 EnsureSingleton 应成功: %v", err)
	} else {
		rel3()
	}
}