package server

import (
	"strings"

	"agentmesh/protocol"
)

// tokenCharset 定义 mention token 中允许出现的字符（名字允许 . 兼容 IP；: 是分隔符）。
func inTokenSet(r rune) bool {
	switch {
	case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		return true
	}
	return r == '_' || r == '.' || r == '-' || r == ':'
}

// isASCIIWordRune 用于词边界判断：仅 ASCII 字母数字和下划线算"词内"，
// 这样 "请@xxx"（CJK 前缀）能命中，而 "foo@bar.com"（邮箱）不会。
func isASCIIWordRune(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_'
}

// ExtractMentions 扫描消息体中的 @token，通过 lookup 做字典解析。
// 规则（设计文档 4.4）：
//   - @ 前必须是行首或非 ASCII 词字符（排除邮箱等）；
//   - 完整候选命中失败时，逐步去掉尾部的 . : - 再试（容忍句读粘连）；
//   - 未命中字典的 @xxx 按普通文本处理，不出现在结果中；
//   - 同一 token 去重。
func ExtractMentions(body string, lookup func(token string) *protocol.Mention) []protocol.Mention {
	runes := []rune(body)
	var out []protocol.Mention
	seen := map[string]bool{}

	for i := 0; i < len(runes); i++ {
		if runes[i] != '@' {
			continue
		}
		if i > 0 && isASCIIWordRune(runes[i-1]) {
			continue // 邮箱本地部分等，跳过
		}
		j := i + 1
		for j < len(runes) && inTokenSet(runes[j]) {
			j++
		}
		cand := string(runes[i:j])
		if len(cand) < 3 { // "@x" 太短，不成 token
			continue
		}

		m := lookup(cand)
		if m == nil {
			// 容忍尾部的 . : -（如 "…@echo:beta.."），逐步裁剪重试
			t := cand
			for {
				t = strings.TrimRight(t, ".:-")
				if t == "" {
					break
				}
				if m = lookup(t); m != nil {
					break
				}
				if strings.TrimRight(t, ".:-") == t {
					break // 无可再裁剪
				}
			}
		}
		if m != nil && !seen[m.Token] {
			seen[m.Token] = true
			out = append(out, *m)
		}
		i = j - 1 // 跳过整个候选（含被裁掉的尾部字符）
	}
	return out
}
