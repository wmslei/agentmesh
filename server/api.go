package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"agentmesh/protocol"
)

type ctxKey int

const (
	ctxClient ctxKey = iota
	ctxUser
)

// Server 组装 HTTP 路由与鉴权。
type Server struct {
	store  *Store
	reg    *Registry
	hub    *Hub
	svc    *Service
	users  *UserManager
	webDir string
}

func NewServer(store *Store, reg *Registry, hub *Hub, svc *Service,
	users *UserManager, webDir string) *Server {
	return &Server{store: store, reg: reg, hub: hub, svc: svc,
		users: users, webDir: webDir}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	// 认证（注册 / 登录 / 当前用户 / 登出）
	mux.HandleFunc("POST /api/auth/register", s.authRegister)
	mux.HandleFunc("POST /api/auth/login", s.authLogin)
	mux.HandleFunc("GET /api/auth/me", s.userAuth(s.authMe))
	mux.HandleFunc("POST /api/auth/logout", s.userAuth(s.authLogout))

	// client 管理（登录用户可列出；创建仅 admin，device token 只在创建时返回）
	mux.HandleFunc("GET /api/clients", s.userAuth(s.listClients))
	mux.HandleFunc("POST /api/clients", s.userAuth(s.createClient))
	mux.HandleFunc("DELETE /api/clients/{id}", s.userAuth(s.deleteClient))
	// 兼容旧路径：设备端 init 流程用 admin token 领取 device token
	mux.HandleFunc("GET /api/admin/clients", s.userAuth(s.listClients))
	mux.HandleFunc("POST /api/admin/clients", s.userAuth(s.createClient))

	// client API（device token 鉴权）
	mux.HandleFunc("POST /api/clients/register", s.clientAuth(s.register))
	mux.HandleFunc("GET /api/clients/me", s.clientAuth(s.clientMe))
	mux.HandleFunc("GET /api/clients/stream", s.clientAuth(s.clientStream))
	mux.HandleFunc("GET /api/conversations", s.clientAuth(s.listMyConversations))
	mux.HandleFunc("GET /api/conversations/{id}/metadata", s.clientAuth(s.metadata))
	mux.HandleFunc("GET /api/conversations/{id}/messages", s.clientAuth(s.messages))
	mux.HandleFunc("GET /api/conversations/{id}/pending", s.clientAuth(s.pending))
	mux.HandleFunc("POST /api/conversations/{id}/messages", s.clientAuth(s.postMessage))
	mux.HandleFunc("POST /api/clients/notice", s.clientAuth(s.notice))

	// 用户/前端 API（用户会话 token 或 admin token 鉴权）
	mux.HandleFunc("GET /api/user/conversations", s.userAuth(s.userListConversations))
	mux.HandleFunc("POST /api/user/conversations", s.userAuth(s.userCreateConversation))
	mux.HandleFunc("GET /api/user/conversations/{id}/messages", s.userAuth(s.userMessages))
	mux.HandleFunc("POST /api/user/conversations/{id}/messages", s.userAuth(s.userPostMessage))
	mux.HandleFunc("POST /api/user/conversations/{id}/close", s.userAuth(s.userCloseConversation))
	mux.HandleFunc("PUT /api/user/conversations/{id}/metadata", s.userAuth(s.userUpdateConversationMetadata))
	mux.HandleFunc("GET /api/user/conversations/{id}/roster", s.userAuth(s.userRoster))
	mux.HandleFunc("GET /api/agents", s.userAuth(s.allAgents))
	mux.HandleFunc("GET /api/users/stream", s.userAuth(s.userStream))

	// admin 权限管理（仅管理员）
	mux.HandleFunc("GET /api/admin/users", s.userAuth(s.adminListUsers))
	mux.HandleFunc("GET /api/admin/users/{id}/grants", s.userAuth(s.adminUserGrants))
	mux.HandleFunc("PUT /api/admin/users/{id}/grants", s.userAuth(s.adminSetUserGrants))
	mux.HandleFunc("PUT /api/admin/agents/public", s.userAuth(s.adminSetAgentPublic))

	if s.webDir != "" {
		if fi, err := os.Stat(s.webDir); err == nil && fi.IsDir() {
			mux.Handle("/", http.FileServer(http.Dir(s.webDir)))
		}
	}
	return mux
}

