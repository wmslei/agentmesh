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

// taskTimeout 是单个任务"等待工作目录锁 + 拉历史 + 执行 + 回帖"的总时限。
// 引入按工作目录串行后，任务可能排队等待同目录的前序任务，故从 15 分钟
// 放宽到 30 分钟，避免后序角色因等待而拿不到足够的执行时间。
const taskTimeout = 30 * time.Minute

// Queue 按会话串行：每会话一条 goroutine + 缓冲通道（决策 #6）。
// 同会话多角色（不同 agent）也串行：同会话多角色共享同一 cwd，并行跑会
// 文件 / git 提交冲突，会话级串行在根上消除该场景（§7.5 #1）。
// 深度超限丢弃并请求系统消息；同 (会话, agent, 消息) 去重（已处理 / 处理中）。
// 注意去重键必须带 agent：一条消息可以 @ 同一 client 上的多个 agent，
// 只按 MessageID 去重会把第二个及以后的 agent 的任务静默丢掉。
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

// taskKey 生成去重键：同一消息对不同 agent 是不同任务。
func taskKey(t Task) string {
	return t.ConversationID + "|" + t.AgentName + "|" + t.MessageID
}

// Enqueue 幂等投递；返回 false 表示被去重或丢弃。
func (q *Queue) Enqueue(t Task) bool {
	q.mu.Lock()
	if t.MessageID != "" && (q.st.IsProcessed(taskKey(t)) || q.inflight[taskKey(t)]) {
		q.mu.Unlock()
		return false
	}
	key := t.ConversationID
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
		q.inflight[taskKey(t)] = true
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
		ctx, cancel := context.WithTimeout(context.Background(), taskTimeout)
		err := q.runner.Handle(ctx, t)
		cancel()

		q.mu.Lock()
		if t.MessageID != "" {
			delete(q.inflight, taskKey(t))
		}
		q.st.MarkSeen(taskKey(t))
		if err != nil {
			log.Printf("[queue] %s 处理失败: %v", key, err)
		} else {
			q.st.MarkProcessed(taskKey(t))
		}
		q.mu.Unlock()
	}
}
