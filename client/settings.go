package client

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
)

// DefaultServerURL 是 settings.json 缺省时的 server 地址。
const DefaultServerURL = "http://localhost:8080"

// Settings 是设备级配置，独立于身份配置（config.json）。
// 目前包含 server base URL；后续可加代理、日志级别等。
type Settings struct {
	ServerURL string `json:"server_url"`
}

func (s *Store) settingsPath() string { return filepath.Join(s.Root, "settings.json") }

// LoadSettings 读取 settings.json；不存在或损坏时返回默认值（不报错，保证 client 总能启动）。
func (s *Store) LoadSettings() (*Settings, error) {
	data, err := os.ReadFile(s.settingsPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &Settings{ServerURL: DefaultServerURL}, nil
		}
		return nil, err
	}
	var st Settings
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, err
	}
	if st.ServerURL == "" {
		st.ServerURL = DefaultServerURL
	}
	return &st, nil
}

func (s *Store) SaveSettings(st *Settings) error {
	if err := os.MkdirAll(s.Root, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(s.settingsPath(), data, 0o644)
}
