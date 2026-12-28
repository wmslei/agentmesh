// Package client 实现 agentmesh 客户端：SSE 监听、串行队列、runner 与 agent 适配器。
package client

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// ---------- 配置（~/.agentmesh/） ----------

type AgentConfig struct {
	Name         string   `json:"name"`
	Kind         string   `json:"kind"` // claude-code | copilot | codex | echo
	Display      string   `json:"display,omitempty"`
	Capabilities []string `json:"capabilities,omitempty"`
	Command      string   `json:"command,omitempty"`
	// ExtraArgs 追加在适配器默认参数之后（如 copilot 的 --allow-tool / --model）。
	ExtraArgs []string `json:"extra_args,omitempty"`
	Enabled   bool     `json:"enabled"`
}

type Project struct {
	ConversationID string   `json:"conversation_id"`
	Cwd            string   `json:"cwd"`
	Agents         []string `json:"agents,omitempty"` // 空 = 全部启用的 agent
	Enabled        bool     `json:"enabled"`
}

type Config struct {
	ClientID   string        `json:"client_id,omitempty"` // server 注册时回写的规范 ID，仅供日志/排错，不参与校验
	ClientName string        `json:"client_name"`
	Token      string        `json:"token"`
	Display    string        `json:"display,omitempty"`
	Agents     []AgentConfig `json:"agents"`
}

// Store 读写 ~/.agentmesh/ 下的 config.json、projects/*.json 与 state.json。
type Store struct{ Root string }

func DefaultStore() (*Store, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	return &Store{Root: filepath.Join(home, ".agentmesh")}, nil
}

func (s *Store) configPath() string { return filepath.Join(s.Root, "config.json") }

func (s *Store) LoadConfig() (*Config, error) {
	b, err := os.ReadFile(s.configPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil // 尚未 init
		}
		return nil, err
	}
	var cfg Config
	if err := json.Unmarshal(b, &cfg); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func (s *Store) SaveConfig(cfg *Config) error {
	if err := os.MkdirAll(s.Root, 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(cfg, "", "  ")
	return os.WriteFile(s.configPath(), b, 0o600)
}

func (s *Store) projectsDir() string { return filepath.Join(s.Root, "projects") }

func (s *Store) LoadProject(id string) (*Project, error) {
	b, err := os.ReadFile(filepath.Join(s.projectsDir(), id+".json"))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var p Project
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

func (s *Store) SaveProject(p *Project) error {
	if err := os.MkdirAll(s.projectsDir(), 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(p, "", "  ")
	return os.WriteFile(filepath.Join(s.projectsDir(), p.ConversationID+".json"), b, 0o600)
}

func (s *Store) DeleteProject(id string) error {
	err := os.Remove(filepath.Join(s.projectsDir(), id+".json"))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// TempDir 为未绑定对话返回一个本地临时工作目录（~/.agentmesh/tmp/<convID>），
// 保证存在。绑定是可选的：没配目录的对话也能跑 agent，只是没有固定工作区。
func (s *Store) TempDir(conversationID string) (string, error) {
	dir := filepath.Join(s.Root, "tmp", conversationID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return dir, nil
}

// CleanupTmp 删除 tmp/ 下超过 TTL 未活动的会话临时目录，返回被删掉的目录名。
// ttl <= 0 表示禁用清理（直接返回）。判定"活动"用目录树内最新文件的 mtime：
// 目录本身 mtime 只在增删条目时更新，agent 改写文件内容不会动它，故逐文件取最大值。
// 单个目录删除失败不阻断其余目录，只收集错误一并返回。
func (s *Store) CleanupTmp(ttl time.Duration) ([]string, error) {
	if ttl <= 0 {
		return nil, nil
	}
	tmpRoot := filepath.Join(s.Root, "tmp")
	entries, err := os.ReadDir(tmpRoot)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil // 还没产生过临时目录
		}
		return nil, err
	}
	cutoff := time.Now().Add(-ttl)
	var removed []string
	var firstErr error
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(tmpRoot, e.Name())
		latest, err := newestModTime(dir)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if latest.Before(cutoff) {
			if err := os.RemoveAll(dir); err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			removed = append(removed, e.Name())
		}
	}
	return removed, firstErr
}

// newestModTime 返回 root 目录树内（含 root 自身）最新的文件修改时间。
func newestModTime(root string) (time.Time, error) {
	var newest time.Time
	err := filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // 跳过无法 stat 的条目（如并发删除）
		}
		if info, err := d.Info(); err == nil {
			if m := info.ModTime(); m.After(newest) {
				newest = m
			}
		}
		return nil
	})
	if err != nil {
		return time.Time{}, err
	}
	return newest, nil
}

