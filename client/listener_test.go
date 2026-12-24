package client

import (
	"testing"

	"agentmesh/protocol"
)

func TestMentionsThisClient(t *testing.T) {
	mac := &Listener{Cfg: &Config{
		ClientID:   "c_mac",
		ClientName: "my-mac",
		Agents:     []AgentConfig{{Name: "copilot", Enabled: true}, {Name: "claude", Enabled: true}},
	}}
	other := protocol.Mention{Token: "@copilot:my-ubuntu", ClientID: "c_ubuntu", ClientName: "my-ubuntu", AgentName: "copilot"}
	same := protocol.Mention{Token: "@claude:my-mac", ClientID: "c_mac", ClientName: "my-mac", AgentName: "claude"}

	if !mac.mentionsThisClient(same) {
		t.Fatal("指向本机的 mention 应被识别")
	}
	if mac.mentionsThisClient(other) {
		t.Fatal("发给其他客户端同名 agent 的 mention 不应被识别为本机")
	}

	// 旧配置无 client_id 时退回 client_name 比对
	legacy := &Listener{Cfg: &Config{ClientName: "my-mac", Agents: mac.Cfg.Agents}}
	if !legacy.mentionsThisClient(same) {
		t.Fatal("client_name 相同应被识别为本机")
	}
	if legacy.mentionsThisClient(other) {
		t.Fatal("client_name 不同不应被识别为本机")
	}
	if (&Listener{Cfg: &Config{}}).mentionsThisClient(same) {
		t.Fatal("无身份信息时不应认领任何 mention")
	}
}
