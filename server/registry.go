package server

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sync"

	"agentmesh/protocol"
)

type AgentRecord struct {
	ID           string
	ClientID     string
	Name         string
	Kind         string
	Display      string
	Capabilities []string
	Command      string
}

type ClientRecord struct {
	ID        string
	Name      string
	Display   string
	TokenHash string
}

// Registry 管理 client / agent / 绑定关系 / 在线状态 / token，并提供 mention 字典查询。
type Registry struct {
	db     *sql.DB
	mu     sync.RWMutex
	online map[string]bool
	byHash map[string]*ClientRecord
}

func NewRegistry(db *sql.DB) (*Registry, error) {
	r := &Registry{db: db, online: map[string]bool{}, byHash: map[string]*ClientRecord{}}
	rows, err := db.Query(`SELECT id, name, display, token_hash FROM clients`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		c := &ClientRecord{}
		if err := rows.Scan(&c.ID, &c.Name, &c.Display, &c.TokenHash); err != nil {
			return nil, err
		}
		r.byHash[c.TokenHash] = c
	}
	return r, rows.Err()
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func randomToken() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Issue 创建 client 并发放 device token（只出现一次，库里只存 hash）。
func (r *Registry) Issue(name, display string) (*ClientRecord, string, error) {
	if err := protocol.ValidateName("client_name", name); err != nil {
		return nil, "", err
	}
	token := randomToken()
	c := &ClientRecord{
		ID: newID("c"), Name: name, Display: display,
		TokenHash: hashToken(token),
	}
	_, err := r.db.Exec(
		`INSERT INTO clients (id, name, display, token_hash, created_at) VALUES (?,?,?,?,?)`,
		c.ID, c.Name, c.Display, c.TokenHash, nowRFC3339())
	if err != nil {
		return nil, "", fmt.Errorf("创建 client 失败（名字可能已存在）: %w", err)
	}
	r.mu.Lock()
	r.byHash[c.TokenHash] = c
	r.mu.Unlock()
	return c, token, nil
}

func (r *Registry) Authenticate(token string) *ClientRecord {
	if token == "" {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.byHash[hashToken(token)]
}

func (r *Registry) ListClients() ([]ClientRecord, error) {
	rows, err := r.db.Query(`SELECT id, name, display, token_hash FROM clients ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ClientRecord
	for rows.Next() {
		var c ClientRecord
		if err := rows.Scan(&c.ID, &c.Name, &c.Display, &c.TokenHash); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// Register 幂等上报：替换该 client 的 agents 与 projects。名称校验在此强制执行。
func (r *Registry) Register(clientID string, req protocol.RegisterRequest) error {
	if err := protocol.ValidateName("client_name", req.ClientName); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, a := range req.Agents {
		if err := protocol.ValidateName("agent_name", a.Name); err != nil {
			return err
		}
		if a.Kind == "" {
			return fmt.Errorf("agent %q 缺少 kind", a.Name)
		}
		if seen[a.Name] {
			return fmt.Errorf("agent_name %q 重复", a.Name)
		}
		seen[a.Name] = true
	}

	tx, err := r.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.Exec(`DELETE FROM agents WHERE client_id = ?`, clientID); err != nil {
		return err
	}
	for _, a := range req.Agents {
		caps, _ := json.Marshal(a.Capabilities)
		display := a.Display
		if display == "" {
			display = a.Name
		}
		if _, err := tx.Exec(
			`INSERT INTO agents (id, client_id, name, kind, display, capabilities, command) VALUES (?,?,?,?,?,?,?)`,
			newID("a"), clientID, a.Name, a.Kind, display, string(caps), a.Command); err != nil {
			return err
		}
	}

	if _, err := tx.Exec(`DELETE FROM client_projects WHERE client_id = ?`, clientID); err != nil {
		return err
	}
	for _, p := range req.Projects {
		if err := protocol.ValidateName("conversation id", p); err != nil {
			return err
		}
		if _, err := tx.Exec(
			`INSERT OR IGNORE INTO client_projects (client_id, conversation_id) VALUES (?,?)`,
			clientID, p); err != nil {
			return err
		}
	}
	return tx.Commit()
}

const agentCols = `id, client_id, name, kind, display, capabilities, command`

func scanAgent(row interface{ Scan(dest ...any) error }) (AgentRecord, error) {
	var (
		a        AgentRecord
		capsJSON string
	)
	err := row.Scan(&a.ID, &a.ClientID, &a.Name, &a.Kind, &a.Display, &capsJSON, &a.Command)
	if err != nil {
		return a, err
	}
	_ = json.Unmarshal([]byte(capsJSON), &a.Capabilities)
	return a, nil
}

func (r *Registry) AgentsFor(clientID string) ([]AgentRecord, error) {
	rows, err := r.db.Query(
		`SELECT `+agentCols+` FROM agents WHERE client_id = ?`, clientID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AgentRecord
	for rows.Next() {
		a, err := scanAgent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// AgentFor 查询指定 client 下的 agent；不存在时返回 (nil, nil)。
func (r *Registry) AgentFor(clientID, name string) (*AgentRecord, error) {
	row := r.db.QueryRow(
		`SELECT `+agentCols+` FROM agents WHERE client_id = ? AND name = ?`, clientID, name)
	a, err := scanAgent(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &a, nil
}

func (r *Registry) ProjectsFor(clientID string) ([]string, error) {
	rows, err := r.db.Query(`SELECT conversation_id FROM client_projects WHERE client_id = ?`, clientID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (r *Registry) HasProject(clientID, conversationID string) bool {
	var n int
	err := r.db.QueryRow(
		`SELECT COUNT(*) FROM client_projects WHERE client_id = ? AND conversation_id = ?`,
		clientID, conversationID).Scan(&n)
	return err == nil && n > 0
}

func (r *Registry) MarkOnline(clientID string, online bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if online {
		r.online[clientID] = true
	} else {
		delete(r.online, clientID)
	}
}

func (r *Registry) IsOnline(clientID string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.online[clientID]
}

// ResolveToken 是 mention 解析的字典查询：命中返回结构化 Mention，未命中返回 nil。
func (r *Registry) ResolveToken(token string) *protocol.Mention {
	agentName, clientName, ok := protocol.SplitToken(token)
	if !ok {
		return nil
	}
	var clientID string
	err := r.db.QueryRow(`SELECT id FROM clients WHERE name = ?`, clientName).Scan(&clientID)
	if err != nil {
		return nil
	}
	agent, err := r.AgentFor(clientID, agentName)
	if err != nil || agent == nil {
		return nil
	}
	return &protocol.Mention{
		Token: token, ClientID: clientID, ClientName: clientName,
		AgentID: agent.ID, AgentName: agent.Name,
	}
}

func assembleDisplay(agentDisplay, clientDisplay string) string {
	if clientDisplay == "" {
		return agentDisplay
	}
	return agentDisplay + " (" + clientDisplay + ")"
}

// RosterFor 返回会话的参与者名单：绑定了该会话的 client × 其注册的 agent，含在线状态。
func (r *Registry) RosterFor(conversationID string) ([]protocol.RosterEntry, error) {
	rows, err := r.db.Query(`
		SELECT c.id, c.name, c.display, a.id, a.name, a.kind, a.display, a.capabilities
		FROM client_projects cp
		JOIN clients c ON c.id = cp.client_id
		JOIN agents a ON a.client_id = c.id
		WHERE cp.conversation_id = ?
		ORDER BY c.name, a.name`, conversationID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []protocol.RosterEntry
	for rows.Next() {
		var (
			e                           protocol.RosterEntry
			clientDisplay, agentDisplay string
			capsJSON                    string
		)
		if err := rows.Scan(&e.ClientID, &e.ClientName, &clientDisplay, &e.AgentID,
			&e.AgentName, &e.Kind, &agentDisplay, &capsJSON); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(capsJSON), &e.Capabilities)
		e.Token = protocol.MakeToken(e.AgentName, e.ClientName)
		e.Display = assembleDisplay(agentDisplay, clientDisplay)
		e.Online = r.IsOnline(e.ClientID)
		out = append(out, e)
	}
	return out, rows.Err()
}

// AllAgents 返回全部已注册 agent（前端展示用）。
func (r *Registry) AllAgents() ([]protocol.AgentView, error) {
	rows, err := r.db.Query(`
		SELECT c.id, c.name, a.id, a.name, a.kind, a.display, a.capabilities
		FROM clients c JOIN agents a ON a.client_id = c.id
		ORDER BY c.name, a.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []protocol.AgentView
	for rows.Next() {
		var (
			v                      protocol.AgentView
			agentDisplay, capsJSON string
		)
		if err := rows.Scan(&v.ClientID, &v.ClientName, &v.AgentID, &v.AgentName, &v.Kind, &agentDisplay, &capsJSON); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(capsJSON), &v.Capabilities)
		v.Token = protocol.MakeToken(v.AgentName, v.ClientName)
		v.Display = assembleDisplay(agentDisplay, v.ClientName)
		v.Online = r.IsOnline(v.ClientID)
		out = append(out, v)
	}
	return out, rows.Err()
}
