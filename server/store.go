package server

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"agentmesh/protocol"

	_ "modernc.org/sqlite"
)

func newID(prefix string) string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return prefix + "_" + hex.EncodeToString(b)
}

func nowRFC3339() string { return time.Now().UTC().Format(time.RFC3339) }

// Store 是消息与会话的唯一权威：seq 生成、事务、增量查询都在这里。
type Store struct{ db *sql.DB }

func NewStore(path string) (*Store, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // SQLite 单写者，避免锁竞争
	schema := `
CREATE TABLE IF NOT EXISTS clients (
	id TEXT PRIMARY KEY, name TEXT UNIQUE NOT NULL, display TEXT NOT NULL DEFAULT '',
	token_hash TEXT UNIQUE NOT NULL, owner_user_id TEXT, created_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS agents (
	id TEXT PRIMARY KEY, client_id TEXT NOT NULL REFERENCES clients(id) ON DELETE CASCADE,
	name TEXT NOT NULL, kind TEXT NOT NULL, display TEXT NOT NULL DEFAULT '',
	capabilities TEXT NOT NULL DEFAULT '[]', command TEXT NOT NULL DEFAULT '',
	UNIQUE(client_id, name)
);
CREATE TABLE IF NOT EXISTS client_projects (
	client_id TEXT NOT NULL, conversation_id TEXT NOT NULL,
	PRIMARY KEY (client_id, conversation_id)
);
CREATE TABLE IF NOT EXISTS conversations (
	id TEXT PRIMARY KEY, title TEXT NOT NULL, description TEXT NOT NULL DEFAULT '',
	auto_round_limit INTEGER NOT NULL DEFAULT 20, owner_user_id TEXT,
	status TEXT NOT NULL DEFAULT 'open', metadata TEXT NOT NULL DEFAULT '{}', created_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS users (
	id TEXT PRIMARY KEY, username TEXT UNIQUE NOT NULL, password_hash TEXT NOT NULL,
	role TEXT NOT NULL DEFAULT 'user', created_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS sessions (
	token_hash TEXT PRIMARY KEY, user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	created_at TEXT NOT NULL, expires_at TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS messages (
	id TEXT PRIMARY KEY, conversation_id TEXT NOT NULL, seq INTEGER NOT NULL,
	sender_kind TEXT, sender_client_id TEXT, sender_agent_id TEXT, sender_user_id TEXT,
	sender_token TEXT, sender_display TEXT,
	body TEXT NOT NULL, mentions TEXT NOT NULL DEFAULT '[]', created_at TEXT NOT NULL,
	UNIQUE(conversation_id, seq)
);
-- agent 权限：public 免授权人人可 @；grants 是用户级白名单。
-- 键用 (client_id, agent_name) 而非 agent id：client 每次重启会重新注册
-- agent（id 变化），name 才是稳定标识（与 mention token 构成一致）。
CREATE TABLE IF NOT EXISTS agent_public (
	client_id TEXT NOT NULL, agent_name TEXT NOT NULL,
	PRIMARY KEY (client_id, agent_name)
);
CREATE TABLE IF NOT EXISTS agent_grants (
	user_id TEXT NOT NULL, client_id TEXT NOT NULL, agent_name TEXT NOT NULL,
	PRIMARY KEY (user_id, client_id, agent_name)
);`
	if _, err := db.Exec(schema); err != nil {
		return nil, fmt.Errorf("初始化 schema 失败: %w", err)
	}
	// 旧库升级：补齐后加的列（SQLite 不支持 ADD COLUMN IF NOT EXISTS）
	for _, m := range []struct{ table, column, ddl string }{
		{"clients", "owner_user_id", `ALTER TABLE clients ADD COLUMN owner_user_id TEXT`},
		{"conversations", "owner_user_id", `ALTER TABLE conversations ADD COLUMN owner_user_id TEXT`},
		{"conversations", "status", `ALTER TABLE conversations ADD COLUMN status TEXT NOT NULL DEFAULT 'open'`},
		{"conversations", "metadata", `ALTER TABLE conversations ADD COLUMN metadata TEXT NOT NULL DEFAULT '{}'`},
		{"messages", "trigger_message_id", `ALTER TABLE messages ADD COLUMN trigger_message_id TEXT`},
	} {
		if err := ensureColumn(db, m.table, m.column, m.ddl); err != nil {
			return nil, err
		}
	}
	return &Store{db: db}, nil
}

