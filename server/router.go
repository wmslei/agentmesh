package server

import (
	"sync"

	"agentmesh/protocol"
)

// usersChannel 是前端用户通道的伪 client id。
const usersChannel = "__users__"

// Hub 管理每 client 一个（或多个）SSE 订阅通道。
// 不变量：通知允许丢失——通道满时直接丢弃，正确性靠 client 的游标补偿（设计文档 4.2）。
type Hub struct {
	mu   sync.Mutex
	subs map[string]map[chan protocol.Event]struct{}
	// activeStreams 记录当前持有活动 SSE 连接的 client id，用于限制每个 client 仅一条连接。
	// 与 subs 分开：subs 允许同 id 多通道（用户通道 __users__ 就是多订阅者），但 client 连接要唯一。
	activeStreams map[string]bool
}

func NewHub() *Hub {
	return &Hub{
		subs:          map[string]map[chan protocol.Event]struct{}{},
		activeStreams: map[string]bool{},
	}
}

// ClaimStream 标记 client id 即将建立 SSE 连接；若已有活动连接则返回 false。
// client 与 server 之间是长连接，限制每 client 仅一条，防止同 token 多开互相抢消息（设计文档 7.5）。
func (h *Hub) ClaimStream(id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.activeStreams[id] {
		return false
	}
	h.activeStreams[id] = true
	return true
}

// ReleaseStream 释放 client id 的活动连接标记（连接断开时调用）。
func (h *Hub) ReleaseStream(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.activeStreams, id)
}

func (h *Hub) Subscribe(id string) (<-chan protocol.Event, func()) {
	ch := make(chan protocol.Event, 32)
	h.mu.Lock()
	if h.subs[id] == nil {
		h.subs[id] = map[chan protocol.Event]struct{}{}
	}
	h.subs[id][ch] = struct{}{}
	h.mu.Unlock()

	cancel := func() {
		h.mu.Lock()
		if set := h.subs[id]; set != nil {
			delete(set, ch)
			if len(set) == 0 {
				delete(h.subs, id)
			}
		}
		h.mu.Unlock()
	}
	return ch, cancel
}

// Push 非阻塞投递；通道满或无订阅者时丢弃。
func (h *Hub) Push(id string, ev protocol.Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs[id] {
		select {
		case ch <- ev:
		default: // 丢弃：通知可丢
		}
	}
}

func (h *Hub) BroadcastUsers(ev protocol.Event) {
	h.Push(usersChannel, ev)
}
