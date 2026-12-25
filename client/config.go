// Package client 实现 agentmesh 客户端：SSE 监听、串行队列、runner 与 agent 适配器。
package client

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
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
