// Package protocol 定义 agentmesh server 与 client 共享的数据结构。
// 不变量（见设计文档 12.6）：seq 只由 server 生成；sender 身份由 server 依据 token 推导；
// mention 解析只发生在 server 的消息入库事务内。
package protocol

import (
	"fmt"
	"regexp"
)

// NameRe 校验 client_name / agent_name：禁止 : 和 @（mention token 的分隔符）、禁止空白；
// 允许 .（兼容 IP 作 client 名）。server 与 client 双侧校验，server 为权威。
var NameRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

func ValidateName(what, s string) error {
	if s == "" {
		return fmt.Errorf("%s 不能为空", what)
	}
	if len(s) > 64 {
		return fmt.Errorf("%s %q 过长（上限 64）", what, s)
	}
	if !NameRe.MatchString(s) {
		return fmt.Errorf("%s %q 非法：只允许 A-Z a-z 0-9 . _ -", what, s)
	}
	return nil
}

// MakeToken 生成规范 mention token，形如 @agent_name:client_name。
func MakeToken(agentName, clientName string) string {
	return "@" + agentName + ":" + clientName
}

// SplitToken 拆解 mention token；格式非法时 ok=false。
func SplitToken(token string) (agentName, clientName string, ok bool) {
	s, found := cutPrefix(token, "@")
	if !found {
		return "", "", false
	}
	agentName, clientName, ok = cut(s, ":")
	if !ok || agentName == "" || clientName == "" {
		return "", "", false
	}
	return agentName, clientName, true
}

func cutPrefix(s, prefix string) (string, bool) {
	for i := 0; i < len(prefix); i++ {
		if i >= len(s) || s[i] != prefix[i] {
			return s, false
		}
	}
	return s[len(prefix):], true
}

func cut(s, sep string) (before, after string, found bool) {
	if i := index(s, sep); i >= 0 {
		return s[:i], s[i+len(sep):], true
	}
	return s, "", false
}

func index(s, sep string) int {
	for i := 0; i+len(sep) <= len(s); i++ {
		if s[i:i+len(sep)] == sep {
			return i
		}
	}
	return -1
}

// ---------- 注册 ----------

type AgentInfo struct {
	Name         string   `json:"name"`
	Kind         string   `json:"kind"` // claude-code | copilot | codex | echo …
	Display      string   `json:"display,omitempty"`
	Capabilities []string `json:"capabilities,omitempty"`
	Command      string   `json:"command,omitempty"` // 可选，缺省按 Kind 推断
}

type RegisterRequest struct {
	// 不再携带 client_name / display：身份完全由 device token 推导，
	// 本地存的名称只是信息展示，不参与注册校验。
	Agents   []AgentInfo `json:"agents"`
	Projects []string    `json:"projects"` // 声明支持的会话 id 列表
}

// RegisterResponse 回带 server 实际接受的会话列表与该 client 的规范身份
// （client 启动时据此回写本地配置，仅作信息同步）。
type RegisterResponse struct {
	OK               bool     `json:"ok"`
	AcceptedProjects []string `json:"accepted_projects"`
	ClosedProjects   []string `json:"closed_projects,omitempty"` // 已绑定但已被 server 关闭的会话（client 据此禁用本地 project）
	ClientID         string   `json:"client_id,omitempty"`
	ClientName       string   `json:"client_name"`
	Display          string   `json:"display,omitempty"`
}

// ClientInfoResponse 是 GET /api/clients/me 的响应：server 从 device token 反查的规范身份。
type ClientInfoResponse struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Display string `json:"display,omitempty"`
}

type CreateClientRequest struct {
	Name    string `json:"name"`
	Display string `json:"display,omitempty"`
}

type InitClientResponse struct {
	ClientID string `json:"client_id"`
	Name     string `json:"name"`
	Token    string `json:"token"` // device token，只在创建时出现一次
}

// ---------- 用户体系 ----------

type UserView struct {
	ID       string `json:"id"`
	Username string `json:"username"`
	Role     string `json:"role"` // admin | user
}

type AuthRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

type AuthResponse struct {
	Token string   `json:"token"` // 登录会话 token
	User  UserView `json:"user"`
}

// ClientView 是 client 在管理页面上的展示形态（不含任何密钥）。
type ClientView struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Display   string `json:"display,omitempty"`
	OwnerName string `json:"owner_name,omitempty"`
	Online    bool   `json:"online"`
}

// ---------- 消息 ----------

// Sender 为 nil 表示系统消息（无发送者）。
type Sender struct {
	Kind     string `json:"kind"` // agent | user
	ClientID string `json:"client_id,omitempty"`
	AgentID  string `json:"agent_id,omitempty"`
	UserID   string `json:"user_id,omitempty"`
	Token    string `json:"token,omitempty"` // mention token，仅 agent 消息
	Display  string `json:"display"`         // server 组装的展示名
}

// Mention 是解析后的结构化 at（resolved 恒为 true；未命中的 @ 按普通文本处理，不出现在这里）。
type Mention struct {
	Token      string `json:"token"`
	ClientID   string `json:"client_id"`
	ClientName string `json:"client_name"`
	AgentID    string `json:"agent_id"`
	AgentName  string `json:"agent_name"`
}

type Message struct {
	ID             string    `json:"id"`
	ConversationID string    `json:"conversation_id"`
	Seq            int64     `json:"seq"`
	Sender         *Sender   `json:"sender"` // null = 系统消息
	Body           string    `json:"body"`
	Mentions       []Mention `json:"mentions,omitempty"`
	// TriggerMessageID：agent 消息触发它的上游消息 id（权限回溯用：
	// 沿触发链找到发起的人类用户，其权限约束本条消息的 mention）。
	TriggerMessageID string `json:"trigger_message_id,omitempty"`
	CreatedAt        string `json:"created_at"`
}

// ---------- 会话与名单 ----------

type Conversation struct {
	ID             string                `json:"id"`
	Title          string                `json:"title"`
	Description    string                `json:"description,omitempty"`
	AutoRoundLimit int                   `json:"auto_round_limit"`   // 无人类介入的连续 agent 消息上限
	Status         string                `json:"status"`             // open | closed（closed 为终态：拒收新消息）
	Metadata       *ConversationMetadata `json:"metadata,omitempty"` // 会话 metadata（分类嵌套，见 ConversationMetadata）
	OwnerID        string                `json:"owner_id,omitempty"`
	OwnerName      string                `json:"owner_name,omitempty"` // 创建者用户名（server 关联查询）
	CreatedAt      string                `json:"created_at"`
}

type ConvInfo struct {
	ID          string                `json:"id"`
	Title       string                `json:"title"`
	Description string                `json:"description,omitempty"`
	LatestSeq   int64                 `json:"latest_seq"`
	Status      string                `json:"status"` // open | closed
	Metadata    *ConversationMetadata `json:"metadata,omitempty"`
}

type RosterEntry struct {
	Token        string   `json:"token"`
	ClientID     string   `json:"client_id"`
	ClientName   string   `json:"client_name"`
	AgentID      string   `json:"agent_id"`
	AgentName    string   `json:"agent_name"`
	Kind         string   `json:"kind"`
	Display      string   `json:"display"`
	Capabilities []string `json:"capabilities,omitempty"`
	Online       bool     `json:"online"`
}

type AgentView struct {
	Token        string   `json:"token"`
	ClientID     string   `json:"client_id"`
	ClientName   string   `json:"client_name"`
	AgentID      string   `json:"agent_id"`
	AgentName    string   `json:"agent_name"`
	Kind         string   `json:"kind"`
	Display      string   `json:"display"`
	Capabilities []string `json:"capabilities,omitempty"`
	Online       bool     `json:"online"`
	IsPublic     bool     `json:"is_public"` // public = 所有用户可 @，无需单独授权
}

