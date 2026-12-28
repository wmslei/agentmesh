package server

import (
	"fmt"
	"sort"
	"strings"

	"agentmesh/protocol"
)

// workspaceProvider 是工作区 provider 的 server 侧行为。框架核心只做
// 「读 workspace.provider → 分发到适配器」；config 的键、校验、租约语义
// 全部收在适配器里——将来加新 provider 只需注册一项。
type workspaceProvider interface {
	// validateConfig 校验并归一化 provider 专属配置，返回只含非空归一化
	// 值的副本；未知 config 键拒绝。
	validateConfig(cfg map[string]string) (map[string]string, error)
	// leaseConflict 判断两份 config（均已归一化）是否占用同一资源：
	// 冲突时返回 true 与资源的可读描述（进 409 提示）。
	leaseConflict(a, b map[string]string) (bool, string)
}

var workspaceProviders = map[string]workspaceProvider{
	protocol.WorkspaceGitProvider: gitWorkspaceProvider{},
}

func providerNames() string {
	names := make([]string, 0, len(workspaceProviders))
	for n := range workspaceProviders {
		names = append(names, n)
	}
	sort.Strings(names)
	return strings.Join(names, "、")
}

// ValidateConversationMetadata 校验并归一化会话 metadata（全量替换语义）：
// workspace.provider 必须是已注册的 provider，config 交给对应适配器校验。
// 无 workspace / provider 为空 → 返回 nil（清除语义）。
func ValidateConversationMetadata(m *protocol.ConversationMetadata) (*protocol.ConversationMetadata, error) {
	ws := m.GetWorkspace()
	if ws == nil || strings.TrimSpace(ws.Provider) == "" {
		return nil, nil
	}
	p := workspaceProviders[ws.Provider]
	if p == nil {
		return nil, fmt.Errorf("不支持的 workspace provider %q（当前支持：%s）", ws.Provider, providerNames())
	}
	cfg, err := p.validateConfig(ws.Config)
	if err != nil {
		return nil, fmt.Errorf("workspace(%s)：%w", ws.Provider, err)
	}
	return &protocol.ConversationMetadata{
		Workspace: &protocol.Workspace{Provider: ws.Provider, Config: cfg},
	}, nil
}

// ---------- git provider ----------

type gitWorkspaceProvider struct{}

var gitConfigKeys = map[string]bool{
	protocol.GitConfigRepo:   true,
	protocol.GitConfigBranch: true,
}

func (gitWorkspaceProvider) validateConfig(cfg map[string]string) (map[string]string, error) {
	for k := range cfg {
		if !gitConfigKeys[k] {
			return nil, fmt.Errorf("不支持的 config 键 %q（已知键：%s、%s）", k, protocol.GitConfigRepo, protocol.GitConfigBranch)
		}
	}
	out := map[string]string{}
	repo := strings.TrimSpace(cfg[protocol.GitConfigRepo])
	if repo == "" {
		return nil, fmt.Errorf("config.repo 不能为空（填写仓库地址，或清除 provider 表示无工作区）")
	}
	n := protocol.NormalizeGitRepo(repo)
	if n == "" {
		return nil, fmt.Errorf("repo %q 非法：必须是远端仓库地址（https/ssh/scp 风格），不支持本地路径", repo)
	}
	out[protocol.GitConfigRepo] = n
	if br := strings.TrimSpace(cfg[protocol.GitConfigBranch]); br != "" {
		if err := protocol.ValidateGitBranch(br); err != nil {
			return nil, err
		}
		out[protocol.GitConfigBranch] = br
	}
	return out, nil
}

// leaseConflict：同仓库即可能冲突——任一侧未声明分支时按通配处理：
// client 运行时才把缺省分支解析为远端默认分支，server 无法预知它是否与
// 对方的显式分支重合，保守视为冲突（可解释）。
func (gitWorkspaceProvider) leaseConflict(a, b map[string]string) (bool, string) {
	ra, rb := a[protocol.GitConfigRepo], b[protocol.GitConfigRepo]
	if ra == "" || ra != rb {
		return false, ""
	}
	ba, bb := a[protocol.GitConfigBranch], b[protocol.GitConfigBranch]
	if ba != "" && bb != "" && ba != bb {
		return false, ""
	}
	desc := ra
	if ba != "" {
		desc += "@" + ba
	} else {
		desc += "（未声明分支，缺省为远端默认分支）"
	}
	return true, desc
}
