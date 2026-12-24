package server

import (
	"testing"

	"agentmesh/protocol"
)

func lookupKnown(tokens ...string) func(string) *protocol.Mention {
	set := map[string]bool{}
	for _, t := range tokens {
		set[t] = true
	}
	return func(token string) *protocol.Mention {
		if set[token] {
			agent, clientName, _ := protocol.SplitToken(token)
			return &protocol.Mention{Token: token, AgentName: agent, ClientName: clientName}
		}
		return nil
	}
}

func TestExtractMentionsBasic(t *testing.T) {
	l := lookupKnown("@claude:alpha", "@codex:beta")
	got := ExtractMentions("请 @claude:alpha 看看，然后让 @codex:beta 跑测试", l)
	if len(got) != 2 {
		t.Fatalf("期望 2 个 mention，得到 %d: %+v", len(got), got)
	}
	if got[0].AgentName != "claude" || got[0].ClientName != "alpha" {
		t.Errorf("got[0] = %+v", got[0])
	}
	if got[1].AgentName != "codex" || got[1].ClientName != "beta" {
		t.Errorf("got[1] = %+v", got[1])
	}
}

func TestExtractMentionsEmailExcluded(t *testing.T) {
	l := lookupKnown("@claude:alpha")
	got := ExtractMentions("联系我 foo@claude:alpha 不算，@claude:alpha 才算", l)
	// "foo@claude:alpha" 中 @ 前是 ASCII 词字符 → 不解析
	if len(got) != 1 || got[0].AgentName != "claude" {
		t.Fatalf("邮箱场景错误: %+v", got)
	}
}

func TestExtractMentionsUnknownIsPlain(t *testing.T) {
	l := lookupKnown("@claude:alpha")
	got := ExtractMentions("@nobody:here 只是普通文本", l)
	if len(got) != 0 {
		t.Fatalf("未识别 mention 应为普通文本，得到 %+v", got)
	}
}

func TestExtractMentionsTrailingPunct(t *testing.T) {
	l := lookupKnown("@claude:alpha")
	got := ExtractMentions("交给 @claude:alpha。然后 @claude:alpha: 再说", l)
	// 尾部 "。" 被裁剪命中；"@claude:alpha:" 冒号裁剪后命中（去重后 1 个）
	if len(got) != 1 || got[0].AgentName != "claude" {
		t.Fatalf("尾部标点裁剪错误: %+v", got)
	}
}

func TestExtractMentionsCJKPrefix(t *testing.T) {
	l := lookupKnown("@echo:alpha")
	got := ExtractMentions("让@echo:alpha处理一下", l)
	if len(got) != 1 {
		t.Fatalf("CJK 前缀应允许，得到 %+v", got)
	}
}

func TestExtractMentionsDedup(t *testing.T) {
	l := lookupKnown("@echo:alpha")
	got := ExtractMentions("@echo:alpha 和 @echo:alpha 再来一次", l)
	if len(got) != 1 {
		t.Fatalf("重复 mention 应去重，得到 %+v", got)
	}
}