// AgentRef 以 (client, agent name) 标识一个 agent——与 mention token 的
// 构成一致。client 重启会重新注册 agent（id 变化），授权/公开设置因此
// 不能挂在 agent id 上。
type AgentRef struct {
	ClientID  string `json:"client_id"`
	AgentName string `json:"agent_name"`
}

type SetUserGrantsRequest struct {
	Agents []AgentRef `json:"agents"` // 全量替换该用户的授权列表
}

type SetAgentPublicRequest struct {
	ClientID  string `json:"client_id"`
	AgentName string `json:"agent_name"`
	IsPublic  bool   `json:"is_public"`
}

type MetadataResponse struct {
	Conversation Conversation  `json:"conversation"`
	SystemPrompt string        `json:"system_prompt"` // server 组装好的完整 system prompt
	Roster       []RosterEntry `json:"roster"`
	LatestSeq    int64         `json:"latest_seq"`
}

// ---------- 请求体 ----------

type PostMessageRequest struct {
	Body      string `json:"body"`
	AgentName string `json:"agent_name,omitempty"` // client 发消息时指明以哪个 agent 的名义
	// TriggerMessageID：agent 回帖时带上触发它的消息 id，server 据此回溯
	// 发起用户做 mention 权限过滤；缺失时该消息的 mention 会被全部剥离。
	TriggerMessageID string `json:"trigger_message_id,omitempty"`
}

type NoticeRequest struct {
	ConversationID string `json:"conversation_id"`
	Body           string `json:"body"`
}

type CreateConversationRequest struct {
	ID             string                `json:"id,omitempty"` // 可选：指定会话 id（需符合命名规则且未被占用）
	Title          string                `json:"title"`
	Description    string                `json:"description,omitempty"`
	AutoRoundLimit int                   `json:"auto_round_limit,omitempty"`
	Metadata       *ConversationMetadata `json:"metadata,omitempty"` // server 按 provider 适配器校验归一化
}

// UpdateConversationMetadataRequest 全量替换会话 metadata。
// 空 metadata / 无 workspace = 清除。
type UpdateConversationMetadataRequest struct {
	Metadata *ConversationMetadata `json:"metadata"`
}

// ---------- SSE 事件 ----------

const (
	EventMention             = "mention"
	EventMessage             = "message"
	EventRosterChanged       = "roster_changed"
	EventConversationLeft    = "conversation_left"
	EventConversationClosed  = "conversation_closed"
	EventConversationUpdated = "conversation_updated"
)

// ConversationUpdatedEvent 是会话元数据更新事件的负载：metadata 变更（如 git 仓库/分支）
// 后广播给前端，列表徽标与会话设置据此同步。client 无需实时响应——
// 它在每次执行前拉 metadata，天然读到最新值。
type ConversationUpdatedEvent struct {
	Conv ConvInfo `json:"conv"`
}

// ConversationClosedEvent 是会话关闭事件的负载：推送给绑定了该会话的所有 client，
// client 收到后禁用本地 project（保留 cwd 与状态；closed 为终态，暂不提供 reopen）。
type ConversationClosedEvent struct {
	ConversationID string `json:"conversation_id"`
}

type Event struct {
	Type string `json:"type"`
	Data any    `json:"data"`
}

type MentionEvent struct {
	ConversationID string `json:"conversation_id"`
	Token          string `json:"token"`
	ClientID       string `json:"client_id,omitempty"`
	AgentName      string `json:"agent_name"`
	MessageID      string `json:"message_id"`
	Seq            int64  `json:"seq"`
}

// PendingResponse 是 GET /api/conversations/{id}/pending 的响应：
// 游标之后发给调用方 client 的 mention 事件（server 端完成路由判定），
// 以及 client 应推进到的新游标。结构与 SSE 推送的 MentionEvent 一致。
type PendingResponse struct {
	Events []MentionEvent `json:"events"`
	Cursor int64          `json:"cursor"`
}

type MessageEvent struct {
	Message Message `json:"message"`
}

type RosterEvent struct {
	ConversationID string        `json:"conversation_id"`
	Roster         []RosterEntry `json:"roster"`
}
