package server

import (
	"testing"

	"agentmesh/protocol"
)

// TestPendingMentions：差量补偿查询按调用方 client 只返回发给它的 mention 事件
// （路由判定只在 server 一处）；游标随扫描推进，重复查询不重复返回。
func TestPendingMentions(t *testing.T) {
	s := newTestStore(t)
	reg, err := NewRegistry(s.DB())
	if err != nil {
		t.Fatal(err)
	}
	mac, _, err := reg.Issue("my-mac", "", "")
	if err != nil {
		t.Fatal(err)
	}
	ubuntu, _, err := reg.Issue("my-ubuntu", "", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, cl := range []struct {
		id, name string
	}{
		{mac.ID, "my-mac"}, {ubuntu.ID, "my-ubuntu"},
	} {
		if err := reg.Register(cl.id, cl.name, protocol.RegisterRequest{
			Agents: []protocol.AgentInfo{{Name: "copilot", Kind: "copilot"}, {Name: "claude", Kind: "claude-code"}},
		}); err != nil {
			t.Fatal(err)
		}
		reg.MarkOnline(cl.id, true)
	}

	conv, err := s.CreateConversation("", "测试", "", 20, "")
	if err != nil {
		t.Fatal(err)
	}
	svc := NewService(s, reg, NewHub())
	human := &protocol.Sender{Kind: "user", UserID: "admin", Display: "admin"}
	if _, err := svc.Post(conv.ID, human, "@copilot:my-ubuntu 让claude查天气 @claude:my-mac 也看下"); err != nil {
		t.Fatal(err)
	}

	// 各自只拿到发给自己的事件
	evs, cursor, err := svc.PendingMentions(ubuntu.ID, conv.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 1 || evs[0].Token != "@copilot:my-ubuntu" || evs[0].AgentName != "copilot" {
		t.Fatalf("my-ubuntu 应只拿到发给它的 copilot mention，实际 %+v", evs)
	}
	evs2, _, err := svc.PendingMentions(mac.ID, conv.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs2) != 1 || evs2[0].Token != "@claude:my-mac" {
		t.Fatalf("my-mac 应只拿到发给它的 claude mention，实际 %+v", evs2)
	}

	// 游标推进后不再重复返回
	evs3, _, err := svc.PendingMentions(ubuntu.ID, conv.ID, cursor)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs3) != 0 {
		t.Fatalf("新游标后不应有事件，实际 %+v", evs3)
	}
}

// TestPostAgentSelfMentionFiltered：agent 回复里复述自己的 token（回声）应被过滤，
// 否则服务端会把消息再次路由给自己形成死循环；对他人 agent 的 mention 正常保留。
func TestPostAgentSelfMentionFiltered(t *testing.T) {
	s := newTestStore(t)
	reg, err := NewRegistry(s.DB())
	if err != nil {
		t.Fatal(err)
	}
	cl, _, err := reg.Issue("my-mac", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(cl.ID, "my-mac", protocol.RegisterRequest{
		Agents: []protocol.AgentInfo{
			{Name: "codex", Kind: "codex"},
			{Name: "claude", Kind: "claude-code"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	reg.MarkOnline(cl.ID, true)

	conv, err := s.CreateConversation("", "测试", "", 20, "")
	if err != nil {
		t.Fatal(err)
	}
	svc := NewService(s, reg, NewHub())
	sender := &protocol.Sender{
		Kind: "agent", ClientID: cl.ID, AgentID: "a_codex",
		Token: "@codex:my-mac", Display: "Codex",
	}

	// 自我 token + 他人 token：只过滤自己
	msg, err := svc.Post(conv.ID, sender, "@codex:my-mac 好的。@claude:my-mac 帮忙补充穿衣建议")
	if err != nil {
		t.Fatal(err)
	}
	if len(msg.Mentions) != 1 || msg.Mentions[0].Token != "@claude:my-mac" {
		t.Fatalf("应只保留对他人的 mention，实际 %+v", msg.Mentions)
	}

	// 仅含自我 token：过滤后无 mention，不再触发路由
	msg2, err := svc.Post(conv.ID, sender, "@codex:my-mac 查完了，结果是晴。")
	if err != nil {
		t.Fatal(err)
	}
	if len(msg2.Mentions) != 0 {
		t.Fatalf("仅含自我 token 的消息 mention 应为空，实际 %+v", msg2.Mentions)
	}
}