// ---------- 鉴权 ----------

func bearer(r *http.Request) string {
	if h := r.Header.Get("Authorization"); h != "" {
		if v, ok := strings.CutPrefix(h, "Bearer "); ok {
			return strings.TrimSpace(v)
		}
		return ""
	}
	// EventSource 无法设置 header，SSE 端点允许 ?token= 回退
	return r.URL.Query().Get("token")
}

// userAuth 只接受用户会话 token：admin 与普通用户都通过账号登录，
// 不再支持 ADMIN_TOKEN 之类的静态 token。
func (s *Server) userAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u := s.users.Authenticate(bearer(r))
		if u == nil {
			writeErr(w, http.StatusUnauthorized, "未登录或登录已过期")
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), ctxUser, u)))
	}
}

func userFrom(r *http.Request) *UserRecord {
	u, _ := r.Context().Value(ctxUser).(*UserRecord)
	return u
}

func (s *Server) clientAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cl := s.reg.Authenticate(bearer(r))
		if cl == nil {
			writeErr(w, http.StatusUnauthorized, "invalid client token")
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), ctxClient, cl)))
	}
}

func clientFrom(r *http.Request) *ClientRecord {
	cl, _ := r.Context().Value(ctxClient).(*ClientRecord)
	return cl
}

// ---------- 认证 ----------

func (s *Server) authRegister(w http.ResponseWriter, r *http.Request) {
	var req protocol.AuthRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体非法")
		return
	}
	u, token, err := s.users.Register(req.Username, req.Password)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, protocol.AuthResponse{Token: token, User: u.View()})
}

func (s *Server) authLogin(w http.ResponseWriter, r *http.Request) {
	var req protocol.AuthRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体非法")
		return
	}
	u, token, err := s.users.Login(req.Username, req.Password)
	if err != nil {
		writeErr(w, http.StatusUnauthorized, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, protocol.AuthResponse{Token: token, User: u.View()})
}

func (s *Server) authMe(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, userFrom(r).View())
}

func (s *Server) authLogout(w http.ResponseWriter, r *http.Request) {
	_ = s.users.Logout(bearer(r))
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// ---------- client 管理 ----------

func (s *Server) createClient(w http.ResponseWriter, r *http.Request) {
	var req protocol.CreateClientRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体非法")
		return
	}
	// 仅 admin 可创建 client（普通用户通过 admin 签发的 device token 使用 client）
	u := userFrom(r)
	if u == nil || u.Role != "admin" {
		writeErr(w, http.StatusForbidden, "仅管理员可创建 client")
		return
	}
	c, token, err := s.reg.Issue(req.Name, req.Display, u.ID)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, protocol.InitClientResponse{ClientID: c.ID, Name: req.Name, Token: token})
}

