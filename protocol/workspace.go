package protocol

// 会话 metadata 采用分类嵌套结构，当前只有一个分类 workspace（工作区）。
// 框架核心只认识 workspace.provider（路由到具体 provider 适配器），
// provider 专属配置放在不透明的 Config 里原样透传——因此框架不含任何
// 具体 provider（如 git）的字段语义。git 的 config 键与校验见下。

const (
	// WorkspaceGitProvider 是内置 git provider 的名字。
	WorkspaceGitProvider = "git"

	// git provider 的 config 键（仅 client 侧 GitProvider 与 server 侧 git
	// 适配器认识；框架不读这些键）。
	GitConfigRepo   = "repo"   // 远端仓库地址；server 存归一化形式
	GitConfigBranch = "branch" // 协作分支；可空 = client 运行时解析远端默认分支
)

// Workspace 声明会话的工作区绑定。Provider 为空表示无工作区。
// Config 是 provider 专属配置，框架只透传给对应适配器校验，不解析其内容。
type Workspace struct {
	Provider string            `json:"provider"`
	Config   map[string]string `json:"config,omitempty"`
}

// Get 返回 config 中某键的值（Workspace 或 Config 为 nil 时返回空串）。
func (w *Workspace) Get(key string) string {
	if w == nil || w.Config == nil {
		return ""
	}
	return w.Config[key]
}

// ConversationMetadata 是会话的强类型 metadata。新增 metadata 分类时在此
// 加字段；server 用 DisallowUnknownFields 拒绝未知键（白名单）。
type ConversationMetadata struct {
	Workspace *Workspace `json:"workspace,omitempty"`
}

// GetWorkspace 返回会话声明的 workspace（metadata 为 nil 时安全返回 nil）。
func (m *ConversationMetadata) GetWorkspace() *Workspace {
	if m == nil {
		return nil
	}
	return m.Workspace
}
