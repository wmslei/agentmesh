package server

import (
	"database/sql"
	"errors"
	"testing"

	"agentmesh/protocol"
)

func meta(repo, branch string) *protocol.ConversationMetadata {
	if repo == "" {
		return nil
	}
	cfg := map[string]string{protocol.GitConfigRepo: repo}
	if branch != "" {
		cfg[protocol.GitConfigBranch] = branch
	}
	return &protocol.ConversationMetadata{
		Workspace: &protocol.Workspace{Provider: protocol.WorkspaceGitProvider, Config: cfg},
	}
}

// TestWorkspaceLeaseCreateConflict：工作区资源在 open 会话间唯一——
// git provider 下同 repo+branch 冲突；换分支/换仓库不冲突；
// 未声明分支（缺省远端默认分支，server 无法预知）按通配处理：
// 与同仓库任意分支冲突。
func TestWorkspaceLeaseCreateConflict(t *testing.T) {
	s := newTestStore(t)
	repo := "github.com/o/r"

	c1, err := s.CreateConversation("", "c1", "", 20, "", meta(repo, "main"))
	if err != nil {
		t.Fatal(err)
	}
	if got := c1.Metadata.GetWorkspace(); got == nil || got.Get(protocol.GitConfigRepo) != repo || got.Get(protocol.GitConfigBranch) != "main" {
		t.Fatalf("metadata 往返失败: %+v", c1.Metadata)
	}

	// 同 repo+branch → 冲突
	_, err = s.CreateConversation("", "c2", "", 20, "", meta(repo, "main"))
	var conflict *LeaseConflict
	if !errors.As(err, &conflict) {
		t.Fatalf("期望 LeaseConflict，实际: %v", err)
	}
	if conflict.ConvID != c1.ID || conflict.ConvTitle != "c1" {
		t.Fatalf("冲突信息错误: %+v", conflict)
	}

	// 同 repo 不同分支 → 合法
	if _, err = s.CreateConversation("", "c3", "", 20, "", meta(repo, "dev")); err != nil {
		t.Fatalf("不同分支应合法: %v", err)
	}
	// 不同 repo 同分支 → 合法
	if _, err = s.CreateConversation("", "c4", "", 20, "", meta("github.com/o/other", "main")); err != nil {
		t.Fatalf("不同仓库应合法: %v", err)
	}

	// 未声明分支 + 同仓库已被占用 → 通配冲突
	_, err = s.CreateConversation("", "c5", "", 20, "", meta(repo, ""))
	if !errors.As(err, &conflict) {
		t.Fatalf("未声明分支应与同仓库冲突，实际: %v", err)
	}
	// 反向：仓库已被「未声明分支」会话通配占用 → 显式分支也冲突
	if _, err = s.CreateConversation("", "c6", "", 20, "", meta("github.com/o/other2", "")); err != nil {
		t.Fatalf("不同仓库未声明分支应合法: %v", err)
	}
	_, err = s.CreateConversation("", "c7", "", 20, "", meta("github.com/o/other2", "main"))
	if !errors.As(err, &conflict) {
		t.Fatalf("通配占用的仓库显式分支应冲突，实际: %v", err)
	}
}

// TestWorkspaceLeaseUpdateAndRelease：更新 metadata 的租约检查与释放——
// 冲突拒改且原值保留；关闭会话释放租约；清空 metadata 释放租约。
func TestWorkspaceLeaseUpdateAndRelease(t *testing.T) {
	s := newTestStore(t)
	repo := "github.com/o/r"

	c1, err := s.CreateConversation("", "c1", "", 20, "", meta(repo, "main"))
	if err != nil {
		t.Fatal(err)
	}
	c2, err := s.CreateConversation("", "c2", "", 20, "", nil)
	if err != nil {
		t.Fatal(err)
	}

	// c2 抢 c1 的租约 → 冲突，且 c2 metadata 不变
	conflict, err := s.UpdateConversationMetadata(c2.ID, meta(repo, "main"))
	if err != nil {
		t.Fatal(err)
	}
	if conflict == nil || conflict.ConvID != c1.ID {
		t.Fatalf("期望与 c1 冲突: %+v", conflict)
	}
	got, _ := s.GetConversation(c2.ID)
	if got.Metadata.GetWorkspace() != nil {
		t.Fatalf("冲突后 metadata 不应被写入: %+v", got.Metadata)
	}

	// 自身更新同值（excludeID 生效）→ 合法
	if conflict, err = s.UpdateConversationMetadata(c1.ID, meta(repo, "main")); err != nil || conflict != nil {
		t.Fatalf("自身更新应合法: %+v %v", conflict, err)
	}

	// 关闭 c1 → 释放租约，c2 可占用
	if _, err = s.CloseConversation(c1.ID); err != nil {
		t.Fatal(err)
	}
	if conflict, err = s.UpdateConversationMetadata(c2.ID, meta(repo, "main")); err != nil || conflict != nil {
		t.Fatalf("关闭后应可占用: %+v %v", conflict, err)
	}

	// 清空 metadata → 释放租约
	if conflict, err = s.UpdateConversationMetadata(c2.ID, nil); err != nil || conflict != nil {
		t.Fatalf("清空应成功: %+v %v", conflict, err)
	}
	got, _ = s.GetConversation(c2.ID)
	if got.Metadata.GetWorkspace() != nil {
		t.Fatalf("清空后 metadata 应为空: %+v", got.Metadata)
	}

	// 不存在的会话 → ErrNoRows 透传
	if _, err = s.UpdateConversationMetadata("nope", meta(repo, "x")); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("期望 ErrNoRows，实际: %v", err)
	}
}