// ensureColumn 在列缺失时执行 ddl（迁移用）。
func ensureColumn(db *sql.DB, table, column, ddl string) error {
	rows, err := db.Query(`PRAGMA table_info(` + table + `)`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			cid         int
			name        string
			typ         string
			notnull     int
			dfltValue   any
			primary_key int
		)
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dfltValue, &primary_key); err != nil {
			return err
		}
		if name == column {
			return rows.Err()
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if _, err := db.Exec(ddl); err != nil {
		return fmt.Errorf("迁移 %s.%s 失败: %w", table, column, err)
	}
	return nil
}

func (s *Store) DB() *sql.DB { return s.db }

func (s *Store) Close() error { return s.db.Close() }

// ---------- 会话 ----------

// LeaseConflict 表示会话声明的工作区资源已被另一个 open 会话占用
// （工作区租约，设计文档 §7.5 #3/#4、§7.6）。Detail 由 provider 适配器
// 给出可读描述。调用方映射为 409。
type LeaseConflict struct {
	ConvID, ConvTitle string
	Detail            string
}

func (e *LeaseConflict) Error() string {
	return fmt.Sprintf("工作区资源 %s 已被会话 %s（%s）占用；同一仓库开多个会话请显式声明互不相同的分支，或先关闭该会话",
		e.Detail, e.ConvTitle, e.ConvID)
}