func (s *Server) listClients(w http.ResponseWriter, r *http.Request) {
	clients, err := s.reg.ListClientsFor(userFrom(r))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := make([]protocol.ClientView, 0, len(clients))
	for _, c := range clients {
		out = append(out, protocol.ClientView{
			ID: c.ID, Name: c.Name, Display: c.Display,
			OwnerName: c.OwnerName, Online: s.reg.IsOnline(c.ID),
		})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) deleteClient(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	cl, err := s.reg.ClientByID(id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if cl == nil {
		writeErr(w, http.StatusNotFound, "client 不存在")
		return
	}
	u := userFrom(r)
	if u == nil || (u.Role != "admin" && cl.OwnerUserID != u.ID) {
		writeErr(w, http.StatusForbidden, "只能删除自己名下的 client")
		return
	}
	if err := s.reg.DeleteClient(id); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// ---------- client API ----------

func (s *Server) register(w http.ResponseWriter, r *http.Request) {
	cl := clientFrom(r)
	var req protocol.RegisterRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体非法")
		return
	}
	// 身份完全由 device token 推导；注册请求不携带也不校验 client_name。
	if err := s.reg.Register(cl.ID, cl.Name, req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	// 回读持久化结果，client 据此确认自己声明了哪些会话
	accepted, err := s.reg.ProjectsFor(cl.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	// 关闭状态兜底同步：SSE 事件可能因断线丢失，client 据此禁用本地 project
	closed, err := s.reg.ClosedProjectsFor(cl.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, protocol.RegisterResponse{
		OK: true, AcceptedProjects: accepted, ClosedProjects: closed,
		ClientID: cl.ID, ClientName: cl.Name, Display: cl.Display,
	})
}

// clientMe 用 device token 反查规范身份（name/display），供 init 反查注册名与排错。
func (s *Server) clientMe(w http.ResponseWriter, r *http.Request) {
	cl := clientFrom(r)
	writeJSON(w, http.StatusOK, protocol.ClientInfoResponse{ID: cl.ID, Name: cl.Name, Display: cl.Display})
}

func (s *Server) listMyConversations(w http.ResponseWriter, r *http.Request) {
	cl := clientFrom(r)
	projects, err := s.reg.ProjectsFor(cl.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := make([]protocol.ConvInfo, 0, len(projects))
	for _, pid := range projects {
		conv, err := s.store.GetConversation(pid)
		if err != nil || conv == nil {
			continue
		}
		seq, err := s.store.LatestSeq(pid)
		if err != nil {
			seq = 0
		}
		out = append(out, protocol.ConvInfo{
			ID: conv.ID, Title: conv.Title, Description: conv.Description, LatestSeq: seq,
			Status: conv.Status,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

// metadata 返回 system prompt、roster、最新 seq 与对话元数据。
// ?agent=<name> 指定调用方 agent；?for=<message_id> 为触发消息——沿触发链
// 回溯到发起用户，roster 按其权限软过滤（模型看不到无权限的 @ 目标）。
// 对话不再要求 client 绑定：未绑定对话由 client 落到本地临时目录执行。
func (s *Server) metadata(w http.ResponseWriter, r *http.Request) {
	cl := clientFrom(r)
	id := r.PathValue("id")
	agentName := r.URL.Query().Get("agent")
	forMessage := r.URL.Query().Get("for")

	conv, err := s.store.GetConversation(id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if conv == nil {
		writeErr(w, http.StatusNotFound, "会话不存在")
		return
	}

	agent, err := s.reg.AgentFor(cl.ID, agentName)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if agent == nil && agentName == "" {
		// 兼容旧 client：未指定 agent 时取该 client 的第一个 agent
		if agents, aerr := s.reg.AgentsFor(cl.ID); aerr == nil && len(agents) > 0 {
			agent = &agents[0]
		}
	}
	if agent == nil {
		writeErr(w, http.StatusBadRequest, "agent not found")
		return
	}

	// 调用方自身条目（不要求来自会话绑定 roster）。
	me := protocol.RosterEntry{
		Token:        protocol.MakeToken(agent.Name, cl.Name),
		ClientID:     cl.ID,
		ClientName:   cl.Name,
		AgentID:      agent.ID,
		AgentName:    agent.Name,
		Kind:         agent.Kind,
		Display:      assembleDisplay(agent.Display, cl.Display),
		Capabilities: agent.Capabilities,
		Online:       true, // 能来拉 metadata 说明 client 正连着
	}

	// roster 软过滤：能解析出发起用户则按其权限，否则回退到会话绑定名单。
	var roster []protocol.RosterEntry
	if originUID := s.svc.OriginUserID(forMessage); originUID != "" {
		roster, err = s.reg.PermittedRoster(originUID, s.store.UserRole(originUID))
	} else {
		roster, err = s.reg.RosterFor(id)
	}
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	found := false
	for i := range roster {
		if roster[i].ClientID == me.ClientID && roster[i].AgentName == me.AgentName {
			found = true
			break
		}
	}
	if !found {
		roster = append(roster, me)
	}

	latest, _ := s.store.LatestSeq(id)
	writeJSON(w, http.StatusOK, protocol.MetadataResponse{
		Conversation: *conv,
		SystemPrompt: BuildSystemPrompt(conv, me, cl.Display, roster),
		Roster:       roster,
		LatestSeq:    latest,
	})
}

func (s *Server) messages(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var after int64
	fmt.Sscanf(r.URL.Query().Get("after"), "%d", &after)
	msgs, err := s.store.Messages(id, after, 0)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if msgs == nil {
		msgs = []protocol.Message{}
	}
	writeJSON(w, http.StatusOK, msgs)
}

// pending 是差量补偿的服务端路由版：返回游标之后发给调用方 client 的
// mention 事件（调用方身份由 device token 反查），client 收到直接入队。
func (s *Server) pending(w http.ResponseWriter, r *http.Request) {
	cl := clientFrom(r)
	id := r.PathValue("id")
	var after int64
	fmt.Sscanf(r.URL.Query().Get("after"), "%d", &after)
	events, cursor, err := s.svc.PendingMentions(cl.ID, id, after)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, protocol.PendingResponse{Events: events, Cursor: cursor})
}

func (s *Server) postMessage(w http.ResponseWriter, r *http.Request) {
	cl := clientFrom(r)
	id := r.PathValue("id")
	var req protocol.PostMessageRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体非法")
		return
	}
	if req.AgentName == "" {
		writeErr(w, http.StatusBadRequest, "缺少 agent_name")
		return
	}
	agent, err := s.reg.AgentFor(cl.ID, req.AgentName)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if agent == nil {
		writeErr(w, http.StatusBadRequest, "该 client 没有名为 "+req.AgentName+" 的 agent")
		return
	}
	sender := &protocol.Sender{
		Kind: "agent", ClientID: cl.ID, AgentID: agent.ID,
		Token:   protocol.MakeToken(agent.Name, cl.Name),
		Display: assembleDisplay(agent.Display, cl.Display),
	}
	msg, err := s.svc.Post(id, sender, req.Body, req.TriggerMessageID)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, msg)
}

func (s *Server) notice(w http.ResponseWriter, r *http.Request) {
	var req protocol.NoticeRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体非法")
		return
	}
	msg, err := s.svc.Notice(req.ConversationID, req.Body)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, msg)
}

func (s *Server) clientStream(w http.ResponseWriter, r *http.Request) {
	cl := clientFrom(r)
	// 每 client 仅允许一条 SSE 长连接：已有活动连接则拒绝（client 会按退避重试，
	// 且 client 端单实例锁已杜绝同机多开，这里兜底同 token 跨机的情况）。
	if !s.hub.ClaimStream(cl.ID) {
		writeErr(w, http.StatusConflict, "该 client 已有活动连接，每个 client 仅允许一条连接")
		return
	}
	defer s.hub.ReleaseStream(cl.ID)

	ch, cancel := s.hub.Subscribe(cl.ID)
	defer cancel()

	s.reg.MarkOnline(cl.ID, true)
	s.broadcastClientRosters(cl.ID)
	defer func() {
		s.reg.MarkOnline(cl.ID, false)
		s.broadcastClientRosters(cl.ID)
	}()

	streamSSE(w, r, ch)
}

func (s *Server) broadcastClientRosters(clientID string) {
	projects, err := s.reg.ProjectsFor(clientID)
	if err != nil {
		return
	}
	for _, pid := range projects {
		s.svc.BroadcastRoster(pid)
	}
}

// ---------- 用户/前端 API ----------

func (s *Server) userListConversations(w http.ResponseWriter, r *http.Request) {
	convs, err := s.store.ListConversations()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := make([]protocol.ConvInfo, 0, len(convs))
	for _, c := range convs {
		seq, _ := s.store.LatestSeq(c.ID)
		out = append(out, protocol.ConvInfo{
			ID: c.ID, Title: c.Title, Description: c.Description, LatestSeq: seq,
			Status: c.Status, Metadata: c.Metadata,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) userCreateConversation(w http.ResponseWriter, r *http.Request) {
	var req protocol.CreateConversationRequest
	if err := decodeStrict(r.Body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	meta, err := ValidateConversationMetadata(req.Metadata)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	owner := ""
	if u := userFrom(r); u != nil {
		owner = u.ID
	}
	conv, err := s.store.CreateConversation(req.ID, req.Title, req.Description, req.AutoRoundLimit, owner, meta)
	if err != nil {
		var conflict *LeaseConflict
		if errors.As(err, &conflict) {
			writeErr(w, http.StatusConflict, conflict.Error())
			return
		}
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, conv)
}

// userUpdateConversationMetadata 全量替换会话 metadata（workspace 声明）：
// 仅会话 owner 或 admin 可操作（与关闭同权限）；closed 会话拒改。
// 工作区资源在 open 会话间全局唯一（工作区租约），冲突返回 409。
// 成功后广播 conversation_updated（前端徽标/设置同步）；client 无需实时响应——
// 每次执行前拉 metadata 天然读到最新值。
func (s *Server) userUpdateConversationMetadata(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	u := userFrom(r)
	var req protocol.UpdateConversationMetadataRequest
	if err := decodeStrict(r.Body, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	conv, err := s.store.GetConversation(id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if conv == nil {
		writeErr(w, http.StatusNotFound, "会话不存在")
		return
	}
	if !canCloseConversation(u, conv) {
		writeErr(w, http.StatusForbidden, "仅会话所有者或管理员可修改会话设置")
		return
	}
	if conv.Status == "closed" {
		writeErr(w, http.StatusConflict, "会话已关闭，不能再修改设置")
		return
	}
	meta, err := ValidateConversationMetadata(req.Metadata)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	conflict, err := s.store.UpdateConversationMetadata(id, meta)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if conflict != nil {
		writeErr(w, http.StatusConflict, conflict.Error())
		return
	}
	conv.Metadata = meta
	seq, _ := s.store.LatestSeq(id)
	s.hub.BroadcastUsers(protocol.Event{
		Type: protocol.EventConversationUpdated,
		Data: protocol.ConversationUpdatedEvent{Conv: protocol.ConvInfo{
			ID: conv.ID, Title: conv.Title, Description: conv.Description,
			LatestSeq: seq, Status: conv.Status, Metadata: conv.Metadata,
		}},
	})
	writeJSON(w, http.StatusOK, conv)
}

func (s *Server) userMessages(w http.ResponseWriter, r *http.Request) {
	s.messages(w, r)
}

func (s *Server) userPostMessage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Body string `json:"body"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体非法")
		return
	}
	u := userFrom(r)
	sender := &protocol.Sender{Kind: "user", UserID: u.ID, Display: u.Username}
	msg, err := s.svc.Post(id, sender, req.Body, "") // 人类消息无触发链
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, msg)
}

// canCloseConversation 判定用户能否管理会话（关闭 / 修改 metadata）：
// admin 或会话 owner。无主会话（旧数据，owner 为空）仅 admin 可操作。
func canCloseConversation(u *UserRecord, conv *protocol.Conversation) bool {
	if u == nil || conv == nil {
		return false
	}
	if u.Role == "admin" {
		return true
	}
	return conv.OwnerID != "" && conv.OwnerID == u.ID
}

// userCloseConversation 关闭会话（终态）：仅会话 owner 或 admin 可操作。
// 关闭后 server 拒收一切新消息，绑定该会话的 client 收到事件后禁用本地 project。
func (s *Server) userCloseConversation(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	u := userFrom(r)
	conv, err := s.store.GetConversation(id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if conv == nil {
		writeErr(w, http.StatusNotFound, "会话不存在")
		return
	}
	if !canCloseConversation(u, conv) {
		writeErr(w, http.StatusForbidden, "仅会话所有者或管理员可关闭会话")
		return
	}
	if conv.Status == "closed" {
		writeErr(w, http.StatusConflict, "会话已关闭")
		return
	}
	if err := s.svc.CloseConversation(id, u.Username); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	conv.Status = "closed"
	writeJSON(w, http.StatusOK, conv)
}

// userRoster 返回当前用户可 @ 的全部 agent（public ∪ 被授权；admin 全量）。
// conversation 不再绑定 client/agent，@ 列表与权限模型一致。
func (s *Server) userRoster(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	roster, err := s.reg.PermittedRoster(u.ID, u.Role)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if roster == nil {
		roster = []protocol.RosterEntry{}
	}
	writeJSON(w, http.StatusOK, roster)
}

func (s *Server) allAgents(w http.ResponseWriter, r *http.Request) {
	agents, err := s.reg.AllAgents()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if agents == nil {
		agents = []protocol.AgentView{}
	}
	writeJSON(w, http.StatusOK, agents)
}

// ---------- admin 权限管理 ----------

// adminOnly 校验当前用户为管理员。通过返回 true。
func (s *Server) adminOnly(w http.ResponseWriter, r *http.Request) bool {
	u := userFrom(r)
	if u == nil || u.Role != "admin" {
		writeErr(w, http.StatusForbidden, "仅管理员可操作")
		return false
	}
	return true
}

// adminListUsers GET /api/admin/users —— 用户列表（含角色）。
func (s *Server) adminListUsers(w http.ResponseWriter, r *http.Request) {
	if !s.adminOnly(w, r) {
		return
	}
	users, err := s.users.ListUsers()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	views := make([]protocol.UserView, 0, len(users))
	for _, u := range users {
		views = append(views, u.View())
	}
	writeJSON(w, http.StatusOK, views)
}

// adminUserGrants GET /api/admin/users/{id}/grants —— 某用户被授权的 agent。
func (s *Server) adminUserGrants(w http.ResponseWriter, r *http.Request) {
	if !s.adminOnly(w, r) {
		return
	}
	grants, err := s.reg.UserGrants(r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if grants == nil {
		grants = []protocol.AgentRef{}
	}
	writeJSON(w, http.StatusOK, grants)
}

// adminSetUserGrants PUT /api/admin/users/{id}/grants —— 全量替换用户授权。
func (s *Server) adminSetUserGrants(w http.ResponseWriter, r *http.Request) {
	if !s.adminOnly(w, r) {
		return
	}
	var req protocol.SetUserGrantsRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体非法")
		return
	}
	if err := s.reg.ReplaceUserGrants(r.PathValue("id"), req.Agents); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// adminSetAgentPublic PUT /api/admin/agents/public —— 设置 agent 的 public 标志。
func (s *Server) adminSetAgentPublic(w http.ResponseWriter, r *http.Request) {
	if !s.adminOnly(w, r) {
		return
	}
	var req protocol.SetAgentPublicRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体非法")
		return
	}
	if req.ClientID == "" || req.AgentName == "" {
		writeErr(w, http.StatusBadRequest, "缺少 client_id 或 agent_name")
		return
	}
	if err := s.reg.SetAgentPublic(req.ClientID, req.AgentName, req.IsPublic); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *Server) userStream(w http.ResponseWriter, r *http.Request) {
	ch, cancel := s.hub.Subscribe(usersChannel)
	defer cancel()
	streamSSE(w, r, ch)
}

// ---------- 工具 ----------

func streamSSE(w http.ResponseWriter, r *http.Request, ch <-chan protocol.Event) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no") // 反向代理不缓冲（设计文档 11.1）
	w.WriteHeader(http.StatusOK)
	fl, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "不支持流式响应")
		return
	}
	fl.Flush()

	ping := time.NewTicker(15 * time.Second)
	defer ping.Stop()
	for {
		select {
		case ev := <-ch:
			data, _ := json.Marshal(ev.Data)
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, data)
			fl.Flush()
		case <-ping.C:
			fmt.Fprint(w, ": ping\n\n")
			fl.Flush()
		case <-r.Context().Done():
			return
		}
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

// decodeStrict 解码请求体并拒绝未知字段（白名单语义延伸到 wire 层：
// metadata 里的未知键/拼写错误的键直接 400，而非静默丢弃）。
func decodeStrict(body io.Reader, v any) error {
	dec := json.NewDecoder(body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("请求体非法：%w", err)
	}
	return nil
}
