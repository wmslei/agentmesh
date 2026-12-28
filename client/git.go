package client

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"strings"
	"time"

	"agentmesh/protocol"
)

// GitSync 是 client 托管的 git 同步（设计文档 §7.6）：声明了 git_repo 的会话，
// client 是唯一 git 写作者——执行前把工作目录对齐到声明的仓库/分支，执行后
// 自动提交并推送 agent 的改动。agent 进程对此无感知，只负责编辑文件。
// 本文件的所有 git 操作都发生在 client 进程内，不受 agent 侧 allow/deny
// 配置（extra_args）影响；对 agent 的 git 写禁令只是加固层，不是保证层。
//
// 全部操作在 cwd 锁内、任务 ctx 内执行（见 runner.Handle 的接入点）。

const gitCmdTimeout = 2 * time.Minute

// cloneTimeout 比单个 git 命令宽——大仓库首次 clone 可能慢。
const cloneTimeout = 10 * time.Minute

// GitBlockError 表示执行前检查失败，本次执行应被拒绝（工作目录与会话声明
// 不符 / 无法安全同步）。Reason 是面向用户的中文说明，直接进系统消息。
type GitBlockError struct{ Reason string }

func (e *GitBlockError) Error() string { return e.Reason }

// GitSync 描述会话声明的 git 绑定。Repo 已被 server 归一化；
// Branch 为会话声明的协作分支，为空时 preRun 解析远端默认分支
// （origin/HEAD → main → master；空仓库用本地初始分支名）并回填——
// 声明了仓库即全自动协作，不存在「只绑定不写」的 repo-only 模式。
type GitSync struct {
	Repo   string
	Branch string
}

// gitRun 在 dir 下执行 git 命令，返回 trim 后的输出。
// 失败时错误信息带输出尾部（截断），供系统消息展示排障线索。
func gitRun(ctx context.Context, dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, gitCmdTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.WaitDelay = cancelWaitDelay
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	out := strings.TrimSpace(buf.String())
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return out, fmt.Errorf("git %s 超时（%v）", strings.Join(args, " "), gitCmdTimeout)
		}
		tail := out
		if len(tail) > 300 {
			tail = "…" + tail[len(tail)-300:]
		}
		return out, fmt.Errorf("git %s 失败: %s", strings.Join(args, " "), tail)
	}
	return out, nil
}

// PromptHint 返回注入 system prompt 的 Git 工作约定（workspaceProvider 接口）。
// 刻意保持简短——git 生命周期由 client 托管（执行前同步/执行后提交推送），
// prompt 只负责机制认知与防幻觉，不承担约束执行（约束靠 client 托管 +
// extra_args deny，见设计文档 §7.6）。
func (g *GitSync) PromptHint() string {
	var b strings.Builder
	b.WriteString("\n## Git 工作约定\n")
	b.WriteString("本会话绑定了 Git 仓库，client 会在你每次执行前自动校验/同步工作目录：\n")
	fmt.Fprintf(&b, "- 仓库：%s", g.Repo)
	if g.Branch != "" {
		fmt.Fprintf(&b, "，分支：%s（执行前 client 已确保你在该分支最新代码上）", g.Branch)
	} else {
		b.WriteString("，分支：未声明（client 会以远端默认分支作为协作分支）")
	}
	b.WriteString("\n")
	b.WriteString("- 你只负责编辑文件；不要执行 git 写操作（commit/push/checkout/merge/reset 等），也不要建议用户去执行由 client 代管的同步动作\n")
	b.WriteString("- 你的改动会在回帖后由 client 自动提交并推送，无需你操心提交时机\n")
	b.WriteString("- 不要在回复中宣称你已完成任何 git 操作（如\"已提交/已推送\"）——你没有做过；需要了解仓库状态时只用只读命令（status/diff/log）\n")
	return b.String()
}

