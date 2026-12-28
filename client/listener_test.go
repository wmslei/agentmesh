package client

import (
	"encoding/json"
	"testing"

	"agentmesh/protocol"
)

// TestListenerConversationClosedDisablesProject：收到 conversation_closed 事件
// 禁用本地 project（保留 cwd，幂等）；未绑定会话无副作用。
func TestListenerConversationClosedDisablesProject(t *testing.T) {
	store := &Store{Root: t.TempDir()}
	cwd := t.TempDir()
	if err := store.SaveProject(&Project{ConversationID: "p1", Cwd: cwd, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	l := &Listener{Store: store}

	payload, _ := json.Marshal(protocol.ConversationClosedEvent{ConversationID: "p1"})
	l.onEvent(protocol.EventConversationClosed, payload)

	proj, err := store.LoadProject("p1")
	if err != nil || proj == nil {
		t.Fatalf("project 应仍存在: %v", err)
	}
	if proj.Enabled {
		t.Error("project 应被禁用")
	}
	if proj.Cwd != cwd {
		t.Errorf("cwd 应保留: %q", proj.Cwd)
	}

	// 幂等：重复事件不报错、状态不变
	l.onEvent(protocol.EventConversationClosed, payload)
	proj2, _ := store.LoadProject("p1")
	if proj2 == nil || proj2.Enabled {
		t.Fatal("重复事件后状态应仍为禁用")
	}
	// 未绑定会话：不创建 project
	l.onEvent(protocol.EventConversationClosed, []byte(`{"conversation_id":"nope"}`))
	if p, err := store.LoadProject("nope"); err != nil || p != nil {
		t.Errorf("未绑定会话不应创建 project: %v %v", p, err)
	}
}