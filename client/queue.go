package client

import (
	"context"
	"fmt"
	"log"
	"sync"
	"time"
)

// Task 是一次待处理的 mention：某会话中某 agent 被 at，需要拉取上下文并执行。
type Task struct {
	ConversationID string
	AgentName      string
	MessageID      string
	Seq            int64
}

// TaskRunner 由 Runner 实现；队列只依赖此接口（测试可替换）。
type TaskRunner interface {
	Handle(ctx context.Context, t Task) error
}

// NoticeFunc 用于向 server 请求发系统消息（队列溢出等）。
type NoticeFunc func(convID, body string)

// Queue 按 (会话, agent) 串行：每对一条 goroutine + 缓冲通道（决策 #6）。
// 深度超限丢弃并请求系统消息；同 MessageID 去重（已处理 / 处理中 / 已见过）。
type Queue struct {
	mu       sync.Mutex
	chans    map[string]chan Task
	inflight map[string]bool
	runner   TaskRunner
	notice   NoticeFunc
	st       *StateStore
	maxDepth int
	wg       sync.WaitGroup
}

func NewQueue(runner TaskRunner, notice NoticeFunc, st *StateStore, maxDepth int) *Queue {
	if maxDepth <= 0 {
		maxDepth = 5
	}
	return &Queue{
		chans: map[string]chan Task{}, inflight: map[string]bool{},
		runner: runner, notice: notice, st: st, maxDepth: maxDepth,
	}
}

// Enqueue 幂等投递；返回 false 表示被去重或丢弃。
func (q *Queue) Enqueue(t Task) bool {
	q.mu.Lock()
	if t.MessageID != "" && (q.st.IsProcessed(t.MessageID) || q.inflight[t.MessageID]) {
		q.mu.Unlock()
		return false
	}
	key := t.ConversationID + "|" + t.AgentName
	ch, ok := q.chans[key]
	if !ok {
		ch = make(chan Task, q.maxDepth)
		q.chans[key] = ch
		q.wg.Add(1)
		go q.work(key, ch)
	}
	if len(ch) >= q.maxDepth {
		q.mu.Unlock()
		log.Printf("[queue] 队列已满（%s，深度 %d），丢弃消息 %s", key, q.maxDepth, t.MessageID)
		if q.notice != nil {
			q.notice(t.ConversationID, fmt.Sprintf(
				"agent %s 的任务队列已满，消息 %s 的处理请求被丢弃。", t.AgentName, t.MessageID))
		}
		return false
	}
	if t.MessageID != "" {
		q.inflight[t.MessageID] = true
	}
	ch <- t // 容量已保证，不会阻塞
	q.mu.Unlock()
	return true
}

// Stop 关闭所有 worker 通道并等待其处理完剩余任务（用于优雅退出与测试收尾）。
func (q *Queue) Stop() {
	q.mu.Lock()
	chans := q.chans
	q.chans = map[string]chan Task{}
	q.mu.Unlock()
	for _, ch := range chans {
		close(ch)
	}
	q.wg.Wait()
}

func (q *Queue) work(key string, ch chan Task) {
	defer q.wg.Done()
	for t := range ch {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
		err := q.runner.Handle(ctx, t)
		cancel()

		q.mu.Lock()
		if t.MessageID != "" {
			delete(q.inflight, t.MessageID)
		}
		q.st.MarkSeen(t.MessageID)
		if err != nil {
			log.Printf("[queue] %s 处理失败: %v", key, err)
		} else {
			q.st.MarkProcessed(t.MessageID)
		}
		q.mu.Unlock()
	}
}
