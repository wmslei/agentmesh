package client

import (
	"context"
	"log"

	"agentmesh/protocol"
)

// workspaceProvider 是 client 侧的工作区 provider 接口。框架（runner）只
// 负责工作目录互斥与执行编排；工作区语义（执行前同步、执行后落定改动、
// 注入 system prompt 约定）由 provider 实现——框架不含具体 provider
// （如 git）的字段与逻辑，见设计文档 §7.6。
type workspaceProvider interface {
	// PromptHint 返回注入 system prompt 的工作区使用约定（runner 追加在
	// server 组装的 system prompt 之后）。
	PromptHint() string
	// PreRun 执行前准备/校验工作目录；失败 = 拒绝本次执行，
	// 错误信息直接进系统消息。
	PreRun(ctx context.Context, cwd string) error
	// PostRun 执行后落定改动（自动提交/推送等）；notices 是应发到会话的
	// 系统消息，error 仅在程序性错误时非 nil。
	PostRun(ctx context.Context, cwd string, runOK bool, agentName, triggerMsgID string) ([]string, error)
}

// newWorkspaceProvider 按会话的 workspace 声明构造 provider；
// 无声明或 provider 未知时返回 nil（server 校验层已拒绝未知 provider，
// 这里防御手改数据/版本错配，忽略并按无工作区处理）。
func newWorkspaceProvider(ws *protocol.Workspace) workspaceProvider {
	if ws == nil {
		return nil
	}
	switch ws.Provider {
	case protocol.WorkspaceGitProvider:
		return &GitSync{
			Repo:   ws.Get(protocol.GitConfigRepo),
			Branch: ws.Get(protocol.GitConfigBranch),
		}
	default:
		log.Printf("[workspace] 未知 provider %q，忽略（本次执行不做工作区同步）", ws.Provider)
		return nil
	}
}