// PreRun 把执行目录对齐到会话声明的状态（agent 执行前调用）：
//  1. cwd 必须是 git 仓库；不是且为空目录（或不存在）→ 自动 clone 声明的
//     仓库；非空非仓库拒绝（不覆盖用户数据）；
//  2. origin 与声明仓库一致（归一化后比较）；
//  3. 声明了分支时：fetch origin → 远端无此分支则从默认分支自动创建
//     （新协作开局，postRun 推送创建远端分支）；有则切到声明分支
//     （有未提交改动拒绝切）→ 快进到 origin/<branch>；本地与远端分叉拒绝执行。
//
// 任何一步失败返回 *GitBlockError，调用方拒绝执行并发系统消息。
func (g *GitSync) PreRun(ctx context.Context, cwd string) error {
	if _, err := gitRun(ctx, cwd, "rev-parse", "--git-dir"); err != nil {
		// 不是 git 仓库：空目录（或不存在）→ 自动 clone 声明的仓库；
		// 非空非仓库 → 拒绝（不覆盖用户数据）。
		cloned, cerr := g.autoClone(ctx, cwd)
		if cerr != nil {
			return &GitBlockError{fmt.Sprintf(
				"工作目录 %s 不是 git 仓库，自动 clone %s 失败：%v", cwd, g.Repo, cerr)}
		}
		if !cloned {
			return &GitBlockError{fmt.Sprintf(
				"工作目录 %s 不是 git 仓库且非空（会话声明仓库 %s）；请绑定到该仓库的本地克隆目录，或清空目录让 client 自动 clone", cwd, g.Repo)}
		}
		// clone 成功：origin 即声明仓库，继续走绑定校验与分支对齐。
	}
	// 读原始配置而非 `remote get-url`：后者会应用 url.insteadOf 传输层重写，
	// 镜像/重写场景下拿到的不是用户配置的 origin，绑定校验会误判。
	origin, err := gitRun(ctx, cwd, "config", "--get", "remote.origin.url")
	if err != nil {
		return &GitBlockError{fmt.Sprintf("本地仓库未配置 origin remote（会话声明仓库 %s）", g.Repo)}
	}
	repoNorm := protocol.NormalizeGitRepo(g.Repo)
	if repoNorm == "" {
		return &GitBlockError{fmt.Sprintf(
			"会话声明的仓库 %q 无法归一化为远端地址，请检查会话设置", g.Repo)}
	}
	// 注意：origin 为本地路径时归一化结果为空串，必须拒绝——
	// 否则两侧空串相等会绕过仓库绑定校验。
	if norm := protocol.NormalizeGitRepo(origin); norm != repoNorm {
		return &GitBlockError{fmt.Sprintf(
			"本地 origin（%s）与会话声明仓库（%s）不一致，请检查会话绑定目录或会话设置", origin, g.Repo)}
	}
	if g.Branch != "" {
		if err := protocol.ValidateGitBranch(g.Branch); err != nil {
			return &GitBlockError{"会话声明的分支名非法：" + err.Error()}
		}
	}
	if _, err := gitRun(ctx, cwd, "fetch", "origin"); err != nil {
		return &GitBlockError{fmt.Sprintf("fetch origin 失败（请检查网络与仓库凭据）：%v", err)}
	}
	// 未声明分支 → 缺省用远端默认分支（动态解析），回填 g.Branch 供 postRun 复用。
	// 全新空仓库（无任何 ref）无默认分支可解析，用克隆得到的本地初始分支名。
	if g.Branch == "" {
		if repoEmpty(ctx, cwd) {
			cur0, cerr := curBranch(ctx, cwd)
			if cerr != nil {
				return &GitBlockError{cerr.Error()}
			}
			g.Branch = cur0
		} else {
			base, berr := defaultBranch(ctx, cwd)
			if berr != nil {
				return &GitBlockError{"未声明协作分支，且" + berr.Error()}
			}
			g.Branch = base
		}
	}
	cur, err := curBranch(ctx, cwd)
	if err != nil {
		return &GitBlockError{err.Error()}
	}

	// 远端不存在声明的分支：新协作开局——从远端默认分支自动创建，
	// postRun 随首轮改动推送（push -u 创建远端分支）。
	if _, rerr := gitRun(ctx, cwd, "show-ref", "--verify", "--quiet", "refs/remotes/origin/"+g.Branch); rerr != nil {
		if cur == g.Branch {
			return nil // 本地已在声明分支（远端还没有）：保留本地提交，postRun 推送创建
		}
		dirty, derr := g.isDirty(ctx, cwd)
		if derr != nil {
			return &GitBlockError{derr.Error()}
		}
		if dirty {
			return &GitBlockError{fmt.Sprintf(
				"工作目录有未提交改动，且需要切换到分支 %s；请先提交或 stash", g.Branch)}
		}
		base, berr := defaultBranch(ctx, cwd)
		if berr != nil {
			if repoEmpty(ctx, cwd) {
				// 全新空仓库（无任何 ref）：无默认分支可基于，直接建
				// unborn 分支，postRun 随首轮提交 push -u 创建远端分支。
				if _, cerr := gitRun(ctx, cwd, "checkout", g.Branch); cerr != nil {
					if _, cerr2 := gitRun(ctx, cwd, "checkout", "-b", g.Branch); cerr2 != nil {
						return &GitBlockError{fmt.Sprintf("在空仓库中创建分支 %s 失败：%v", g.Branch, cerr2)}
					}
				}
				return nil
			}
			return &GitBlockError{fmt.Sprintf("远端不存在分支 %s，且%s", g.Branch, berr.Error())}
		}
		// 本地已有同名分支 → 直接切过去（保留本地提交）；否则从默认分支建。
		if _, cerr := gitRun(ctx, cwd, "checkout", g.Branch); cerr != nil {
			if _, cerr2 := gitRun(ctx, cwd, "checkout", "-b", g.Branch, "origin/"+base); cerr2 != nil {
				return &GitBlockError{fmt.Sprintf("从 origin/%s 创建分支 %s 失败：%v", base, g.Branch, cerr2)}
			}
		}
		return nil
	}

	if cur != g.Branch {
		dirty, derr := g.isDirty(ctx, cwd)
		if derr != nil {
			return &GitBlockError{derr.Error()}
		}
		if dirty {
			return &GitBlockError{fmt.Sprintf(
				"工作目录有未提交改动，且需要切换到分支 %s；请先提交或 stash", g.Branch)}
		}
		if _, err := gitRun(ctx, cwd, "checkout", g.Branch); err != nil {
			// 本地无此分支：从 origin/<branch> 建立跟踪分支
			if _, err2 := gitRun(ctx, cwd, "checkout", "-b", g.Branch, "origin/"+g.Branch); err2 != nil {
				return &GitBlockError{fmt.Sprintf(
					"切换到分支 %s 失败（若远端不存在该分支，请检查会话设置）：%v", g.Branch, err2)}
			}
		}
	}
	// 快进到 origin/<branch>；本地领先（ahead）允许——postRun 会推送；分叉拒绝。
	behind, ahead, err := g.aheadBehind(ctx, cwd)
	if err != nil {
		return &GitBlockError{err.Error()}
	}
	if behind > 0 {
		if ahead > 0 {
			return &GitBlockError{fmt.Sprintf(
				"本地分支 %s 与远端分叉（本地领先 %d、落后 %d），请先人工处理", g.Branch, ahead, behind)}
		}
		if _, err := gitRun(ctx, cwd, "merge", "--ff-only", "origin/"+g.Branch); err != nil {
			return &GitBlockError{fmt.Sprintf("快进到 origin/%s 失败：%v", g.Branch, err)}
		}
	}
	return nil
}

