package server

import (
	"testing"

	"agentmesh/protocol"
)

// seedUser 往 users 表塞一个用户（权限校验按 role 走，测试不需要真密码）。
func seedUser(t *testing.T, s *Store, id, username, role string) {
	t.Helper()
	if _, err := s.DB().Exec(
		`INSERT INTO users (id, username, password_hash, role, created_at) VALUES (?,?,?,?,'2026-01-01T00:00:00Z')`,
		id, username, "x", role); err != nil {
		t.Fatal(err)
	}
}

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

	conv, err := s.CreateConversation("", "测试", "", 20, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	svc := NewService(s, reg, NewHub())
	seedUser(t, s, "admin", "admin", "admin")
	human := &protocol.Sender{Kind: "user", UserID: "admin", Display: "admin"}
	if _, err := svc.Post(conv.ID, human, "@copilot:my-ubuntu 让claude查天气 @claude:my-mac 也看下", ""); err != nil {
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

	conv, err := s.CreateConversation("", "测试", "", 20, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	svc := NewService(s, reg, NewHub())
	seedUser(t, s, "admin", "admin", "admin")
	human := &protocol.Sender{Kind: "user", UserID: "admin", Display: "admin"}
	sender := &protocol.Sender{
		Kind: "agent", ClientID: cl.ID, AgentID: "a_codex",
		Token: "@codex:my-mac", Display: "Codex",
	}

	// 触发链：admin 发起 → agent 回复（带 trigger），mention 按 admin 权限过滤
	task, err := svc.Post(conv.ID, human, "@codex:my-mac 查天气", "")
	if err != nil {
		t.Fatal(err)
	}

	// 自我 token + 他人 token：只过滤自己
	msg, err := svc.Post(conv.ID, sender, "@codex:my-mac 好的。@claude:my-mac 帮忙补充穿衣建议", task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(msg.Mentions) != 1 || msg.Mentions[0].Token != "@claude:my-mac" {
		t.Fatalf("应只保留对他人的 mention，实际 %+v", msg.Mentions)
	}

	// 仅含自我 token：过滤后无 mention，不再触发路由
	msg2, err := svc.Post(conv.ID, sender, "@codex:my-mac 查完了，结果是晴。", task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(msg2.Mentions) != 0 {
		t.Fatalf("仅含自我 token 的消息 mention 应为空，实际 %+v", msg2.Mentions)
	}
}

// TestMentionPermissions：@ 权限硬校验（入库前静默剥离未授权 mention）。
// public agent 人人可 @；private 需管理员授权；admin 不受限；
// agent 转述按触发链回溯到的发起用户权限过滤；无触发链一律剥离。
func TestMentionPermissions(t *testing.T) {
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
			Agents: []protocol.AgentInfo{{Name: "codex", Kind: "codex"}, {Name: "claude", Kind: "claude-code"}, {Name: "copilot", Kind: "copilot"}},
		}); err != nil {
			t.Fatal(err)
		}
		reg.MarkOnline(cl.id, true)
	}
	seedUser(t, s, "admin", "admin", "admin")
	seedUser(t, s, "u1", "user1", "user")

	conv, err := s.CreateConversation("", "测试", "", 20, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	svc := NewService(s, reg, NewHub())
	u1 := &protocol.Sender{Kind: "user", UserID: "u1", Display: "user1"}
	admin := &protocol.Sender{Kind: "user", UserID: "admin", Display: "admin"}

	// claude:my-mac 设为 public，copilot:my-ubuntu 保持 private
	if err := reg.SetAgentPublic(mac.ID, "claude", true); err != nil {
		t.Fatal(err)
	}

	// 1. public：任意用户可 @
	m, err := svc.Post(conv.ID, u1, "@claude:my-mac 查天气", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Mentions) != 1 {
		t.Fatalf("public agent 应可被 @，实际 %+v", m.Mentions)
	}

	// 2. private 未授权：静默剥离
	m, err = svc.Post(conv.ID, u1, "@copilot:my-ubuntu 帮忙看下", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Mentions) != 0 {
		t.Fatalf("private 未授权应剥离，实际 %+v", m.Mentions)
	}
	evs, _, err := svc.PendingMentions(ubuntu.ID, conv.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 0 {
		t.Fatalf("被剥离的 mention 不应路由，实际 %+v", evs)
	}

	// 3. admin 不受限
	m, err = svc.Post(conv.ID, admin, "@copilot:my-ubuntu 帮忙看下", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Mentions) != 1 {
		t.Fatalf("admin 应不受限，实际 %+v", m.Mentions)
	}

	// 4. 授权后可 @
	if err := reg.ReplaceUserGrants("u1", []protocol.AgentRef{{ClientID: ubuntu.ID, AgentName: "copilot"}}); err != nil {
		t.Fatal(err)
	}
	m, err = svc.Post(conv.ID, u1, "@copilot:my-ubuntu 再试", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Mentions) != 1 {
		t.Fatalf("授权后应可 @，实际 %+v", m.Mentions)
	}

	// 5. agent 转述：按触发链回溯到发起用户 u1 的权限
	//    u1 有 copilot 授权 → 保留
	task, err := svc.Post(conv.ID, u1, "@claude:my-mac 让codex安排", "")
	if err != nil {
		t.Fatal(err)
	}
	codexSender := &protocol.Sender{Kind: "agent", ClientID: mac.ID, AgentID: "a_codex", Token: "@codex:my-mac", Display: "Codex"}
	m, err = svc.Post(conv.ID, codexSender, "@codex:my-mac 转给 @copilot:my-ubuntu 处理", task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Mentions) != 1 || m.Mentions[0].AgentName != "copilot" {
		t.Fatalf("发起用户有授权时应保留，实际 %+v", m.Mentions)
	}

	//    撤销授权后同样链路 → 剥离（防"借道"）
	if err := reg.ReplaceUserGrants("u1", nil); err != nil {
		t.Fatal(err)
	}
	task2, err := svc.Post(conv.ID, u1, "@claude:my-mac 再安排", "")
	if err != nil {
		t.Fatal(err)
	}
	m, err = svc.Post(conv.ID, codexSender, "@codex:my-mac 转给 @copilot:my-ubuntu 处理", task2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Mentions) != 0 {
		t.Fatalf("发起用户无授权时应剥离，实际 %+v", m.Mentions)
	}

	// 6. 无触发链的 agent 消息：全部剥离
	m, err = svc.Post(conv.ID, codexSender, "@codex:my-mac 自言自语 @claude:my-mac @copilot:my-ubuntu", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Mentions) != 0 {
		t.Fatalf("无触发链应剥离全部 mention，实际 %+v", m.Mentions)
	}
}
