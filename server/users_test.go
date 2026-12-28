package server

import (
	"testing"
)

func newTestUsers(t *testing.T) (*Store, *UserManager) {
	t.Helper()
	s := newTestStore(t)
	return s, NewUserManager(s.DB())
}

func TestDefaultAdmin(t *testing.T) {
	_, um := newTestUsers(t)
	u, err := um.EnsureDefaultAdmin("admin", "admin123")
	if err != nil {
		t.Fatal(err)
	}
	if u.Role != "admin" {
		t.Fatalf("默认账号 role = %q，期望 admin", u.Role)
	}
	// 幂等：再次调用返回同一个账号
	u2, err := um.EnsureDefaultAdmin("admin", "admin123")
	if err != nil || u2.ID != u.ID {
		t.Fatalf("EnsureDefaultAdmin 不幂等: %v %v", u2, err)
	}
	got, _, err := um.Login("admin", "admin123")
	if err != nil || got.ID != u.ID {
		t.Fatalf("默认 admin 登录失败: %v", err)
	}
}

func TestRegisterLoginLogout(t *testing.T) {
	_, um := newTestUsers(t)

	u, token, err := um.Register("alice", "secret123")
	if err != nil {
		t.Fatal(err)
	}
	if u.Role != "user" {
		t.Fatalf("注册账号 role = %q，期望 user", u.Role)
	}
	if got := um.Authenticate(token); got == nil || got.ID != u.ID {
		t.Fatal("注册返回的 token 应立即可用")
	}

	// 重复用户名
	if _, _, err := um.Register("alice", "another123"); err == nil {
		t.Fatal("重复用户名应报错")
	}
	// 弱密码 / 非法用户名
	if _, _, err := um.Register("bob", "123"); err == nil {
		t.Fatal("短密码应报错")
	}
	if _, _, err := um.Register(" bad name", "secret123"); err == nil {
		t.Fatal("非法用户名应报错")
	}

	// 登录 + 错误密码
	loggedIn, loginToken, err := um.Login("alice", "secret123")
	if err != nil || loggedIn.ID != u.ID || loginToken == "" {
		t.Fatalf("登录失败: %v", err)
	}
	if _, _, err := um.Login("alice", "wrong"); err == nil {
		t.Fatal("错误密码应报错")
	}

	// 登出后会话失效
	if err := um.Logout(loginToken); err != nil {
		t.Fatal(err)
	}
	if um.Authenticate(loginToken) != nil {
		t.Fatal("登出后 token 应失效")
	}
	// 原 token 不受影响
	if um.Authenticate(token) == nil {
		t.Fatal("其他会话不应被登出影响")
	}
}

func TestPasswordHashRoundTrip(t *testing.T) {
	enc, err := hashPassword("secret123")
	if err != nil {
		t.Fatal(err)
	}
	if !verifyPassword("secret123", enc) {
		t.Fatal("正确密码校验失败")
	}
	if verifyPassword("secret124", enc) {
		t.Fatal("错误密码校验不应通过")
	}
	if verifyPassword("secret123", "garbage") {
		t.Fatal("非法哈希串不应通过")
	}
}

func TestClientOwnershipAndDelete(t *testing.T) {
	s, um := newTestUsers(t)
	reg, err := NewRegistry(s.DB())
	if err != nil {
		t.Fatal(err)
	}
	alice, _, err := um.Register("alice", "secret123")
	if err != nil {
		t.Fatal(err)
	}
	admin := &UserRecord{ID: "u_admin", Username: "admin", Role: "admin"}

	_, tokenA, err := reg.Issue("alpha", "", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := reg.Issue("beta", "", admin.ID); err != nil {
		t.Fatal(err)
	}

	// alice 只看得到自己的
	mine, err := reg.ListClientsFor(alice)
	if err != nil {
		t.Fatal(err)
	}
	if len(mine) != 1 || mine[0].Name != "alpha" || mine[0].OwnerName != "alice" {
		t.Fatalf("alice 的 client 列表错误: %+v", mine)
	}
	// admin 看全部
	all, err := reg.ListClientsFor(admin)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 {
		t.Fatalf("admin 应看到 2 个 client，得到 %d", len(all))
	}

	// device token 可用
	if reg.Authenticate(tokenA) == nil {
		t.Fatal("device token 应可认证")
	}
	// 删除后 token 失效、列表消失
	if err := reg.DeleteClient(mine[0].ID); err != nil {
		t.Fatal(err)
	}
	if reg.Authenticate(tokenA) != nil {
		t.Fatal("删除 client 后 device token 应失效")
	}
	all, _ = reg.ListClientsFor(admin)
	if len(all) != 1 || all[0].Name != "beta" {
		t.Fatalf("删除后列表错误: %+v", all)
	}
}

func TestConversationOwnerRoundTrip(t *testing.T) {
	s, um := newTestUsers(t)
	u, _, err := um.Register("alice", "secret123")
	if err != nil {
		t.Fatal(err)
	}
	conv, err := s.CreateConversation("demo", "演示", "", 20, u.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.GetConversation(conv.ID)
	if err != nil || got == nil {
		t.Fatal(err)
	}
	if got.OwnerID != u.ID || got.OwnerName != "alice" {
		t.Fatalf("会话归属往返失败: %+v", got)
	}
	list, err := s.ListConversations()
	if err != nil || len(list) != 1 || list[0].OwnerName != "alice" {
		t.Fatalf("会话列表归属失败: %+v %v", list, err)
	}
}
