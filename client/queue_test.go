package client

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// blockingRunner 阻塞直到测试放行，保证入队/执行时序确定。
type blockingRunner struct {
	mu       sync.Mutex
	started  chan Task
	release  chan struct{}
	handled  []Task
	failLast bool
}

func newBlockingRunner() *blockingRunner {
	return &blockingRunner{started: make(chan Task, 16), release: make(chan struct{})}
}

func (r *blockingRunner) Handle(ctx context.Context, t Task) error {
	r.mu.Lock()
	r.handled = append(r.handled, t)
	r.mu.Unlock()
	r.started <- t
	<-r.release
	return nil
}

func newTestState(t *testing.T) *StateStore {
	return NewStateStore(filepath.Join(t.TempDir(), "state.json"))
}

func TestQueueSerialPerPairAndDedup(t *testing.T) {
	r := newBlockingRunner()
	st := newTestState(t)
	q := NewQueue(r, nil, st, 5)

	task := Task{ConversationID: "demo", AgentName: "echo", MessageID: "m1", Seq: 1}
	if !q.Enqueue(task) {
		t.Fatal("首次入队应成功")
	}
	<-r.started // 确认已开始执行（占用 inflight）

	// 同 MessageID 再次入队 → 去重
	if q.Enqueue(task) {
		t.Fatal("处理中的重复消息应被去重")
	}

	close(r.release)
	// 等 worker 完成（MarkProcessed 落盘有锁，稍等）
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if st.IsProcessed("m1") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !st.IsProcessed("m1") {
		t.Fatal("处理完成后应标记 processed")
	}

	// 已处理的消息再入队 → 去重
	if q.Enqueue(task) {
		t.Fatal("已处理的消息应被去重")
	}
	q.Stop()
}

func TestQueueOverflowNotice(t *testing.T) {
	r := newBlockingRunner()
	st := newTestState(t)

	var noticeConv string
	var noticeOnce sync.Once
	q := NewQueue(r, func(conv, body string) {
		noticeOnce.Do(func() { noticeConv = conv })
	}, st, 2) // 深度 2：1 个在执行 + 1 个缓冲，第 3 个触发丢弃

	base := Task{ConversationID: "demo", AgentName: "echo"}
	for i := range 5 {
		q.Enqueue(Task{ConversationID: base.ConversationID, AgentName: base.AgentName,
			MessageID: string(rune('a' + i)), Seq: int64(i + 1)})
	}

	if noticeConv != "demo" {
		t.Fatal("溢出应触发 notice")
	}
	// 等待第一个任务真正开始执行（worker goroutine 启动有延迟）
	select {
	case <-r.started:
	case <-time.After(2 * time.Second):
		t.Fatal("第一个任务未开始执行")
	}
	// 串行保证：稍等后仍应只有 1 个在执行，其余在缓冲中
	time.Sleep(100 * time.Millisecond)
	r.mu.Lock()
	n := len(r.handled)
	r.mu.Unlock()
	if n != 1 {
		t.Fatalf("此刻应只有 1 个任务开始执行，实际 %d", n)
	}
	close(r.release)
	q.Stop()
}