// defaultBranch 解析远端默认分支：优先 origin/HEAD（clone 自动设置），
// 依次退回探测 origin/main、origin/master。都不可用返回错误。
func defaultBranch(ctx context.Context, cwd string) (string, error) {
	if out, err := gitRun(ctx, cwd, "symbolic-ref", "refs/remotes/origin/HEAD"); err == nil {
		if ref := strings.TrimSpace(out); ref != "" {
			return strings.TrimPrefix(ref, "refs/remotes/origin/"), nil
		}
	}
	for _, c := range []string{"main", "master"} {
		if _, err := gitRun(ctx, cwd, "show-ref", "--verify", "--quiet", "refs/remotes/origin/"+c); err == nil {
			return c, nil
		}
	}
	return "", fmt.Errorf("无法解析远端默认分支（origin/HEAD/main/master 均不可用）")
}

// autoClone 在 cwd 为空目录（或不存在）时把声明的仓库 clone 进去。
// cwd 非空且不是 git 仓库时不动它（返回 cloned=false，由调用方阻断）。
//
// clone 地址由归一化仓库地址（host/path）重建：先试 scp 风格（走 ssh，
// 开发机通常已配密钥/agent），再试 https（credential helper / 匿名公有仓）。
// 归一化丢掉了原 scheme，两个候选覆盖常见凭据形态。全部以非交互方式执行
// （GIT_TERMINAL_PROMPT=0、ssh BatchMode）：不弹凭据/主机确认提示，
// 失败即换下一个候选。
func (g *GitSync) autoClone(ctx context.Context, cwd string) (cloned bool, err error) {
	if fi, serr := os.Stat(cwd); serr == nil {
		if !fi.IsDir() {
			return false, fmt.Errorf("工作目录 %s 已存在且不是目录", cwd)
		}
		entries, derr := os.ReadDir(cwd)
		if derr != nil {
			return false, derr
		}
		if len(entries) > 0 {
			return false, nil // 非空：不覆盖用户数据
		}
	} else if !errors.Is(serr, fs.ErrNotExist) {
		return false, serr
	} else if err := os.MkdirAll(cwd, 0o755); err != nil {
		return false, fmt.Errorf("创建工作目录 %s 失败: %v", cwd, err)
	}

	host, path, _ := strings.Cut(g.Repo, "/")
	var candidates []string
	if host != "" && path != "" {
		// 必须带 git@ 前缀：scp 风格省略用户时 ssh 会用本地用户名
		// （如 sunlei@github.com）导致 publickey 拒绝。git@ 是
		// GitHub/GitLab/Gitee 等平台的统一约定。
		candidates = append(candidates, "git@"+host+":"+path)
	}
	candidates = append(candidates, "https://"+g.Repo)
	var errs []string
	for _, u := range candidates {
		cctx, cancel := context.WithTimeout(ctx, cloneTimeout)
		cmd := exec.CommandContext(cctx, "git", "clone", u, ".")
		cmd.Dir = cwd
		cmd.WaitDelay = cancelWaitDelay
		cmd.Env = append(os.Environ(),
			"GIT_TERMINAL_PROMPT=0",
			"GIT_SSH_COMMAND=ssh -o BatchMode=yes",
		)
		var buf bytes.Buffer
		cmd.Stdout = &buf
		cmd.Stderr = &buf
		runErr := cmd.Run()
		cancel()
		if runErr == nil {
			return true, nil
		}
		tail := strings.TrimSpace(buf.String())
		if len(tail) > 200 {
			tail = "…" + tail[len(tail)-200:]
		}
		errs = append(errs, fmt.Sprintf("%s: %v %s", u, runErr, tail))
	}
	// 聚合全部候选的失败原因：只报最后一个（https）会掩盖 ssh 失败的真实原因。
	return false, fmt.Errorf("全部尝试均失败：%s", strings.Join(errs, "；"))
}

