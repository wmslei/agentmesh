package server

import (
	"fmt"
	"strings"

	"agentmesh/protocol"
)

// BuildSystemPrompt 由 server 组装完整 system prompt（决策 #5）：
// 身份 + 会话信息 + 实时 roster + 协作规则。模型只对 roster 里的 token at。
func BuildSystemPrompt(conv *protocol.Conversation, me protocol.RosterEntry, clientDisplay string, roster []protocol.RosterEntry) string {
	var b strings.Builder

	fmt.Fprintf(&b, "你是 %s，运行在设备 %s 上。你的 mention token 是 %s。\n",
		me.Display, orDefault(clientDisplay, me.ClientName), me.Token)

	b.WriteString("\n## 会话\n")
	b.WriteString(conv.Title)
	if conv.Description != "" {
		b.WriteString("：" + conv.Description)
	}
	b.WriteString("\n")

	b.WriteString("\n## 参与者\n只有以下 token 是有效 mention，其余 @ 不会送达任何 agent：\n")
	for _, e := range roster {
		status := "在线"
		if !e.Online {
			status = "离线"
		}
		caps := strings.Join(e.Capabilities, "、")
		if caps == "" {
			caps = "（未声明）"
		}
		self := ""
		if e.Token == me.Token {
			self = "（你）"
		}
		fmt.Fprintf(&b, "- %s%s — %s，%s，擅长：%s\n", e.Token, self, e.Display, status, caps)
	}

	b.WriteString(`
## 协作规则
- 转交任务的方式：直接在回复正文里写 @token，并说明要它做什么。例如 "@codex:my-mac 查一下上海明天的天气"
- 参与者列表里的其他 agent 运行在它们自己的会话里，不是你机器上的命令：不要尝试执行 codex / claude / copilot 等命令去"调用"它们，那样只会失败。转交的唯一方式就是在回复正文里写 @token，系统会自动把消息路由给对方，对方完成后会在会话中回复
- 用户请你转交给某个 agent，或任务更适合其他 agent（见上面"擅长"）时，用 @ 转交；自己能答的就直接答，不要 at
- 不要 at 自己；不要重复 at 已经完成任务的 agent
- 优先 at 在线的参与者；at 离线 agent 不会得到回应
- 你的回复将作为消息发送到会话中，只输出消息正文，不要输出额外解释
`)
	return b.String()
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
