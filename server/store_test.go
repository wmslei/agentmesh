package server

import (
	"path/filepath"
	"testing"

	"agentmesh/protocol"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := NewStore(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestSeqIncrementAndMentionsRoundTrip(t *testing.T) {
	s := newTestStore(t)
	conv, err := s.CreateConversation("demo", "演示会话", "", 20, "")
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}

	m1, err := s.AppendMessage(conv.ID, nil, "第一条（系统）", nil)
	if err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}
	m2, err := s.AppendMessage(conv.ID, &protocol.Sender{Kind: "agent", Token: "@echo:alpha", Display: "echo@alpha"},
		"回应 @echo:beta", []protocol.Mention{{Token: "@echo:beta", AgentName: "echo", ClientName: "beta"}})
	if err != nil {
		t.Fatalf("AppendMessage: %v", err)
	}
	if m2.Seq != m1.Seq+1 {
		t.Fatalf("seq 不连续: %d → %d", m1.Seq, m2.Seq)
	}

	msgs, err := s.Messages(conv.ID, 0, 10)
	if err != nil {
		t.Fatalf("Messages: %v", err)
	}
	if len(msgs) != 2 {
		t.Fatalf("期望 2 条，得到 %d", len(msgs))
	}
	if len(msgs[1].Mentions) != 1 || msgs[1].Mentions[0].AgentName != "echo" {
		t.Fatalf("mentions 往返失败: %+v", msgs[1].Mentions)
	}
	if msgs[0].Sender != nil {
		t.Fatalf("系统消息 sender 应为 nil: %+v", msgs[0].Sender)
	}

	// 增量查询
	msgs, err = s.Messages(conv.ID, m1.Seq, 10)
	if err != nil {
		t.Fatalf("Messages(after): %v", err)
	}
	if len(msgs) != 1 || msgs[0].ID != m2.ID {
		t.Fatalf("after 过滤失败: %+v", msgs)
	}

	latest, err := s.LatestSeq(conv.ID)
	if err != nil || latest != m2.Seq {
		t.Fatalf("LatestSeq = %d, err = %v", latest, err)
	}
}

func TestCreateConversationDuplicateID(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.CreateConversation("demo", "A", "", 20, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateConversation("demo", "B", "", 20, ""); err == nil {
		t.Fatal("重复 id 应报错")
	}
}

func TestRegistryProjectsRoundTrip(t *testing.T) {
	s := newTestStore(t)
	reg, err := NewRegistry(s.DB())
	if err != nil {
		t.Fatal(err)
	}
	cl, _, err := reg.Issue("alpha", "", "")
	if err != nil {
		t.Fatal(err)
	}
	req := protocol.RegisterRequest{
		ClientName: "alpha",
		Agents:     []protocol.AgentInfo{{Name: "echo", Kind: "echo"}},
		Projects:   []string{"demo", "proj-a"},
	}
	if err := reg.Register(cl.ID, req); err != nil {
		t.Fatal(err)
	}
	got, err := reg.ProjectsFor(cl.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || !reg.HasProject(cl.ID, "demo") || !reg.HasProject(cl.ID, "proj-a") {
		t.Fatalf("Projects 往返失败: %v", got)
	}
	// 重新注册（替换语义）：旧绑定应被清掉
	if err := reg.Register(cl.ID, protocol.RegisterRequest{ClientName: "alpha"}); err != nil {
		t.Fatal(err)
	}
	if reg.HasProject(cl.ID, "demo") {
		t.Fatal("重新注册后旧绑定应被清除")
	}
}
