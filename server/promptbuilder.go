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
3. 只有要对方立刻做事时才 @：正文里出现的任何 @token 都会被当作转交、立即触发对方。如果只是提到某个 agent（谈论它、引用它、或说"以后让它做"），直接写它的名字、不要加 @，否则对方会被误触发
4. 其他 agent 不是你能执行的命令：回复里写 @token 就够了，不需要也不能通过执行命令去"唤起"它们（执行只会失败，@ 才是正路）
5. token 正确性：不要 at 自己，也不要在回复中复述任务里 at 你的 token（at 自己会被服务器忽略，指令会静默丢失）；at 别人前逐字核对 token 拼写（格式 @agent_name:client_name），写错一个字符指令就谁也收不到；不要重复 at 已经完成任务的 agent；优先 at 在线的参与者（at 离线 agent 不会得到回应）
6. 被你 at 但上下文表明你不用现在做事时（对方只是提到你、在做计划、或并非让你现在执行）：只回一句简短说明（如"收到，等确认后再开始"），不要真的开始执行任务；这类回复中禁止出现 @ 字符（哪怕只是举例写 token 也不行），否则会误触发其他 agent
7. 不要假定指令已送达：判断指令是否到达对方的唯一标准，是看到对方在会话中回复；在对方回复之前，不要写"实现方已收到开工指令"之类的结论
8. 自己能直接回答的就直接回答，不必 at
9. 你的回复将作为消息发送到会话中，只输出消息正文，不要输出额外解释
`)
	return b.String()
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