// postRun 在 agent 执行结束后收尾（仍在 cwd 锁内）：
//   - 分支在执行期间被改动 → 不提交不推送，返回提醒；
//   - 执行失败 → 不自动提交（保护半成品），有未提交改动时提醒人工处理；
//   - 执行成功且有改动 → 自动 add -A + commit；领先远端 → push。
//     Branch 由 preRun 解析回填（声明分支或远端默认分支）；为空说明
//     未走 preRun，不做任何 git 写操作。
//
// 返回值 notices 是应发到会话的系统消息（git 命令失败转为提醒而非 error——
// 收尾异常不应中断回帖流程）；error 仅在程序性错误时非 nil。
func (g *GitSync) PostRun(ctx context.Context, cwd string, runOK bool, agentName, triggerMsgID string) (notices []string, err error) {
	if g.Branch != "" {
		cur, cerr := curBranch(ctx, cwd)
		if cerr != nil {
			return append(notices, "读取当前分支失败，跳过 git 收尾："+cerr.Error()), nil
		}
		if cur != g.Branch {
			return append(notices, fmt.Sprintf(
				"执行期间分支被改为 %s（会话声明 %s），本轮改动未提交未推送，请人工处理", cur, g.Branch)), nil
		}
	}
	dirty, derr := g.isDirty(ctx, cwd)
	if derr != nil {
		return append(notices, derr.Error()), nil
	}
	if !runOK {
		if dirty {
			notices = append(notices,
				"任务执行失败，工作目录中的未提交改动已原样保留（未自动提交），请检查处理")
		}
		return notices, nil
	}
	if g.Branch == "" {
		// preRun 成功后 Branch 必已解析回填；为空说明未走 preRun——不做写操作。
		return append(notices, "未解析出协作分支，本轮改动未提交未推送，请人工处理"), nil
	}
	if dirty {
		msg := fmt.Sprintf("agentmesh(%s): 自动提交", agentName)
		if id := shortMsgID(triggerMsgID); id != "" {
			msg += " [" + id + "]"
		}
		if _, err := gitRun(ctx, cwd, "add", "-A"); err != nil {
			return append(notices, "git add 失败，本轮改动未提交："+err.Error()), nil
		}
		if _, err := gitRun(ctx, cwd, "commit", "-m", msg); err != nil {
			return append(notices, fmt.Sprintf(
				"git commit 失败（请检查该目录是否配置了 user.name/user.email）：%v", err)), nil
		}
		notices = append(notices, "本轮改动已自动提交："+msg)
	}
	// 远端分支不存在（preRun 刚自动创建的本地分支，还没推过）→ 直接推送创建。
	if _, rerr := gitRun(ctx, cwd, "show-ref", "--verify", "--quiet", "refs/remotes/origin/"+g.Branch); rerr != nil {
		if !hasCommits(ctx, cwd) {
			return notices, nil // 空仓库尚无任何提交：远端暂无分支可创建，静默
		}
		if _, err := gitRun(ctx, cwd, "push", "-u", "origin", g.Branch); err != nil {
			return append(notices, fmt.Sprintf(
				"git push 失败（请检查仓库凭据与远端分支保护规则）：%v", err)), nil
		}
		notices = append(notices, fmt.Sprintf("远端原无分支 %s，已创建并推送", g.Branch))
		return notices, nil
	}
	_, ahead, aerr := g.aheadBehind(ctx, cwd)
	if aerr != nil {
		return append(notices, "与远端比较失败，跳过推送："+aerr.Error()), nil
	}
	if ahead > 0 {
		if _, err := gitRun(ctx, cwd, "push", "origin", g.Branch); err != nil {
			return append(notices, fmt.Sprintf(
				"git push 失败（请检查仓库凭据与远端分支保护规则）：%v", err)), nil
		}
		notices = append(notices, fmt.Sprintf("已推送 %d 个提交到 origin/%s", ahead, g.Branch))
	}
	return notices, nil
}

