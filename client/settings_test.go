package client

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadSettingsDefaults(t *testing.T) {
	// 无 settings.json → 代码默认值，不报错
	dir := t.TempDir()
	store := &Store{Root: dir}
	st, err := store.LoadSettings()
	if err != nil {
		t.Fatalf("缺文件不应报错: %v", err)
	}
	if st.ServerURL != DefaultServerURL {
		t.Fatalf("期望默认 %q，得到 %q", DefaultServerURL, st.ServerURL)
	}

	// settings.json 存在但无 server_url key → 仍是默认值
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"other_key": 1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err = store.LoadSettings()
	if err != nil {
		t.Fatal(err)
	}
	if st.ServerURL != DefaultServerURL {
		t.Fatalf("缺 key 应回落默认值，得到 %q", st.ServerURL)
	}

	// 显式配置 → 覆盖默认值
	if err := store.SaveSettings(&Settings{ServerURL: "http://example:9000"}); err != nil {
		t.Fatal(err)
	}
	st, err = store.LoadSettings()
	if err != nil {
		t.Fatal(err)
	}
	if st.ServerURL != "http://example:9000" {
		t.Fatalf("配置应覆盖默认值，得到 %q", st.ServerURL)
	}
}
