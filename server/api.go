package server

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"agentmesh/protocol"
)

type ctxKey int

const ctxClient ctxKey = iota

// Server 组装 HTTP 路由与鉴权。
type Server struct {
	store      *Store
	reg        *Registry
	hub        *Hub
	svc        *Service
	adminToken string
	webDir     string
}

func NewServer(store *Store, reg *Registry, hub *Hub, svc *Service, adminToken, webDir string) *Server {
	return &Server{store: store, reg: reg, hub: hub, svc: svc, adminToken: adminToken, webDir: webDir}
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	// 管理端（创建 client / 发放 token）
	mux.HandleFunc("POST /api/admin/clients", s.adminAuth(s.createClient))
	mux.HandleFunc("GET /api/admin/clients", s.adminAuth(s.listClients))

	// client API（device token 鉴权）
	mux.HandleFunc("POST /api/clients/register", s.clientAuth(s.register))
	mux.HandleFunc("GET /api/clients/stream", s.clientAuth(s.clientStream))
	mux.HandleFunc("GET /api/conversations", s.clientAuth(s.listMyConversations))
	mux.HandleFunc("GET /api/conversations/{id}/metadata", s.clientAuth(s.metadata))
	mux.HandleFunc("GET /api/conversations/{id}/messages", s.clientAuth(s.messages))
	mux.HandleFunc("POST /api/conversations/{id}/messages", s.clientAuth(s.postMessage))
	mux.HandleFunc("POST /api/clients/notice", s.clientAuth(s.notice))

	// 用户/前端 API（admin token 鉴权；未配置时放开，仅限本地开发）
	mux.HandleFunc("GET /api/user/conversations", s.adminAuth(s.userListConversations))
	mux.HandleFunc("POST /api/user/conversations", s.adminAuth(s.userCreateConversation))
	mux.HandleFunc("GET /api/user/conversations/{id}/messages", s.adminAuth(s.userMessages))
	mux.HandleFunc("POST /api/user/conversations/{id}/messages", s.adminAuth(s.userPostMessage))
	mux.HandleFunc("GET /api/user/conversations/{id}/roster", s.adminAuth(s.userRoster))
	mux.HandleFunc("GET /api/agents", s.adminAuth(s.allAgents))
	mux.HandleFunc("GET /api/users/stream", s.adminAuth(s.userStream))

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

func (s *Server) adminAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.adminToken != "" &&
			subtle.ConstantTimeCompare([]byte(bearer(r)), []byte(s.adminToken)) != 1 {
			writeErr(w, http.StatusUnauthorized, "invalid admin token")
			return
		}
		next(w, r)
	}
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

// ---------- 管理端 ----------

func (s *Server) createClient(w http.ResponseWriter, r *http.Request) {
	var req protocol.CreateClientRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体非法")
		return
	}
	_, token, err := s.reg.Issue(req.Name, req.Display)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, protocol.InitClientResponse{Name: req.Name, Token: token})
}

func (s *Server) listClients(w http.ResponseWriter, r *http.Request) {
	clients, err := s.reg.ListClients()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	type view struct {
		ID      string `json:"id"`
		Name    string `json:"name"`
		Display string `json:"display"`
		Online  bool   `json:"online"`
	}
	out := make([]view, 0, len(clients))
	for _, c := range clients {
		out = append(out, view{ID: c.ID, Name: c.Name, Display: c.Display, Online: s.reg.IsOnline(c.ID)})
	}
	writeJSON(w, http.StatusOK, out)
}

// ---------- client API ----------

func (s *Server) register(w http.ResponseWriter, r *http.Request) {
	cl := clientFrom(r)
	var req protocol.RegisterRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体非法")
		return
	}
	if req.ClientName != cl.Name {
		writeErr(w, http.StatusBadRequest, "client_name 与注册名不一致")
		return
	}
	if err := s.reg.Register(cl.ID, req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	// 回读持久化结果，client 据此确认自己声明了哪些会话
	accepted, err := s.reg.ProjectsFor(cl.ID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, protocol.RegisterResponse{OK: true, AcceptedProjects: accepted})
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
		})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) metadata(w http.ResponseWriter, r *http.Request) {
	cl := clientFrom(r)
	id := r.PathValue("id")
	agentName := r.URL.Query().Get("agent")

	conv, err := s.store.GetConversation(id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if conv == nil {
		writeErr(w, http.StatusNotFound, "会话不存在")
		return
	}
	if !s.reg.HasProject(cl.ID, id) {
		writeErr(w, http.StatusForbidden, "该 client 未绑定此会话")
		return
	}
	roster, err := s.reg.RosterFor(id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	var me *protocol.RosterEntry
	for i := range roster {
		if roster[i].ClientID != cl.ID {
			continue
		}
		if agentName == "" || roster[i].AgentName == agentName {
			me = &roster[i]
			break
		}
	}
	if me == nil {
		writeErr(w, http.StatusBadRequest, "该 client 在此会话中没有可用 agent")
		return
	}
	latest, _ := s.store.LatestSeq(id)
	writeJSON(w, http.StatusOK, protocol.MetadataResponse{
		Conversation: *conv,
		SystemPrompt: BuildSystemPrompt(conv, *me, cl.Display, roster),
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
	msg, err := s.svc.Post(id, sender, req.Body)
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
		})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) userCreateConversation(w http.ResponseWriter, r *http.Request) {
	var req protocol.CreateConversationRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "请求体非法")
		return
	}
	conv, err := s.store.CreateConversation(req.ID, req.Title, req.Description, req.AutoRoundLimit)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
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
	sender := &protocol.Sender{Kind: "user", UserID: "admin", Display: "Human"}
	msg, err := s.svc.Post(id, sender, req.Body)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, msg)
}

func (s *Server) userRoster(w http.ResponseWriter, r *http.Request) {
	roster, err := s.reg.RosterFor(r.PathValue("id"))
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
