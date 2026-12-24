package server

import (
	"fmt"
	"strings"
	"sync"

	"agentmesh/protocol"
)

// Service 是消息入库 + mention 路由 + 防循环的核心。
type Service struct {
	store   *Store
	reg     *Registry
	hub     *Hub
	mu      sync.Mutex
	streaks map[string]int // conversationID → 无人类介入的连续 agent 消息数
}

func NewService(store *Store, reg *Registry, hub *Hub) *Service {
	return &Service{store: store, reg: reg, hub: hub, streaks: map[string]int{}}
}

// Post 处理一条消息：解析 mention → 入库 → 广播 → 路由（或防循环拦截）。
func (s *Service) Post(conversationID string, sender *protocol.Sender, body string) (*protocol.Message, error) {
	conv, err := s.store.GetConversation(conversationID)
	if err != nil {
		return nil, err
	}
	if conv == nil {
		return nil, fmt.Errorf("会话 %s 不存在", conversationID)
	}
	if strings.TrimSpace(body) == "" {
		return nil, fmt.Errorf("消息体不能为空")
	}

	mentions := ExtractMentions(body, s.reg.ResolveToken)
	// 防自我回声：agent 常把任务里的 @token 复制进回复开头，
	// 若不过滤会再次路由给自己形成死循环；agent 永远不能触发自己。
	if sender != nil && sender.Kind == "agent" && sender.Token != "" {
		filtered := make([]protocol.Mention, 0, len(mentions))
		for _, m := range mentions {
			if m.Token != sender.Token {
				filtered = append(filtered, m)
			}
		}
		mentions = filtered
	}
	msg, err := s.store.AppendMessage(conversationID, sender, body, mentions)
	if err != nil {
		return nil, err
	}
	s.hub.BroadcastUsers(protocol.Event{Type: protocol.EventMessage, Data: protocol.MessageEvent{Message: *msg}})

	// 防循环：人类发言重置计数；agent 消息累加，超限则只入库不路由（决策 #9）。
	if sender != nil && sender.Kind == "user" {
		s.mu.Lock()
		s.streaks[conversationID] = 0
		s.mu.Unlock()
	}
	if sender != nil && sender.Kind == "agent" {
		s.mu.Lock()
		s.streaks[conversationID]++
		streak := s.streaks[conversationID]
		s.mu.Unlock()
		if streak > conv.AutoRoundLimit {
			s.Notice(conversationID, fmt.Sprintf(
				"自动协作轮次已达上限（%d 条连续 agent 消息），已停止路由；人类发言后恢复。", conv.AutoRoundLimit))
			return msg, nil
		}
	}

	for _, m := range mentions {
		if s.reg.IsOnline(m.ClientID) {
			s.hub.Push(m.ClientID, protocol.Event{
				Type: protocol.EventMention,
				Data: protocol.MentionEvent{
					ConversationID: conversationID,
					Token:          m.Token,
					ClientID:       m.ClientID,
					AgentName:      m.AgentName,
					MessageID:      msg.ID,
					Seq:            msg.Seq,
				},
			})
		} else {
			s.Notice(conversationID, fmt.Sprintf(
				"%s 当前离线或不可用，消息未能送达。", m.Token))
		}
	}
	return msg, nil
}

// PendingMentions 返回游标之后的消息中发给指定 client 的 mention 事件及新游标。
// 差量补偿的服务端入口："该谁领"的判定只存在于这里（基于入库时解析的结构化
// mentions），client 拉到的就是可直接入队的事件，不做任何身份过滤。
func (s *Service) PendingMentions(clientID, conversationID string, after int64) ([]protocol.MentionEvent, int64, error) {
	msgs, err := s.store.Messages(conversationID, after, 0)
	if err != nil {
		return nil, after, err
	}
	events := []protocol.MentionEvent{}
	cursor := after
	for _, m := range msgs {
		cursor = m.Seq
		for _, men := range m.Mentions {
			if men.ClientID != clientID {
				continue
			}
			events = append(events, protocol.MentionEvent{
				ConversationID: conversationID,
				Token:          men.Token,
				ClientID:       men.ClientID,
				AgentName:      men.AgentName,
				MessageID:      m.ID,
				Seq:            m.Seq,
			})
		}
	}
	return events, cursor, nil
}

// Notice 发一条无发送者的系统消息（决策 #8：不可用/未绑定/队列溢出等）。
func (s *Service) Notice(conversationID, body string) (*protocol.Message, error) {
	msg, err := s.store.AppendMessage(conversationID, nil, body, nil)
	if err != nil {
		return nil, err
	}
	s.hub.BroadcastUsers(protocol.Event{Type: protocol.EventMessage, Data: protocol.MessageEvent{Message: *msg}})
	return msg, nil
}

// BroadcastRoster 向所有前端订阅者推送会话名单变化。
func (s *Service) BroadcastRoster(conversationID string) {
	roster, err := s.reg.RosterFor(conversationID)
	if err != nil {
		return
	}
	s.hub.BroadcastUsers(protocol.Event{
		Type: protocol.EventRosterChanged,
		Data: protocol.RosterEvent{ConversationID: conversationID, Roster: roster},
	})
}