func (s *Store) ListProjects() ([]*Project, error) {
	entries, err := os.ReadDir(s.projectsDir())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []*Project
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		id := e.Name()[:len(e.Name())-len(".json")]
		p, err := s.LoadProject(id)
		if err != nil {
			return nil, err
		}
		if p != nil {
			out = append(out, p)
		}
	}
	return out, nil
}

// FindCwdOwner 返回除 exceptConvID 外、绑定了同一工作目录的首个启用项目；无冲突返回 (nil, nil)。
// 用于防止多个会话共享同一 cwd——同目录并发跑 agent 会互相干扰（设计文档 7.5）。
// 路径用 filepath.Clean 归一化比较（尾斜杠 / . / .. 视为同一目录）。
// 只检查启用的项目：禁用的项目不会执行 agent，不构成运行时冲突。
func (s *Store) FindCwdOwner(cwd string, exceptConvID string) (*Project, error) {
	projects, err := s.ListProjects()
	if err != nil {
		return nil, err
	}
	target := filepath.Clean(cwd)
	for _, p := range projects {
		if p.ConversationID == exceptConvID || !p.Enabled || p.Cwd == "" {
			continue
		}
		if filepath.Clean(p.Cwd) == target {
			return p, nil
		}
	}
	return nil, nil
}

// ---------- 状态（游标 + 去重集合） ----------

type stateFile struct {
	Cursors   map[string]int64 `json:"cursors"`
	Seen      []string         `json:"seen"`
	Processed []string         `json:"processed"`
}

// StateStore 管理每会话游标与消息去重集合，带互斥锁（多个队列 worker 并发访问），
// 每次变更即落盘。Seen/Processed 各保留最近 500 条防膨胀。
type StateStore struct {
	mu   sync.Mutex
	path string
	st   stateFile
}

func NewStateStore(path string) *StateStore {
	s := &StateStore{path: path, st: stateFile{Cursors: map[string]int64{}}}
	if b, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(b, &s.st)
	}
	if s.st.Cursors == nil {
		s.st.Cursors = map[string]int64{}
	}
	return s
}

func (s *StateStore) saveLocked() {
	b, _ := json.MarshalIndent(s.st, "", "  ")
	_ = os.MkdirAll(filepath.Dir(s.path), 0o700)
	_ = os.WriteFile(s.path, b, 0o600)
}

func capList(l []string, max int) []string {
	if len(l) > max {
		l = l[len(l)-max:]
	}
	return l
}

func (s *StateStore) Cursor(convID string) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.st.Cursors[convID]
}

func (s *StateStore) SetCursor(convID string, seq int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if seq > s.st.Cursors[convID] {
		s.st.Cursors[convID] = seq
		s.saveLocked()
	}
}

func contains(list []string, id string) bool {
	for _, x := range list {
		if x == id {
			return true
		}
	}
	return false
}

func (s *StateStore) IsSeen(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return contains(s.st.Seen, id)
}

func (s *StateStore) MarkSeen(id string) {
	if id == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !contains(s.st.Seen, id) {
		s.st.Seen = capList(append(s.st.Seen, id), 500)
		s.saveLocked()
	}
}

func (s *StateStore) IsProcessed(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return contains(s.st.Processed, id)
}

func (s *StateStore) MarkProcessed(id string) {
	if id == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !contains(s.st.Processed, id) {
		s.st.Processed = capList(append(s.st.Processed, id), 500)
		s.saveLocked()
	}
}
