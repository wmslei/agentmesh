package server

import (
	"strings"
	"testing"
	"time"

	"agentmesh/protocol"
)

// TestCloseConversationStatus：状态迁移 open → closed（终态）；
// 重复关闭与会话不存在均返回 false。
func TestCloseConversationStatus(t *testing.T) {
	s := newTestStore(t)
	conv, err := s.CreateConversation("", "测试", "", 20, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if conv.Status != "open" {
		t.Fatalf("新会话应为 open，实际 %q", conv.Status)
	}
	ok, err := s.CloseConversation(conv.ID)
	if err != nil || !ok {
		t.Fatalf("关闭应成功: ok=%v err=%v", ok, err)
	}
	got, err := s.GetConversation(conv.ID)
	if err != nil || got == nil || got.Status != "closed" {
		t.Fatalf("状态应为 closed: %+v err=%v", got, err)
	}
	if ok, _ := s.CloseConversation(conv.ID); ok {
		t.Fatal("重复关闭应返回 false")
	}
	if ok, _ := s.CloseConversation("nope"); ok {
		t.Fatal("关闭不存在的会话应返回 false")
	}
}

// TestConversationClosed：关闭后——
//  1. Post 拒收新消息（用户与 agent 一视同仁）；
//  2. 关闭通知以系统消息落库；
//  3. conversation_closed 只推给绑定了该会话的 client；
//  4. ClosedProjectsFor 供注册同步返回已关闭会话（未绑定 client 为空）。
func TestConversationClosed(t *testing.T) {
	s := newTestStore(t)
	reg, err := NewRegistry(s.DB())
	if err != nil {
		t.Fatal(err)
	}
	mac, _, err := reg.Issue("my-mac", "", "")
	if err != nil {
		t.Fatal(err)
	}
	other, _, err := reg.Issue("other", "", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, cl := range []struct {
		id, name string
		projects []string
	}{{mac.ID, "my-mac", []string{"p1"}}, {other.ID, "other", nil}} {
		if err := reg.Register(cl.id, cl.name, protocol.RegisterRequest{
			Agents:   []protocol.AgentInfo{{Name: "copilot", Kind: "copilot"}},
			Projects: cl.projects,
		}); err != nil {
			t.Fatal(err)
		}
	}

	hub := NewHub()
	chMac, cancelMac := hub.Subscribe(mac.ID)
	defer cancelMac()
	chOther, cancelOther := hub.Subscribe(other.ID)
	defer cancelOther()

	svc := NewService(s, reg, hub)
	seedUser(t, s, "u1", "alice", "user")
	conv, err := s.CreateConversation("p1", "测试", "", 20, "u1", nil)
	if err != nil {
		t.Fatal(err)
	}
	human := &protocol.Sender{Kind: "user", UserID: "u1", Display: "alice"}
	if _, err := svc.Post(conv.ID, human, "hello", ""); err != nil {
		t.Fatal(err)
	}

	if err := svc.CloseConversation("p1", "alice"); err != nil {
		t.Fatal(err)
	}
	if err := svc.CloseConversation("p1", "alice"); err == nil {
		t.Fatal("重复关闭应报错")
	}

	// 关闭后 Post 拒收新消息（用户与 agent 一视同仁）
	if _, err := svc.Post("p1", human, "还在发?", ""); err == nil {
		t.Fatal("关闭后应拒收用户消息")
	}
	agentSender := &protocol.Sender{Kind: "agent", ClientID: mac.ID, Token: "@copilot:my-mac", Display: "copilot"}
	if _, err := svc.Post("p1", agentSender, "回复", ""); err == nil {
		t.Fatal("关闭后应拒收 agent 消息")
	}

	// 关闭通知以系统消息落库（hello + 关闭通知 = 2 条）
	msgs, err := s.Messages("p1", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 2 {
		t.Fatalf("应有 2 条消息（hello + 关闭通知），实际 %d", len(msgs))
	}
	last := msgs[len(msgs)-1]
	if last.Sender != nil || !strings.Contains(last.Body, "关闭") {
		t.Fatalf("最后一条应为关闭系统消息: %+v", last)
	}

	// conversation_closed 只推给绑定会话的 client
	select {
	case ev := <-chMac:
		if ev.Type != protocol.EventConversationClosed {
			t.Fatalf("my-mac 应收到关闭事件，实际 %q", ev.Type)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("my-mac 未收到关闭事件")
	}
	select {
	case ev := <-chOther:
		t.Fatalf("未绑定 client 不应收到关闭事件: %+v", ev)
	case <-time.After(100 * time.Millisecond):
	}

	// 注册同步：绑定 client 能查到已关闭会话，未绑定的为空
	closed, err := reg.ClosedProjectsFor(mac.ID)
	if err != nil || len(closed) != 1 || closed[0] != "p1" {
		t.Fatalf("ClosedProjectsFor(my-mac) 应为 [p1]: %v err=%v", closed, err)
	}
	closedOther, err := reg.ClosedProjectsFor(other.ID)
	if err != nil || len(closedOther) != 0 {
		t.Fatalf("ClosedProjectsFor(other) 应为空: %v err=%v", closedOther, err)
	}
}

// TestCanCloseConversation：关闭权限 = admin 或会话 owner；
// 无主会话（旧数据，owner 为空）仅 admin 可关。
func TestCanCloseConversation(t *testing.T) {
	owner := &UserRecord{ID: "u1", Role: "user"}
	other := &UserRecord{ID: "u2", Role: "user"}
	admin := &UserRecord{ID: "a1", Role: "admin"}
	conv := &protocol.Conversation{OwnerID: "u1", Status: "open"}
	ownerless := &protocol.Conversation{Status: "open"}

	if !canCloseConversation(owner, conv) {
		t.Error("owner 应可关闭")
	}
	if canCloseConversation(other, conv) {
		t.Error("非 owner 不应可关闭")
	}
	if !canCloseConversation(admin, conv) {
		t.Error("admin 应可关闭")
	}
	if canCloseConversation(owner, ownerless) {
		t.Error("无主会话普通用户不应可关闭")
	}
	if !canCloseConversation(admin, ownerless) {
		t.Error("admin 应可关闭无主会话")
	}
	if canCloseConversation(nil, conv) {
		t.Error("未鉴权不应可关闭")
	}
}