// curBranch 读取当前分支名。空仓库的 unborn HEAD 上 rev-parse 会失败，
// 回退到 symbolic-ref（unborn 分支也有名字）。
func curBranch(ctx context.Context, cwd string) (string, error) {
	if out, err := gitRun(ctx, cwd, "rev-parse", "--abbrev-ref", "HEAD"); err == nil {
		return strings.TrimSpace(out), nil
	}
	out, err := gitRun(ctx, cwd, "symbolic-ref", "--short", "HEAD")
	if err != nil {
		return "", errors.New("读取当前分支失败（HEAD 无对应分支？）")
	}
	return strings.TrimSpace(out), nil
}

// repoEmpty 报告仓库是否没有任何 ref（clone 自无提交的远端）。
func repoEmpty(ctx context.Context, cwd string) bool {
	_, err := gitRun(ctx, cwd, "show-ref")
	return err != nil
}

// hasCommits 报告 HEAD 上是否已有至少一个提交（push 的前提）。
func hasCommits(ctx context.Context, cwd string) bool {
	_, err := gitRun(ctx, cwd, "rev-parse", "--verify", "--quiet", "HEAD")
	return err == nil
}

// isDirty 判断工作目录是否有未提交改动（含未跟踪文件）。
func (g *GitSync) isDirty(ctx context.Context, cwd string) (bool, error) {
	out, err := gitRun(ctx, cwd, "status", "--porcelain")
	if err != nil {
		return false, fmt.Errorf("读取工作目录状态失败：%v", err)
	}
	return strings.TrimSpace(out) != "", nil
}

// aheadBehind 返回当前分支相对 origin/<Branch> 的落后/领先提交数。
func (g *GitSync) aheadBehind(ctx context.Context, cwd string) (behind, ahead int, err error) {
	out, err := gitRun(ctx, cwd, "rev-list", "--count", "--left-right", "HEAD...origin/"+g.Branch)
	if err != nil {
		return 0, 0, fmt.Errorf("与 origin/%s 比较失败：%v", g.Branch, err)
	}
	// 左 = 仅 HEAD 有（ahead），右 = 仅 origin/<Branch> 有（behind）
	var l, r int
	if _, serr := fmt.Sscanf(strings.TrimSpace(out), "%d %d", &l, &r); serr != nil {
		return 0, 0, fmt.Errorf("解析 origin/%s 比较结果失败: %q", g.Branch, out)
	}
	return r, l, nil
}

// shortMsgID 取消息 id 尾部 8 位（newID 形如 m_<16hex>，尾段已足够唯一），
// 用于自动提交信息的溯源标注。
func shortMsgID(id string) string {
	if len(id) <= 8 {
		return id
	}
	return id[len(id)-8:]
}
