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

// Post 处理一条消息：解析 mention → 权限过滤 → 入库 → 广播 → 路由（或防循环拦截）。
// triggerMessageID 仅 agent 消息使用：触发它的上游消息 id，server 沿触发链
// 回溯到发起的人类用户，用其权限约束本条消息的 mention（缺失则剥离全部 mention）。
func (s *Service) Post(conversationID string, sender *protocol.Sender, body string, triggerMessageID string) (*protocol.Message, error) {
	conv, err := s.store.GetConversation(conversationID)
	if err != nil {
		return nil, err
	}
	if conv == nil {
		return nil, fmt.Errorf("会话 %s 不存在", conversationID)
	}
	// closed 为终态：拒收一切新消息（用户与 agent 一视同仁；在途任务的回复同样被拒，
	// client 侧记日志即可）。关闭本身走 Notice/AppendMessage，不经此检查。
	if conv.Status == "closed" {
		return nil, fmt.Errorf("会话已关闭，拒收新消息")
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
	// 权限硬校验：未授权的 mention 静默剥离，不入库、不路由。
	// 人类消息按发送者权限；agent 消息沿触发链按发起用户权限（防"借道"：
	// 无权限用户诱导有权限的 agent 去 @ 无权限的 agent）。
	if sender != nil && sender.Kind != "system" {
		userID, role := s.mentionAuthority(sender, triggerMessageID)
		mentions = s.reg.filterMentionsByPerm(userID, role, mentions)
	}
	msg, err := s.store.AppendMessage(conversationID, sender, body, mentions, triggerMessageID)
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

// mentionAuthority 决定一条消息的 mention 按谁的权限过滤：
//   - 人类消息：发送者本人；
//   - agent 消息：沿触发链回溯到发起的人类用户；链断/缺失返回空（全部剥离）。
func (s *Service) mentionAuthority(sender *protocol.Sender, triggerMessageID string) (userID, role string) {
	if sender.Kind == "user" {
		return sender.UserID, s.store.UserRole(sender.UserID)
	}
	origin := s.originUserID(triggerMessageID)
	if origin == "" {
		return "", ""
	}
	return origin, s.store.UserRole(origin)
}

// originUserID 沿 trigger_message_id 链回溯到发起的人类消息，返回其用户 id。
// 深度上限 + visited 防环；链断（消息不存在/无 trigger/全是 agent 消息）返回空。
func (s *Service) originUserID(triggerMessageID string) string {
	cur := triggerMessageID
	seen := map[string]bool{}
	for depth := 0; cur != "" && depth < 20; depth++ {
		if seen[cur] {
			return ""
		}
		seen[cur] = true
		m, err := s.store.MessageByID(cur)
		if err != nil || m == nil {
			return ""
		}
		if m.Sender != nil && m.Sender.Kind == "user" {
			return m.Sender.UserID
		}
		cur = m.TriggerMessageID
	}
	return ""
}

// OriginUserID 是 originUserID 的导出版（api 层 metadata roster 软过滤用）。
func (s *Service) OriginUserID(triggerMessageID string) string {
	return s.originUserID(triggerMessageID)
}

// Notice 发一条无发送者的系统消息（决策 #8：不可用/未绑定/队列溢出等）。
func (s *Service) Notice(conversationID, body string) (*protocol.Message, error) {
	msg, err := s.store.AppendMessage(conversationID, nil, body, nil, "")
	if err != nil {
		return nil, err
	}
	s.hub.BroadcastUsers(protocol.Event{Type: protocol.EventMessage, Data: protocol.MessageEvent{Message: *msg}})
	return msg, nil
}

// CloseConversation 关闭会话（终态，暂不提供 reopen）：置状态 → 落系统消息 →
// 向绑定了该会话的所有 client 推送 conversation_closed（client 据此禁用本地
// project）。推送是尽力而为：断线遗漏由注册响应的 closed_projects 兜底同步。
// 关闭不取消在途任务；其回复会在 Post 处被拒收。
func (s *Service) CloseConversation(conversationID, actor string) error {
	conv, err := s.store.GetConversation(conversationID)
	if err != nil {
		return err
	}
	if conv == nil {
		return fmt.Errorf("会话 %s 不存在", conversationID)
	}
	changed, err := s.store.CloseConversation(conversationID)
	if err != nil {
		return err
	}
	if !changed {
		return fmt.Errorf("会话已处于关闭状态")
	}
	s.Notice(conversationID, fmt.Sprintf("会话已由 %s 关闭，不再接收新消息。", actor))
	// 前端同步：广播关闭事件（用户流转发全部事件类型），列表/输入框据此置灰
	s.hub.BroadcastUsers(protocol.Event{
		Type: protocol.EventConversationClosed,
		Data: protocol.ConversationClosedEvent{ConversationID: conversationID},
	})
	clients, err := s.reg.ClientsForConversation(conversationID)
	if err != nil {
		return err
	}
	for _, cid := range clients {
		s.hub.Push(cid, protocol.Event{
			Type: protocol.EventConversationClosed,
			Data: protocol.ConversationClosedEvent{ConversationID: conversationID},
		})
	}
	return nil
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