// checkWorkspaceLeaseTx 在事务内检查新 metadata 声明的工作区资源是否已被
// 其他 open 会话占用：同 provider 时交给适配器的 leaseConflict 判定。
// 存量 metadata 写入时已归一化，与入参直接比较。
func checkWorkspaceLeaseTx(tx *sql.Tx, excludeID string, meta *protocol.ConversationMetadata) (*LeaseConflict, error) {
	ws := meta.GetWorkspace()
	if ws == nil {
		return nil, nil // 无工作区 = 不占租约
	}
	p := workspaceProviders[ws.Provider]
	if p == nil {
		return nil, nil // 校验层已拒绝未知 provider，此处防御
	}
	rows, err := tx.Query(`SELECT id, title, metadata FROM conversations WHERE status = 'open'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, title, mjson string
		if err := rows.Scan(&id, &title, &mjson); err != nil {
			return nil, err
		}
		if id == excludeID {
			continue
		}
		other := parseMetadata(mjson).GetWorkspace()
		if other == nil || other.Provider != ws.Provider {
			continue
		}
		if ok, detail := p.leaseConflict(ws.Config, other.Config); ok {
			return &LeaseConflict{ConvID: id, ConvTitle: title, Detail: detail}, nil
		}
	}
	return nil, rows.Err()
}

func metadataJSON(m *protocol.ConversationMetadata) string {
	if m == nil || m.GetWorkspace() == nil {
		return "{}"
	}
	b, err := json.Marshal(m)
	if err != nil {
		return "{}"
	}
	return string(b)
}

// parseMetadata 解析存储的 metadata JSON，兼容旧扁平格式：
// 顶层 git_repo/git_branch（无 workspace 键）自动包装为
// workspace{provider:"git", config:{repo, branch}}。
func parseMetadata(s string) *protocol.ConversationMetadata {
	if s == "" {
		s = "{}"
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(s), &raw); err != nil {
		return nil
	}
	if _, has := raw["workspace"]; has {
		var m protocol.ConversationMetadata
		if err := json.Unmarshal([]byte(s), &m); err != nil {
			return nil
		}
		return &m
	}
	// 旧格式（扁平 git_*）
	var legacy map[string]string
	if err := json.Unmarshal([]byte(s), &legacy); err != nil {
		return nil
	}
	repo, branch := legacy["git_repo"], legacy["git_branch"]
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

// CreateConversation 创建会话；ownerID 为创建者用户 id（可为空，兼容旧数据）。
// metadata 已由调用方校验归一化（ValidateConversationMetadata）；
// 占工作区租约时在单事务内完成冲突检查 + 插入，冲突返回 *LeaseConflict。
func (s *Store) CreateConversation(id, title, description string, autoRoundLimit int, ownerID string, metadata *protocol.ConversationMetadata) (*protocol.Conversation, error) {
	if id == "" {
		id = newID("p")
	} else if err := protocol.ValidateName("conversation id", id); err != nil {
		return nil, err
	}
	if title == "" {
		return nil, fmt.Errorf("title 不能为空")
	}
	if autoRoundLimit <= 0 {
		autoRoundLimit = 20
	}
	conv := &protocol.Conversation{
		ID: id, Title: title, Description: description,
		AutoRoundLimit: autoRoundLimit, Status: "open", Metadata: metadata, OwnerID: ownerID, CreatedAt: nowRFC3339(),
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if conflict, err := checkWorkspaceLeaseTx(tx, "", metadata); err != nil {
		return nil, err
	} else if conflict != nil {
		return nil, conflict
	}
	_, err = tx.Exec(
		`INSERT INTO conversations (id, title, description, auto_round_limit, owner_user_id, metadata, created_at) VALUES (?,?,?,?,?,?,?)`,
		conv.ID, conv.Title, conv.Description, conv.AutoRoundLimit, nullableString(conv.OwnerID), metadataJSON(metadata), conv.CreatedAt)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return conv, nil
}

// UpdateConversationMetadata 全量替换会话 metadata（事务内先查工作区租约再写）。
// 租约冲突返回 *LeaseConflict（conflict != nil, err == nil）；
// 会话不存在返回 sql.ErrNoRows。
func (s *Store) UpdateConversationMetadata(id string, metadata *protocol.ConversationMetadata) (*LeaseConflict, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var status string
	if err := tx.QueryRow(`SELECT status FROM conversations WHERE id = ?`, id).Scan(&status); err != nil {
		return nil, err // sql.ErrNoRows 透传
	}
	if conflict, err := checkWorkspaceLeaseTx(tx, id, metadata); err != nil {
		return nil, err
	} else if conflict != nil {
		return conflict, nil
	}
	if _, err := tx.Exec(`UPDATE conversations SET metadata = ? WHERE id = ?`, metadataJSON(metadata), id); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return nil, nil
}

func nullableString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

const convCols = `c.id, c.title, c.description, c.auto_round_limit, c.status, c.owner_user_id, u.username, c.created_at, c.metadata`

func scanConversation(row interface{ Scan(dest ...any) error }) (*protocol.Conversation, error) {
	var (
		c           protocol.Conversation
		ownerID     sql.NullString
		ownerName   sql.NullString
		metadataRaw string
	)
	if err := row.Scan(&c.ID, &c.Title, &c.Description, &c.AutoRoundLimit, &c.Status, &ownerID, &ownerName, &c.CreatedAt, &metadataRaw); err != nil {
		return nil, err
	}
	c.OwnerID = ownerID.String
	c.OwnerName = ownerName.String
	c.Metadata = parseMetadata(metadataRaw)
	return &c, nil
}

func (s *Store) GetConversation(id string) (*protocol.Conversation, error) {
	row := s.db.QueryRow(
		`SELECT `+convCols+` FROM conversations c LEFT JOIN users u ON u.id = c.owner_user_id WHERE c.id = ?`, id)
	conv, err := scanConversation(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return conv, err
}

func (s *Store) ListConversations() ([]protocol.Conversation, error) {
	rows, err := s.db.Query(
		`SELECT ` + convCols + ` FROM conversations c LEFT JOIN users u ON u.id = c.owner_user_id ORDER BY c.created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []protocol.Conversation
	for rows.Next() {
		c, err := scanConversation(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *c)
	}
	return out, rows.Err()
}

// CloseConversation 把会话置为 closed（终态）。返回是否发生了状态变化：
// 会话不存在或已是 closed 时返回 false（调用方据此区分 404/409）。
func (s *Store) CloseConversation(id string) (bool, error) {
	res, err := s.db.Exec(`UPDATE conversations SET status = 'closed' WHERE id = ? AND status = 'open'`, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ---------- 消息 ----------

// AppendMessage 在单个事务内分配 seq 并落库。mentions 由调用方（service）预先解析。
// triggerMessageID 仅 agent 消息使用：触发它的上游消息 id（权限回溯用）。
func (s *Store) AppendMessage(conversationID string, sender *protocol.Sender, body string, mentions []protocol.Mention, triggerMessageID string) (*protocol.Message, error) {
	if body == "" {
		return nil, fmt.Errorf("消息体不能为空")
	}
	msg := &protocol.Message{
		ID: newID("m"), ConversationID: conversationID,
		Sender: sender, Body: body, Mentions: mentions,
		TriggerMessageID: triggerMessageID, CreatedAt: nowRFC3339(),
	}
	mentionsJSON, err := json.Marshal(mentions)
	if err != nil {
		return nil, err
	}

	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var next int64
	if err := tx.QueryRow(
		`SELECT COALESCE(MAX(seq), 0) + 1 FROM messages WHERE conversation_id = ?`, conversationID,
	).Scan(&next); err != nil {
		return nil, err
	}
	msg.Seq = next

	var sk, scid, said, suid, stoken, sdisplay any
	if sender != nil {
		sk, scid, said, suid, stoken, sdisplay = sender.Kind, sender.ClientID, sender.AgentID, sender.UserID, sender.Token, sender.Display
	}
	_, err = tx.Exec(
		`INSERT INTO messages (id, conversation_id, seq, sender_kind, sender_client_id, sender_agent_id,
		 sender_user_id, sender_token, sender_display, body, mentions, trigger_message_id, created_at)
		 VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		msg.ID, msg.ConversationID, msg.Seq, sk, scid, said, suid, stoken, sdisplay,
		msg.Body, string(mentionsJSON), nullableString(msg.TriggerMessageID), msg.CreatedAt)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return msg, nil
}

// Messages 返回 seq > after 的消息（升序），limit<=0 时默认 500，上限 1000。
func (s *Store) Messages(conversationID string, after int64, limit int) ([]protocol.Message, error) {
	if limit <= 0 {
		limit = 500
	}
	if limit > 1000 {
		limit = 1000
	}
	rows, err := s.db.Query(
		`SELECT id, conversation_id, seq, sender_kind, sender_client_id, sender_agent_id,
		        sender_user_id, sender_token, sender_display, body, mentions, trigger_message_id, created_at
		 FROM messages WHERE conversation_id = ? AND seq > ? ORDER BY seq LIMIT ?`,
		conversationID, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []protocol.Message
	for rows.Next() {
		var (
			m                                protocol.Message
			sk, scid, said, suid, stoken, sd sql.NullString
			mentionsJSON                     string
			trigger                          sql.NullString
		)
		if err := rows.Scan(&m.ID, &m.ConversationID, &m.Seq, &sk, &scid, &said,
			&suid, &stoken, &sd, &m.Body, &mentionsJSON, &trigger, &m.CreatedAt); err != nil {
			return nil, err
		}
		m.TriggerMessageID = trigger.String
		if sk.Valid && sk.String != "" {
			m.Sender = &protocol.Sender{
				Kind: sk.String, ClientID: scid.String, AgentID: said.String,
				UserID: suid.String, Token: stoken.String, Display: sd.String,
			}
		}
		_ = json.Unmarshal([]byte(mentionsJSON), &m.Mentions)
		out = append(out, m)
	}
	return out, rows.Err()
}

// MessageByID 按 id 取单条消息（权限回溯触发链用）。不存在返回 nil。
func (s *Store) MessageByID(id string) (*protocol.Message, error) {
	if id == "" {
		return nil, nil
	}
	row := s.db.QueryRow(
		`SELECT id, conversation_id, seq, sender_kind, sender_client_id, sender_agent_id,
		        sender_user_id, sender_token, sender_display, body, mentions, trigger_message_id, created_at
		 FROM messages WHERE id = ?`, id)
	var (
		m                                protocol.Message
		sk, scid, said, suid, stoken, sd sql.NullString
		mentionsJSON                     string
		trigger                          sql.NullString
	)
	err := row.Scan(&m.ID, &m.ConversationID, &m.Seq, &sk, &scid, &said,
		&suid, &stoken, &sd, &m.Body, &mentionsJSON, &trigger, &m.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	m.TriggerMessageID = trigger.String
	if sk.Valid && sk.String != "" {
		m.Sender = &protocol.Sender{
			Kind: sk.String, ClientID: scid.String, AgentID: said.String,
			UserID: suid.String, Token: stoken.String, Display: sd.String,
		}
	}
	_ = json.Unmarshal([]byte(mentionsJSON), &m.Mentions)
	return &m, nil
}

// UserRole 返回用户的角色（admin | user）。用户不存在返回空串。
func (s *Store) UserRole(userID string) string {
	var role string
	_ = s.db.QueryRow(`SELECT role FROM users WHERE id = ?`, userID).Scan(&role)
	return role
}

func (s *Store) LatestSeq(conversationID string) (int64, error) {
	var seq int64
	err := s.db.QueryRow(
		`SELECT COALESCE(MAX(seq), 0) FROM messages WHERE conversation_id = ?`, conversationID,
	).Scan(&seq)
	return seq, err
}