// TestWorkspaceLeaseClosedIgnored：租约只统计 open 会话——closed 会话的
// metadata 不占用工作区资源。
func TestWorkspaceLeaseClosedIgnored(t *testing.T) {
	s := newTestStore(t)
	repo := "github.com/o/r"

	c1, err := s.CreateConversation("", "c1", "", 20, "", meta(repo, "main"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.CloseConversation(c1.ID); err != nil {
		t.Fatal(err)
	}
	// c1 已 closed：同租约新建应成功
	if _, err = s.CreateConversation("", "c2", "", 20, "", meta(repo, "main")); err != nil {
		t.Fatalf("closed 会话不应占租约: %v", err)
	}
}

// TestValidateConversationMetadata：metadata 校验/归一化（provider 注册表 +
// git 适配器）：repo 归一化必填、branch 可选、未知 config 键/未知 provider 拒绝、
// 空声明 = 清除。
func TestValidateConversationMetadata(t *testing.T) {
	gitMeta := func(cfg map[string]string) *protocol.ConversationMetadata {
		return &protocol.ConversationMetadata{Workspace: &protocol.Workspace{Provider: protocol.WorkspaceGitProvider, Config: cfg}}
	}

	// repo 归一化（ssh 地址 → github.com/owner/repo），branch 原样
	out, err := ValidateConversationMetadata(gitMeta(map[string]string{
		protocol.GitConfigRepo: "git@github.com:o/R.git", protocol.GitConfigBranch: "dev",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if got := out.GetWorkspace().Get(protocol.GitConfigRepo); got != "github.com/o/R" {
		t.Fatalf("repo 归一化错误: %q", got)
	}
	if got := out.GetWorkspace().Get(protocol.GitConfigBranch); got != "dev" {
		t.Fatalf("branch 应保留: %q", got)
	}

	// repo 必填（空 / 本地路径都拒绝）
	if _, err = ValidateConversationMetadata(gitMeta(nil)); err == nil {
		t.Fatal("空 config 应拒绝")
	}
	if _, err = ValidateConversationMetadata(gitMeta(map[string]string{protocol.GitConfigRepo: "/home/x/repo"})); err == nil {
		t.Fatal("本地路径应拒绝")
	}
	// branch 非法（.. 非法引用字符）拒绝
	if _, err = ValidateConversationMetadata(gitMeta(map[string]string{
		protocol.GitConfigRepo: "github.com/o/r", protocol.GitConfigBranch: "bad..branch",
	})); err == nil {
		t.Fatal("非法分支应拒绝")
	}
	// 未知 config 键拒绝（config 白名单）
	if _, err = ValidateConversationMetadata(gitMeta(map[string]string{
		protocol.GitConfigRepo: "github.com/o/r", "force": "yes",
	})); err == nil {
		t.Fatal("未知 config 键应拒绝")
	}
	// 未知 provider 拒绝
	if _, err = ValidateConversationMetadata(&protocol.ConversationMetadata{
		Workspace: &protocol.Workspace{Provider: "svn", Config: map[string]string{}},
	}); err == nil {
		t.Fatal("未知 provider 应拒绝")
	}
	// 空声明 / nil → 清除（返回 nil，无租约）
	if got, err := ValidateConversationMetadata(nil); got != nil || err != nil {
		t.Fatalf("nil 应返回 nil: %+v %v", got, err)
	}
	if got, err := ValidateConversationMetadata(&protocol.ConversationMetadata{Workspace: &protocol.Workspace{}}); got != nil || err != nil {
		t.Fatalf("空 provider 应视为清除: %+v %v", got, err)
	}
}

// TestParseMetadataLegacyFlat：存量扁平格式（git_repo/git_branch）读取时
// 自动迁移为 workspace 声明。
func TestParseMetadataLegacyFlat(t *testing.T) {
	m := parseMetadata(`{"git_repo":"github.com/o/r","git_branch":"dev"}`)
	ws := m.GetWorkspace()
	if ws == nil || ws.Provider != protocol.WorkspaceGitProvider ||
		ws.Get(protocol.GitConfigRepo) != "github.com/o/r" || ws.Get(protocol.GitConfigBranch) != "dev" {
		t.Fatalf("旧格式迁移失败: %+v", m)
	}
	// 旧格式无 repo → 视为空
	if m = parseMetadata(`{"git_branch":"dev"}`); m.GetWorkspace() != nil {
		t.Fatalf("无 repo 旧格式应为空: %+v", m)
	}
	// 新格式原样解析
	m = parseMetadata(`{"workspace":{"provider":"git","config":{"repo":"github.com/o/r"}}}`)
	if m.GetWorkspace() == nil || m.GetWorkspace().Get(protocol.GitConfigRepo) != "github.com/o/r" {
		t.Fatalf("新格式解析失败: %+v", m)
	}
	// 空 / 坏 JSON → nil
	if parseMetadata("").GetWorkspace() != nil || parseMetadata("{").GetWorkspace() != nil {
		t.Fatal("空/坏 JSON 应为 nil")
	}
}
