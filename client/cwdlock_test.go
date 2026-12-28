package client

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestCwdLockPath(t *testing.T) {
	p1 := cwdLockPath("/tmp/proj-a")
	p2 := cwdLockPath("/tmp/proj-b")
	p1b := cwdLockPath("/tmp/proj-a/") // 尾斜杠应归一化为同一路径

	if p1 == p2 {
		t.Fatalf("不同目录应得到不同锁路径: %s", p1)
	}
	if p1 != p1b {
		t.Fatalf("等价路径应得到相同锁路径: %q vs %q", p1, p1b)
	}
	if filepath.Dir(p1) != os.TempDir() {
		t.Fatalf("锁文件应放在系统临时目录: %s", filepath.Dir(p1))
	}
}

// 同一 lockPath 的两个持有者必须互斥：第一个释放前，第二个只能等待/超时。
func TestCwdLockMutualExclusion(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), "cwd.lock")
	ctx := context.Background()

	rel1, err := acquireCwdLock(ctx, lockPath)
	if err != nil {
		t.Fatalf("第一个加锁应成功: %v", err)
	}

	// 锁被持有时，第二个加锁应在短超时内拿不到（证明互斥）。
	ctx2, cancel2 := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel2()
	if rel2, err := acquireCwdLock(ctx2, lockPath); err == nil {
		rel2()
		t.Fatal("锁被持有时第二个加锁应等待/超时，而不是成功")
	}

	rel1() // 释放

	// 释放后应能再次加锁。
	rel3, err := acquireCwdLock(ctx, lockPath)
	if err != nil {
		t.Fatalf("释放后加锁应成功: %v", err)
	}
	rel3()
}

// 不同 lockPath 互不阻塞（可并行）。
func TestCwdLockDifferentPathsParallel(t *testing.T) {
	dir := t.TempDir()
	relA, err := acquireCwdLock(context.Background(), filepath.Join(dir, "a.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer relA()

	// b 与 a 是不同的锁，不应被 a 阻塞，应立即成功。
	ctxB, cancelB := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancelB()
	relB, err := acquireCwdLock(ctxB, filepath.Join(dir, "b.lock"))
	if err != nil {
		t.Fatalf("不同锁路径不应被阻塞: %v", err)
	}
	relB()
}

// 同进程内多个 goroutine 争同一把锁：任一时刻至多一个临界区。
// 这验证 flock 对"同一进程内不同 fd"同样互斥（覆盖同 client 多角色并发）。
func TestCwdLockSameProcessSerialized(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), "cwd.lock")
	var concurrent, maxConcurrent int32
	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rel, err := acquireCwdLock(context.Background(), lockPath)
			if err != nil {
				return
			}
			defer rel()
			cur := atomic.AddInt32(&concurrent, 1)
			for {
				old := atomic.LoadInt32(&maxConcurrent)
				if cur <= old || atomic.CompareAndSwapInt32(&maxConcurrent, old, cur) {
					break
				}
			}
			time.Sleep(30 * time.Millisecond) // 模拟临界区
			atomic.AddInt32(&concurrent, -1)
		}()
	}
	wg.Wait()
	if maxConcurrent != 1 {
		t.Fatalf("同一时刻应只有一个持有者，实际 max=%d", maxConcurrent)
	}
}

// ctx 取消时，等待方应立即返回错误而不是死等。
func TestCwdLockContextCancel(t *testing.T) {
	lockPath := filepath.Join(t.TempDir(), "cwd.lock")
	rel1, err := acquireCwdLock(context.Background(), lockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer rel1()

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(100 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	if _, err := acquireCwdLock(ctx, lockPath); err == nil {
		t.Fatal("ctx 取消后加锁应返回错误")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("ctx 取消后应立即返回，实际耗时 %v", elapsed)
	}
}