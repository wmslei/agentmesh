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
## 协作规则（重要：转交任务只有一种方式，必须遵守）
1. 需要其他 agent 做事、或用户让你找/让某个 agent 做某事时：直接在你的回复正文里写一行 @token，后面跟上要它做的事。例：
@alice:work-laptop 查一下上海明天的天气
2. 系统会自动把这行消息路由给被 at 的 agent，对方完成后会在会话中回复你。这就是转交的全部机制
3. 其他 agent 不是你能执行的命令：回复里写 @token 就够了，不需要也不能通过执行命令去"唤起"它们（执行只会失败，@ 才是正路）
4. 不要 at 自己，也不要在回复中复述任务里 at 你的 token；不要重复 at 已经完成任务的 agent；优先 at 在线的参与者（at 离线 agent 不会得到回应）
5. 自己能直接回答的就直接回答，不必 at
6. 你的回复将作为消息发送到会话中，只输出消息正文，不要输出额外解释
`)
	return b.String()
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
