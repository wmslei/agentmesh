package server

import (
	"testing"

	"agentmesh/protocol"
)

func TestHubClaimStream(t *testing.T) {
	h := NewHub()

	if !h.ClaimStream("c1") {
		t.Fatal("首次 ClaimStream 应成功")
	}
	if h.ClaimStream("c1") {
		t.Fatal("已有活动连接时 ClaimStream 应失败（每 client 仅一条连接）")
	}
	// 不同 client 互不影响。
	if !h.ClaimStream("c2") {
		t.Fatal("不同 client 的 ClaimStream 应成功")
	}

	h.ReleaseStream("c1")
	if !h.ClaimStream("c1") {
		t.Fatal("释放后 ClaimStream 应再次成功")
	}

	// Release 未占用的 id 不应 panic。
	h.ReleaseStream("nonexistent")
	h.ReleaseStream("c2")
}

// ClaimStream 与 Subscribe 相互独立：claim 不占用订阅通道，release 不影响已有订阅。
func TestHubClaimStreamIndependentOfSubscribe(t *testing.T) {
	h := NewHub()
	if !h.ClaimStream("c1") {
		t.Fatal("ClaimStream 应成功")
	}
	ch, cancel := h.Subscribe("c1")
	if ch == nil {
		t.Fatal("Subscribe 应返回通道")
	}
	// claim 状态下 Subscribe 仍可用（clientStream 是先 claim 再 subscribe）。
	h.Push("c1", protocol.Event{Type: "test", Data: "x"})
	select {
	case <-ch:
	default:
		t.Fatal("Push 应能投递到已订阅通道")
	}
	cancel()
	h.ReleaseStream("c1")
}