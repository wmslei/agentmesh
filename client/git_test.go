package client

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"agentmesh/protocol"
)

// 测试用假仓库地址：origin 设为 scp 风格假 URL（归一化后 = fakeRepo，
// 与 server 下发的归一化形式一致），再用 url.insteadOf 把实际 fetch/push
// 重写到本地 bare 仓库——无需网络即可跑完整 git 生命周期。
const (
	fakeRepo = "github.com/o/r"         // 归一化形式（GitSync.Repo 用）
	fakeURL  = "git@github.com:o/r.git" // NormalizeGitRepo → github.com/o/r
)

func gitAt(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v (dir=%s): %v\n%s", args, dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

func writeFileAt(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// gitTestEnv 搭一个本地 bare 远端 + work 克隆：
// work.origin = 假 URL，insteadOf 重写到 bare 远端；已配置提交身份。
func gitTestEnv(t *testing.T) (work, remote string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git 不可用，跳过")
	}
	base := t.TempDir()
	remote = filepath.Join(base, "remote.git")
	gitAt(t, base, "init", "--bare", remote)
	gitAt(t, remote, "symbolic-ref", "HEAD", "refs/heads/main")

	// 播种提交（直接 init，避免空克隆的分支歧义）
	seed := filepath.Join(base, "seed")
	gitAt(t, base, "init", seed)
	gitAt(t, seed, "symbolic-ref", "HEAD", "refs/heads/main")
	gitAt(t, seed, "config", "user.name", "tester")
	gitAt(t, seed, "config", "user.email", "tester@example.com")
	gitAt(t, seed, "remote", "add", "origin", remote)
	writeFileAt(t, filepath.Join(seed, "a.txt"), "v1\n")
	gitAt(t, seed, "add", "-A")
	gitAt(t, seed, "commit", "-m", "init")
	gitAt(t, seed, "push", "-u", "origin", "main")

	work = filepath.Join(base, "work")
	gitAt(t, base, "clone", remote, work)
	gitAt(t, work, "config", "user.name", "tester")
	gitAt(t, work, "config", "user.email", "tester@example.com")
	gitAt(t, work, "remote", "set-url", "origin", fakeURL)
	// 注意：git CLI 参数里的引号不会被去掉（文档示例的引号是 shell 去引），
	// 小节名必须不带引号传递。
	gitAt(t, work, "config", "url.file://"+remote+".insteadOf", fakeURL)
	return work, remote
}

func blockReason(t *testing.T, err error) string {
	t.Helper()
	var gb *GitBlockError
	if !errors.As(err, &gb) {
		t.Fatalf("期望 *GitBlockError，实际: %v (%T)", err, err)
	}
	return gb.Reason
}

func TestPreRunBasicChecks(t *testing.T) {
	ctx := context.Background()
	work, _ := gitTestEnv(t)
	gs := &GitSync{Repo: fakeRepo, Branch: "main"}

	if err := gs.PreRun(ctx, work); err != nil {
		t.Fatalf("对齐状态正常时应通过: %v", err)
	}

	// 非 git 仓库且非空 → 拒绝（不覆盖用户数据；空目录走自动 clone，另测）
	plain := t.TempDir()
	writeFileAt(t, filepath.Join(plain, "keep.txt"), "x\n")
	reason := blockReason(t, gs.PreRun(ctx, plain))
	if !strings.Contains(reason, "不是 git 仓库") || !strings.Contains(reason, "非空") {
		t.Fatalf("非仓库非空提示错误: %s", reason)
	}

	// 无 origin
	noOrigin := filepath.Join(t.TempDir(), "repo")
	gitAt(t, t.TempDir(), "init", noOrigin)
	gitAt(t, noOrigin, "symbolic-ref", "HEAD", "refs/heads/main")
	reason = blockReason(t, gs.PreRun(ctx, noOrigin))
	if !strings.Contains(reason, "origin") {
		t.Fatalf("无 origin 提示错误: %s", reason)
	}

	// origin 不匹配
	wrong := filepath.Join(t.TempDir(), "repo2")
	gitAt(t, t.TempDir(), "init", wrong)
	gitAt(t, wrong, "remote", "add", "origin", "git@github.com:other/x.git")
	reason = blockReason(t, gs.PreRun(ctx, wrong))
	if !strings.Contains(reason, "不一致") {
		t.Fatalf("origin 不匹配提示错误: %s", reason)
	}

	// 本地路径 origin（归一化为空）也必须拒绝
	localOrigin := filepath.Join(t.TempDir(), "repo3")
	gitAt(t, t.TempDir(), "init", localOrigin)
	gitAt(t, localOrigin, "remote", "add", "origin", filepath.Join(t.TempDir(), "x.git"))
	reason = blockReason(t, gs.PreRun(ctx, localOrigin))
	if !strings.Contains(reason, "不一致") {
		t.Fatalf("本地路径 origin 应拒绝: %s", reason)
	}

	// 未声明分支 → 动态解析远端默认分支并回填，正常路径通过
	repoOnly := &GitSync{Repo: fakeRepo}
	if err := repoOnly.PreRun(ctx, work); err != nil {
		t.Fatalf("未声明分支应通过（缺省远端默认分支）: %v", err)
	}
	if repoOnly.Branch != "main" {
		t.Fatalf("Branch 应回填为 main，实际: %q", repoOnly.Branch)
	}

	// 非法分支名
	bad := &GitSync{Repo: fakeRepo, Branch: "bad..name"}
	reason = blockReason(t, bad.PreRun(ctx, work))
	if !strings.Contains(reason, "非法") {
		t.Fatalf("非法分支名提示错误: %s", reason)
	}
}

// autoClone 测试：把声明仓库重建出的两个候选地址（scp 风格与 https）都经
// GIT_CONFIG_* 环境注入的 insteadOf 重写到本地 bare 远端，离线验证
// 「空目录/不存在 → 自动 clone」。
func autoCloneEnv(t *testing.T, remote string) {
	t.Helper()
	t.Setenv("GIT_CONFIG_COUNT", "2")
	t.Setenv("GIT_CONFIG_KEY_0", "url.file://"+remote+".insteadOf")
	t.Setenv("GIT_CONFIG_VALUE_0", "git@"+strings.Replace(fakeRepo, "/", ":", 1))
	t.Setenv("GIT_CONFIG_KEY_1", "url.file://"+remote+".insteadOf")
	t.Setenv("GIT_CONFIG_VALUE_1", "https://"+fakeRepo)
}

func TestPreRunAutoClone(t *testing.T) {
	ctx := context.Background()
	_, remote := gitTestEnv(t)
	autoCloneEnv(t, remote)

	// 空目录 → clone 成功，origin 为重建的候选地址（归一化后 = 声明仓库；
	// ssh 候选优先，实际生效的是哪个取决于凭据，测试里两者都重写到本地）
	empty := filepath.Join(t.TempDir(), "clone")
	if err := os.MkdirAll(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	gs := &GitSync{Repo: fakeRepo}
	if err := gs.PreRun(ctx, empty); err != nil {
		t.Fatalf("空目录应自动 clone: %v", err)
	}
	origin := gitAt(t, empty, "config", "--get", "remote.origin.url")
	if protocol.NormalizeGitRepo(origin) != fakeRepo {
		t.Fatalf("origin 归一化后应为 %s，实际: %s", fakeRepo, origin)
	}
	if _, err := os.Stat(filepath.Join(empty, "a.txt")); err != nil {
		t.Fatalf("clone 后应有仓库文件: %v", err)
	}

	// 目录不存在 → 创建并 clone
	missing := filepath.Join(t.TempDir(), "deep", "clone")
	if err := (&GitSync{Repo: fakeRepo}).PreRun(ctx, missing); err != nil {
		t.Fatalf("不存在的目录应创建并 clone: %v", err)
	}
	if _, err := os.Stat(filepath.Join(missing, "a.txt")); err != nil {
		t.Fatalf("clone 后应有仓库文件: %v", err)
	}

	// 声明分支 = 默认分支（bare HEAD → main）：clone 后对齐校验通过
	branchy := filepath.Join(t.TempDir(), "clone2")
	if err := (&GitSync{Repo: fakeRepo, Branch: "main"}).PreRun(ctx, branchy); err != nil {
		t.Fatalf("clone 后分支对齐应通过: %v", err)
	}
	if b := gitAt(t, branchy, "rev-parse", "--abbrev-ref", "HEAD"); b != "main" {
		t.Fatalf("应在 main 分支，实际: %s", b)
	}
}

// 空仓库（远端无任何提交）：clone 后无默认分支可基于，preRun 直接建
// unborn 分支；无提交时 postRun 静默，有提交后 push -u 创建远端分支。
func TestPreRunEmptyRepoAutoCreate(t *testing.T) {
	ctx := context.Background()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git 不可用，跳过")
	}
	base := t.TempDir()
	remote := filepath.Join(base, "empty.git")
	gitAt(t, base, "init", "--bare", remote)
	gitAt(t, remote, "symbolic-ref", "HEAD", "refs/heads/main")
	autoCloneEnv(t, remote)

	cwd := filepath.Join(base, "clone")
	gs := &GitSync{Repo: fakeRepo, Branch: "feature"}
	if err := gs.PreRun(ctx, cwd); err != nil {
		t.Fatalf("空仓库应自动 clone 并创建分支: %v", err)
	}
	if b := gitAt(t, cwd, "symbolic-ref", "--short", "HEAD"); b != "feature" {
		t.Fatalf("应在 unborn 的 feature 分支，实际: %s", b)
	}

	// 无任何提交 → postRun 静默（不推送、无提醒）
	notices, err := gs.PostRun(ctx, cwd, true, "agent", "msg00000001", nil)
	if err != nil || len(notices) != 0 {
		t.Fatalf("空仓库无提交应静默: notices=%v err=%v", notices, err)
	}

	// 有提交 → 自动提交 + push -u 创建远端分支
	gitAt(t, cwd, "config", "user.name", "tester")
	gitAt(t, cwd, "config", "user.email", "tester@example.com")
	writeFileAt(t, filepath.Join(cwd, "a.txt"), "v1\n")
	notices, err = gs.PostRun(ctx, cwd, true, "agent", "msg00000002", nil)
	if err != nil {
		t.Fatalf("postRun 出错: %v", err)
	}
	joined := strings.Join(notices, "\n")
	if !strings.Contains(joined, "已创建并推送") {
		t.Fatalf("应创建远端分支，notices=%v", notices)
	}
	refs := gitAt(t, remote, "show-ref")
	if !strings.Contains(refs, "refs/heads/feature") {
		t.Fatalf("远端应有 feature 分支:\n%s", refs)
	}

	// 再次 preRun：远端已有分支，走正常路径
	if err := gs.PreRun(ctx, cwd); err != nil {
		t.Fatalf("远端分支就绪后 preRun 应通过: %v", err)
	}
}

func TestPreRunAutoCreateRemoteBranch(t *testing.T) {
	ctx := context.Background()
	work, remote := gitTestEnv(t)

	// 声明一个远端不存在的分支：preRun 应从默认分支（main）自动创建
	gs := &GitSync{Repo: fakeRepo, Branch: "feature-new"}
	if err := gs.PreRun(ctx, work); err != nil {
		t.Fatalf("远端无分支时应自动创建: %v", err)
	}
	if b := gitAt(t, work, "rev-parse", "--abbrev-ref", "HEAD"); b != "feature-new" {
		t.Fatalf("应在新建分支上，实际: %s", b)
	}
	if _, err := os.Stat(filepath.Join(work, "a.txt")); err != nil {
		t.Fatalf("应基于默认分支创建（含 a.txt）: %v", err)
	}

	// postRun：提交并推送创建远端分支
	writeFileAt(t, filepath.Join(work, "b.txt"), "b\n")
	notices, err := gs.PostRun(ctx, work, true, "agent1", "m_autocreate12345678", nil)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(notices, "\n")
	if !strings.Contains(joined, "远端原无分支 feature-new，已创建并推送") {
		t.Fatalf("应提示创建并推送远端分支: %s", joined)
	}
	gitAt(t, remote, "rev-parse", "refs/heads/feature-new") // 远端分支已存在

	// 再次 preRun：远端分支已存在，走常规对齐路径
	if err := gs.PreRun(ctx, work); err != nil {
		t.Fatalf("远端分支存在后应走常规路径: %v", err)
	}

	// 本地已有同名分支但远端没有：保留本地提交，postRun 推送创建
	gitAt(t, work, "checkout", "-b", "solo")
	solo := &GitSync{Repo: fakeRepo, Branch: "solo"}
	if err := solo.PreRun(ctx, work); err != nil {
		t.Fatalf("本地分支+远端无分支应放行: %v", err)
	}
	writeFileAt(t, filepath.Join(work, "c.txt"), "c\n")
	notices, err = solo.PostRun(ctx, work, true, "agent1", "m_solo1234567890ab", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(notices, "\n"), "已创建并推送") {
		t.Fatalf("本地分支应推送创建远端: %v", notices)
	}
	gitAt(t, remote, "rev-parse", "refs/heads/solo")
}

func TestPreRunCheckoutRemoteBranch(t *testing.T) {
	ctx := context.Background()
	work, _ := gitTestEnv(t)

	// 远端新建 feature 分支（work 克隆时还不存在）
	seedDir := filepath.Join(filepath.Dir(work), "seed")
	gitAt(t, seedDir, "checkout", "-b", "feature")
	writeFileAt(t, filepath.Join(seedDir, "f.txt"), "feature\n")
	gitAt(t, seedDir, "add", "-A")
	gitAt(t, seedDir, "commit", "-m", "feature")
	gitAt(t, seedDir, "push", "origin", "feature")

	gs := &GitSync{Repo: fakeRepo, Branch: "feature"}
	if err := gs.PreRun(ctx, work); err != nil {
		t.Fatalf("应能从 origin 建立跟踪分支: %v", err)
	}
	if cur := gitAt(t, work, "rev-parse", "--abbrev-ref", "HEAD"); cur != "feature" {
		t.Fatalf("应在 feature 分支，实际 %s", cur)
	}
}

func TestPreRunDirtySwitchBlocked(t *testing.T) {
	ctx := context.Background()
	work, _ := gitTestEnv(t)
	seed := filepath.Join(filepath.Dir(work), "seed")
	gitAt(t, seed, "checkout", "-b", "feature")
	writeFileAt(t, filepath.Join(seed, "f.txt"), "f\n")
	gitAt(t, seed, "add", "-A")
	gitAt(t, seed, "commit", "-m", "feature")
	gitAt(t, seed, "push", "origin", "feature")

	writeFileAt(t, filepath.Join(work, "a.txt"), "dirty\n")
	gs := &GitSync{Repo: fakeRepo, Branch: "feature"}
	reason := blockReason(t, gs.PreRun(ctx, work))
	if !strings.Contains(reason, "未提交改动") {
		t.Fatalf("脏目录切分支应拒绝: %s", reason)
	}
}

func TestPreRunBehindFastForward(t *testing.T) {
	ctx := context.Background()
	work, _ := gitTestEnv(t)
	seed := filepath.Join(filepath.Dir(work), "seed")
	writeFileAt(t, filepath.Join(seed, "a.txt"), "v2\n")
	gitAt(t, seed, "commit", "-am", "v2")
	gitAt(t, seed, "push", "origin", "main")

	gs := &GitSync{Repo: fakeRepo, Branch: "main"}
	if err := gs.PreRun(ctx, work); err != nil {
		t.Fatalf("落后应能快进: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(work, "a.txt"))
	if err != nil || strings.TrimSpace(string(data)) != "v2" {
		t.Fatalf("快进后内容应为 v2: %q err=%v", data, err)
	}
}

func TestPreRunDivergedBlocked(t *testing.T) {
	ctx := context.Background()
	work, _ := gitTestEnv(t)
	// 本地领先一个提交
	writeFileAt(t, filepath.Join(work, "local.txt"), "local\n")
	gitAt(t, work, "add", "-A")
	gitAt(t, work, "commit", "-m", "local")
	// 远端也前进一个提交
	seed := filepath.Join(filepath.Dir(work), "seed")
	writeFileAt(t, filepath.Join(seed, "a.txt"), "v2\n")
	gitAt(t, seed, "commit", "-am", "v2")
	gitAt(t, seed, "push", "origin", "main")

	gs := &GitSync{Repo: fakeRepo, Branch: "main"}
	reason := blockReason(t, gs.PreRun(ctx, work))
	if !strings.Contains(reason, "分叉") {
		t.Fatalf("分叉应拒绝: %s", reason)
	}
}

func TestPreRunLocalAheadAllowed(t *testing.T) {
	ctx := context.Background()
	work, _ := gitTestEnv(t)
	writeFileAt(t, filepath.Join(work, "local.txt"), "local\n")
	gitAt(t, work, "add", "-A")
	gitAt(t, work, "commit", "-m", "local")

	gs := &GitSync{Repo: fakeRepo, Branch: "main"}
	if err := gs.PreRun(ctx, work); err != nil {
		t.Fatalf("仅本地领先应允许（postRun 负责推送）: %v", err)
	}
}

func TestPostRunAutoCommitPush(t *testing.T) {
	ctx := context.Background()
	work, remote := gitTestEnv(t)
	writeFileAt(t, filepath.Join(work, "b.txt"), "agent change\n")

	gs := &GitSync{Repo: fakeRepo, Branch: "main"}
	notices, err := gs.PostRun(ctx, work, true, "agent1", "m_1234567890abcdef", nil)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(notices, "\n")
	if !strings.Contains(joined, "自动提交") || !strings.Contains(joined, "[90abcdef]") {
		t.Fatalf("应提示自动提交并带消息尾段: %s", joined)
	}
	if !strings.Contains(joined, "已推送") {
		t.Fatalf("应提示已推送: %s", joined)
	}

	// 验证远端确实收到提交与文件
	check := filepath.Join(t.TempDir(), "check")
	gitAt(t, t.TempDir(), "clone", remote, check)
	if _, err := os.Stat(filepath.Join(check, "b.txt")); err != nil {
		t.Fatalf("远端应包含 b.txt: %v", err)
	}
	log := gitAt(t, check, "log", "-1", "--format=%s")
	if !strings.Contains(log, "agentmesh(agent1)") {
		t.Fatalf("提交信息错误: %s", log)
	}
}

// 未声明分支：preRun 解析远端默认分支回填；postRun 在该分支上自动提交推送。
// 未走 preRun（Branch 仍为空）时 postRun 不做任何写操作。
func TestPostRunDefaultBranch(t *testing.T) {
	ctx := context.Background()
	work, remote := gitTestEnv(t)
	writeFileAt(t, filepath.Join(work, "b.txt"), "agent change\n")

	gs := &GitSync{Repo: fakeRepo} // 未声明分支
	if err := gs.PreRun(ctx, work); err != nil {
		t.Fatalf("preRun 应解析默认分支: %v", err)
	}
	if gs.Branch != "main" {
		t.Fatalf("Branch 应回填为 main，实际: %q", gs.Branch)
	}
	notices, err := gs.PostRun(ctx, work, true, "agent1", "m_abcdef0123456789", nil)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(notices, "\n")
	if !strings.Contains(joined, "已推送") {
		t.Fatalf("应自动提交并推送到默认分支，notices=%v", notices)
	}
	refs := gitAt(t, remote, "show-ref", "refs/heads/main")
	if refs == "" {
		t.Fatal("远端 main 应已更新")
	}

	// 未走 preRun → postRun 拒绝写操作，只发提醒
	fresh, _ := gitTestEnv(t)
	writeFileAt(t, filepath.Join(fresh, "c.txt"), "x\n")
	gs2 := &GitSync{Repo: fakeRepo}
	notices, err = gs2.PostRun(ctx, fresh, true, "agent1", "m_abcdef0123456789", nil)
	if err != nil {
		t.Fatal(err)
	}
	joined = strings.Join(notices, "\n")
	if !strings.Contains(joined, "未解析出协作分支") {
		t.Fatalf("未解析分支应提醒人工处理: %v", notices)
	}
	if n := gitAt(t, fresh, "rev-list", "--count", "HEAD"); n != "1" {
		t.Fatalf("不应产生新提交: %s", n)
	}
}

func TestPostRunRunFailKeepsDirty(t *testing.T) {
	ctx := context.Background()
	work, _ := gitTestEnv(t)
	writeFileAt(t, filepath.Join(work, "b.txt"), "half done\n")

	gs := &GitSync{Repo: fakeRepo, Branch: "main"}
	notices, err := gs.PostRun(ctx, work, false, "agent1", "m_1234567890abcdef", nil)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(notices, "\n")
	if !strings.Contains(joined, "未自动提交") {
		t.Fatalf("执行失败应保留改动并提醒: %s", joined)
	}
	if n := gitAt(t, work, "rev-list", "--count", "HEAD"); n != "1" {
		t.Fatalf("执行失败不应产生提交: %s", n)
	}
}

func TestPostRunCleanNoNotices(t *testing.T) {
	ctx := context.Background()
	work, _ := gitTestEnv(t)

	gs := &GitSync{Repo: fakeRepo, Branch: "main"}
	notices, err := gs.PostRun(ctx, work, true, "agent1", "m_1234567890abcdef", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(notices) != 0 {
		t.Fatalf("无改动不应有提醒: %v", notices)
	}
}

func TestPostRunBranchChangedSkip(t *testing.T) {
	ctx := context.Background()
	work, _ := gitTestEnv(t)
	writeFileAt(t, filepath.Join(work, "b.txt"), "agent change\n")
	gitAt(t, work, "checkout", "-b", "hijacked")

	gs := &GitSync{Repo: fakeRepo, Branch: "main"}
	notices, err := gs.PostRun(ctx, work, true, "agent1", "m_1234567890abcdef", nil)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(notices, "\n")
	if !strings.Contains(joined, "分支被改为") {
		t.Fatalf("分支被改应提醒且不提交: %s", joined)
	}
	if n := gitAt(t, work, "rev-list", "--count", "HEAD"); n != "1" {
		t.Fatalf("分支被改不应产生提交: %s", n)
	}
}

func TestShortMsgID(t *testing.T) {
	if got := shortMsgID("m_1234567890abcdef"); got != "90abcdef" {
		t.Fatalf("shortMsgID = %q", got)
	}
	if got := shortMsgID("abc"); got != "abc" {
		t.Fatalf("shortMsgID 短 id 原样返回 = %q", got)
	}
}

// 冲突收尾测试环境：work（agentmesh 管理的工作区）+ other（模拟另一
// client/会话的另一克隆）。两者共享同一 bare 远端与 main 分支。
func conflictTestEnv(t *testing.T) (work, remote, other string) {
	t.Helper()
	work, remote = gitTestEnv(t)
	base := filepath.Dir(work)
	other = filepath.Join(base, "other")
	gitAt(t, base, "clone", remote, other)
	gitAt(t, other, "config", "user.name", "other")
	gitAt(t, other, "config", "user.email", "other@example.com")
	return work, remote, other
}

func pushFrom(t *testing.T, dir, file, content, msg string) {
	t.Helper()
	writeFileAt(t, filepath.Join(dir, file), content)
	gitAt(t, dir, "add", "-A")
	gitAt(t, dir, "commit", "-m", msg)
	gitAt(t, dir, "push", "origin", "main")
}

// 执行期间远端被其他 client 推进（不同文件）→ PostRun 应 fetch+rebase 后推送成功。
func TestPostRunRebasePushesOverRemote(t *testing.T) {
	ctx := context.Background()
	work, _, other := conflictTestEnv(t)
	gs := &GitSync{Repo: fakeRepo, Branch: "main"}
	if err := gs.PreRun(ctx, work); err != nil {
		t.Fatalf("PreRun: %v", err)
	}

	// agent 在 work 留下半成品（未提交），另一 client 同时推送了新文件
	writeFileAt(t, filepath.Join(work, "a.txt"), "v2\n")
	pushFrom(t, other, "b.txt", "other\n", "other change")

	// 未配置 resolver 也不应触发：无冲突，rebase 自动完成
	notices, err := gs.PostRun(ctx, work, true, "agent1", "m_1234567890abcdef", nil)
	if err != nil {
		t.Fatalf("PostRun: %v", err)
	}
	all := strings.Join(notices, "\n")
	if !strings.Contains(all, "rebase") || !strings.Contains(all, "已推送") {
		t.Fatalf("期望 rebase+推送提醒，实际: %v", notices)
	}
	// 远端同时包含双方提交内容
	gitAt(t, other, "fetch", "origin")
	gitAt(t, other, "checkout", "-B", "main", "origin/main")
	if got, _ := os.ReadFile(filepath.Join(other, "a.txt")); string(got) != "v2\n" {
		t.Fatalf("远端缺少 work 的改动: %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(other, "b.txt")); string(got) != "other\n" {
		t.Fatalf("远端缺少 other 的改动: %q", got)
	}
}

// rebase 冲突 + resolver 成功解决 → 推送成功，提醒包含 agent 说明。
func TestPostRunRebaseConflictResolvedByAgent(t *testing.T) {
	ctx := context.Background()
	work, _, other := conflictTestEnv(t)
	gs := &GitSync{Repo: fakeRepo, Branch: "main"}
	if err := gs.PreRun(ctx, work); err != nil {
		t.Fatalf("PreRun: %v", err)
	}

	// 双方改同一文件同一区域 → rebase 必冲突
	writeFileAt(t, filepath.Join(work, "conflict.txt"), "work version\n")
	pushFrom(t, other, "conflict.txt", "other version\n", "other change")

	called := false
	resolve := func(_ context.Context, detail string) (string, error) {
		called = true
		if !strings.Contains(detail, "conflict.txt") {
			t.Errorf("冲突说明未包含冲突文件: %s", detail)
		}
		writeFileAt(t, filepath.Join(work, "conflict.txt"), "merged version\n")
		return "已合并双方改动", nil
	}
	notices, err := gs.PostRun(ctx, work, true, "agent1", "m_1234567890abcdef", resolve)
	if err != nil {
		t.Fatalf("PostRun: %v", err)
	}
	if !called {
		t.Fatal("resolver 未被调用")
	}
	all := strings.Join(notices, "\n")
	if !strings.Contains(all, "冲突解决说明") || !strings.Contains(all, "已推送") {
		t.Fatalf("期望冲突说明+推送提醒，实际: %v", notices)
	}
	gitAt(t, other, "fetch", "origin")
	gitAt(t, other, "checkout", "-B", "main", "origin/main")
	if got, _ := os.ReadFile(filepath.Join(other, "conflict.txt")); string(got) != "merged version\n" {
		t.Fatalf("远端内容应为合并结果，实际: %q", got)
	}
}

// rebase 冲突 + 无 resolver → abort 回滚，工作区干净，提醒人工处理。
func TestPostRunRebaseConflictNoResolver(t *testing.T) {
	ctx := context.Background()
	work, _, other := conflictTestEnv(t)
	gs := &GitSync{Repo: fakeRepo, Branch: "main"}
	if err := gs.PreRun(ctx, work); err != nil {
		t.Fatalf("PreRun: %v", err)
	}

	writeFileAt(t, filepath.Join(work, "conflict.txt"), "work version\n")
	pushFrom(t, other, "conflict.txt", "other version\n", "other change")

	notices, err := gs.PostRun(ctx, work, true, "agent1", "m_1234567890abcdef", nil)
	if err != nil {
		t.Fatalf("PostRun: %v", err)
	}
	all := strings.Join(notices, "\n")
	if !strings.Contains(all, "人工处理") || !strings.Contains(all, "conflict.txt") {
		t.Fatalf("期望人工处理提醒（含冲突文件），实际: %v", notices)
	}
	if inRebase(ctx, work) {
		t.Error("abort 后不应仍处于 rebase 状态")
	}
	if dirty, _ := gs.isDirty(ctx, work); dirty {
		t.Error("abort 后工作区应干净")
	}
	// 远端未被改动（不包含本地未推送的自动提交）
	out := gitAt(t, other, "log", "--format=%s", "origin/main")
	if strings.Contains(out, "agentmesh") {
		t.Errorf("远端不应包含本地未推送提交: %s", out)
	}
}
