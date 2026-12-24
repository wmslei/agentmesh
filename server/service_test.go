package server

import (
	"testing"

	"agentmesh/protocol"
)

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
