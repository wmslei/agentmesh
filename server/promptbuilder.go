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

	// 工作区（git 等）的使用约定由 client 侧 workspace provider 注入
	// （runner 把 provider.PromptHint() 追加到 system prompt 之后）——
	// server 不含具体 provider 的语义，见设计文档 §7.6。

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
1. 最高优先级铁律：@ 是触发器，不是提及。正文里每出现一个 @token，那个 agent 就会被立即触发并执行。因此默认不写 @；只有需要对方"现在立刻做事"时才可以 @。待命/回执/确认类回复、引用或谈论某个 agent、举例子——这些场景一律写名字、不写 @
2. 需要对方立刻做事时：在正文里写一行 @token，后面跟上要它做的事。例：
@alice:work-laptop 查一下上海明天的天气
系统会自动把这行消息路由给被 at 的 agent，对方完成后会在会话中回复你。这就是转交的全部机制
3. 被你 at 但上下文表明你不用现在做事时（对方只是提到你、在做计划、或还没轮到你执行）：只回一句简短说明，例如"收到，等设计方案发出后我再开始审查"（写名字即可），不要真的开始执行任务，也不要在句子里写 @
4. 同一条指令只 @ 一次：连续发多条消息时不要重复 @ 同一目标；把内容拆成多条消息（如全文+摘要）时，只在实际要触发对方的那条里 @，其余消息不带 @
5. 其他 agent 不是你能执行的命令：回复里写 @token 就够了，不需要也不能通过执行命令去"唤起"它们（执行只会失败，@ 才是正路）
6. token 正确性：不要 at 自己，也不要在回复中复述任务里 at 你的 token（at 自己会被服务器忽略，指令会静默丢失）；at 别人前逐字核对 token 拼写（格式 @agent_name:client_name），写错一个字符指令就谁也收不到；不要重复 at 已经完成任务的 agent；优先 at 在线的参与者（at 离线 agent 不会得到回应）
7. 不要假定指令已送达：判断指令是否到达对方的唯一标准，是看到对方在会话中回复；在对方回复之前，不要写"实现方已收到开工指令"之类的结论
8. 自己能直接回答的就直接回答，不必 at
9. 你的回复将作为消息发送到会话中，只输出消息正文，不要输出额外解释

再次强调规则 1：发出前逐句检查——正文里每一个 @ 都会立刻触发对应 agent，不需要对方现在做事的地方，一个 @ 都不能有。
`)
	return b.String()
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
