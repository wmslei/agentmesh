package server

import (
	"database/sql"
	"errors"
	"testing"

	"agentmesh/protocol"
)

func meta(repo, branch string) map[string]string {
	m := map[string]string{}
	if repo != "" {
		m[protocol.MetaGitRepo] = repo
	}
	if branch != "" {
		m[protocol.MetaGitBranch] = branch
	}
	return m
}

// TestGitLeaseCreateConflict：(repo, branch) 在 open 会话间唯一——
// 同组合冲突；换分支/换仓库/repo-only 均不冲突。
func TestGitLeaseCreateConflict(t *testing.T) {
	s := newTestStore(t)
	repo := "github.com/o/r"

	c1, err := s.CreateConversation("", "c1", "", 20, "", meta(repo, "main"))
	if err != nil {
		t.Fatal(err)
	}
	if c1.Metadata[protocol.MetaGitRepo] != repo || c1.Metadata[protocol.MetaGitBranch] != "main" {
		t.Fatalf("metadata 往返失败: %+v", c1.Metadata)
	}

	// 同 repo+branch → 冲突
	_, err = s.CreateConversation("", "c2", "", 20, "", meta(repo, "main"))
	var conflict *GitLeaseConflict
	if !errors.As(err, &conflict) {
		t.Fatalf("期望 GitLeaseConflict，实际: %v", err)
	}
	if conflict.ConvID != c1.ID || conflict.Repo != repo || conflict.Branch != "main" {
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
	// repo-only（无 branch）→ 不占租约，可多个
	for i := 0; i < 2; i++ {
		if _, err = s.CreateConversation("", "repo-only", "", 20, "", meta(repo, "")); err != nil {
			t.Fatalf("repo-only 应合法: %v", err)
		}
	}
}

// TestGitLeaseUpdateAndRelease：更新 metadata 的租约检查与释放——
// 冲突拒改且原值保留；关闭会话释放租约；清空 metadata 释放租约。
func TestGitLeaseUpdateAndRelease(t *testing.T) {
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
	if len(got.Metadata) != 0 {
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
	if len(got.Metadata) != 0 {
		t.Fatalf("清空后 metadata 应为空: %+v", got.Metadata)
	}

	// 不存在的会话 → ErrNoRows 透传
	if _, err = s.UpdateConversationMetadata("nope", meta(repo, "x")); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("期望 ErrNoRows，实际: %v", err)
	}
}

// TestGitLeaseClosedIgnored：租约只统计 open 会话——closed 会话的
// metadata 不占用 (repo, branch)。
func TestGitLeaseClosedIgnored(t *testing.T) {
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
