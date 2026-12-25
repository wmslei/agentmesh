package server

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"agentmesh/protocol"
)

const (
	sessionTTL       = 30 * 24 * time.Hour
	pbkdf2Iterations = 120_000
	minPasswordLen   = 6
)

// UserRecord 是一个登录用户的持久化形态（不含密码）。
type UserRecord struct {
	ID       string
	Username string
	Role     string // admin | user
}

func (u *UserRecord) View() protocol.UserView {
	return protocol.UserView{ID: u.ID, Username: u.Username, Role: u.Role}
}

// UserManager 管理用户账号与登录会话。
// 密码用 PBKDF2-SHA256 哈希；会话 token 只存 hash，30 天过期。
type UserManager struct{ db *sql.DB }

func NewUserManager(db *sql.DB) *UserManager { return &UserManager{db: db} }

// EnsureDefaultAdmin 保证库里至少有一个 admin 账号：
// 没有时用 adminUser/adminPassword 创建（来自环境变量，默认 admin/admin）。
func (m *UserManager) EnsureDefaultAdmin(adminUser, adminPassword string) (*UserRecord, error) {
	var n int
	if err := m.db.QueryRow(`SELECT COUNT(*) FROM users WHERE role = 'admin'`).Scan(&n); err != nil {
		return nil, err
	}
	if n > 0 {
		var u UserRecord
		err := m.db.QueryRow(
			`SELECT id, username, role FROM users WHERE role = 'admin' ORDER BY created_at LIMIT 1`,
		).Scan(&u.ID, &u.Username, &u.Role)
		return &u, err
	}
	return m.createUser(adminUser, adminPassword, "admin")
}

func validUsername(s string) error {
	if len(s) < 2 || len(s) > 32 {
		return fmt.Errorf("用户名长度需在 2-32 之间")
	}
	for _, r := range s {
		ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') || r == '_' || r == '-'
		if !ok {
			return fmt.Errorf("用户名 %q 非法：只允许字母、数字、_ 和 -", s)
		}
	}
	return nil
}

func hashPassword(password string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key, err := pbkdf2.Key(sha256.New, password, salt, pbkdf2Iterations, 32)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("pbkdf2_sha256$%d$%s$%s", pbkdf2Iterations,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(key)), nil
}

func verifyPassword(password, encoded string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2_sha256" {
		return false
	}
	iters, err := strconv.Atoi(parts[1])
	if err != nil || iters <= 0 {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[2])
	if err != nil {
		return false
	}
	want, err := base64.RawStdEncoding.DecodeString(parts[3])
	if err != nil {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, password, salt, iters, len(want))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(got, want) == 1
}

func (m *UserManager) createUser(username, password, role string) (*UserRecord, error) {
	if err := validUsername(username); err != nil {
		return nil, err
	}
	if len(password) < minPasswordLen {
		return nil, fmt.Errorf("密码长度不能少于 %d 位", minPasswordLen)
	}
	hash, err := hashPassword(password)
	if err != nil {
		return nil, err
	}
	u := &UserRecord{ID: newID("u"), Username: username, Role: role}
	_, err = m.db.Exec(
		`INSERT INTO users (id, username, password_hash, role, created_at) VALUES (?,?,?,?,?)`,
		u.ID, u.Username, hash, role, nowRFC3339())
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return nil, fmt.Errorf("用户名已存在")
		}
		return nil, err
	}
	return u, nil
}

// ListUsers 返回全部用户（admin 权限管理页用）。
func (m *UserManager) ListUsers() ([]*UserRecord, error) {
	rows, err := m.db.Query(`SELECT id, username, role FROM users ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*UserRecord
	for rows.Next() {
		u := &UserRecord{}
		if err := rows.Scan(&u.ID, &u.Username, &u.Role); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// Register 注册普通用户并直接发放登录会话。
func (m *UserManager) Register(username, password string) (*UserRecord, string, error) {
	u, err := m.createUser(username, password, "user")
	if err != nil {
		return nil, "", err
	}
	token, err := m.newSession(u.ID)
	if err != nil {
		return nil, "", err
	}
	return u, token, nil
}

// Login 校验用户名密码并发放登录会话。
func (m *UserManager) Login(username, password string) (*UserRecord, string, error) {
	var (
		u    UserRecord
		hash string
	)
	err := m.db.QueryRow(
		`SELECT id, username, password_hash, role FROM users WHERE username = ?`, username,
	).Scan(&u.ID, &u.Username, &hash, &u.Role)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", fmt.Errorf("用户名或密码错误")
	}
	if err != nil {
		return nil, "", err
	}
	if !verifyPassword(password, hash) {
		return nil, "", fmt.Errorf("用户名或密码错误")
	}
	token, err := m.newSession(u.ID)
	if err != nil {
		return nil, "", err
	}
	return &u, token, nil
}

func (m *UserManager) newSession(userID string) (string, error) {
	_, _ = m.db.Exec(`DELETE FROM sessions WHERE expires_at < ?`, nowRFC3339())
	token := randomToken()
	expires := time.Now().Add(sessionTTL).UTC().Format(time.RFC3339)
	_, err := m.db.Exec(
		`INSERT INTO sessions (token_hash, user_id, created_at, expires_at) VALUES (?,?,?,?)`,
		hashToken(token), userID, nowRFC3339(), expires)
	if err != nil {
		return "", err
	}
	return token, nil
}

// Authenticate 用会话 token 换用户；无效或过期返回 nil。
func (m *UserManager) Authenticate(token string) *UserRecord {
	if token == "" {
		return nil
	}
	var (
		u       UserRecord
		expires string
	)
	err := m.db.QueryRow(`
		SELECT u.id, u.username, u.role, s.expires_at
		FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.token_hash = ?`, hashToken(token),
	).Scan(&u.ID, &u.Username, &u.Role, &expires)
	if err != nil {
		return nil
	}
	if t, err := time.Parse(time.RFC3339, expires); err == nil && time.Now().After(t) {
		return nil
	}
	return &u
}

// Logout 使一个会话立即失效。
func (m *UserManager) Logout(token string) error {
	_, err := m.db.Exec(`DELETE FROM sessions WHERE token_hash = ?`, hashToken(token))
	return err
}
