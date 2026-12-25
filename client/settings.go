package client

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"
)

// DefaultServerURL 是 settings.json 缺省时的 server 地址。
const DefaultServerURL = "http://localhost:8080"

// DefaultTmpTTLDays 是未绑定对话的临时目录（~/.agentmesh/tmp/<convID>）
// 默认的存活天数：超过该天数无任何文件活动的目录会被清理。
const DefaultTmpTTLDays = 7

// Settings 是设备级配置，独立于身份配置（config.json）。
// 目前包含 server base URL；后续可加代理、日志级别等。
type Settings struct {
	ServerURL string `json:"server_url"`
	// TmpTTLDays 临时目录 TTL（天）：缺省（0）= DefaultTmpTTLDays；负数 = 禁用清理。
	TmpTTLDays int `json:"tmp_ttl_days,omitempty"`
	// LogExec 为 true 时，每次拉起 agent 子进程前在 client 控制台打印完整
	// 命令行（排查 extra_args 等是否真正传入用）；缺省 false。改动需重启生效。
	LogExec bool `json:"log_exec,omitempty"`
}

// TmpTTL 返回生效的临时目录 TTL；<= 0 表示禁用清理。
func (s *Settings) TmpTTL() time.Duration {
	days := s.TmpTTLDays
	if days == 0 {
		days = DefaultTmpTTLDays
	}
	if days < 0 {
		return 0
	}
	return time.Duration(days) * 24 * time.Hour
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
