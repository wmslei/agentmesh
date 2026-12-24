# agentmesh

多 Agent 协作对话平台：一个 server 管理任意设备上的 client（每台 client 承载多个本地 Agent：Claude Code、Copilot、Codex…），人类在会话里用 `@agent:client` at 某个 Agent，server 解析后路由到对应 client，client 调用本地 Agent 执行并把结果回帖到会话。

设计文档见 [agentmesh-design.md](./agentmesh-design.md)。

## 目录结构

```
protocol/       双端共享协议类型
server/         服务端：SQLite 存储、client/agent 注册表、mention 解析、SSE 路由、防循环
client/         客户端：SSE 监听、串行队列、runner、agent 适配器（claude/codex/copilot/echo）
cmd/            agentmesh-server（服务端）、agentmesh（客户端 CLI）
web/            极简前端（会话列表、消息流、@ 补全）
scripts/        dev / build-client / e2e
```

## 开发（本机无需 Go，全部走 Docker）

```bash
# 跑 go 命令（vet / test / build / fmt 等）
scripts/dev.sh vet ./...
scripts/dev.sh test ./...

# 启动 server（前端 http://localhost:8080，admin token = devtoken）
docker compose up -d server

# 端到端验证（两个 echo client + 断言回帖）
scripts/e2e.sh
```

## 真实使用

```bash
# 1. 构建 client 二进制到 dist/（macOS / Linux / Windows）
scripts/build-client.sh

# 2. 在跑 Agent 的机器上初始化并启动
agentmesh init -server http://<server>:8080 -name my-mac -admin-token <token>
agentmesh bind -cwd ~/my-project <conversation_id>
agentmesh start
```

client 本地配置在 `~/.agentmesh/`：`settings.json`（server 地址，缺省 `http://localhost:8080`，init 时写入）、`config.json`（token、agent 列表）、`projects/<会话>.json`（会话 → 本地目录绑定）、`state.json`（游标/去重状态）。

### Agent 适配器与本地 CLI

client 通过"起进程收 stdout"调用本地 CLI，`init` 时探测二进制、存在才默认启用：

| kind | 默认二进制 | 非交互调用 |
|---|---|---|
| claude-code | `claude` | `claude -p --output-format json`（prompt 走 stdin） |
| copilot | `copilot` | `copilot -p <prompt> -s --no-ask-user` |
| codex | `codex` | `codex exec -`（prompt 走 stdin） |
| echo | —（内置测试 agent） | 永远可用 |

- `config.json` 中每个 agent 可配 `command`（覆盖二进制名）与 `extra_args`（追加参数，如 copilot 的 `--allow-tool='shell'`、`--model`）。
- 默认不带工具授权参数：需要 agent 实际改文件/跑命令时，自行在 `extra_args` 里授权（如 `["--allow-all"]`），避免过度放权。

## mention 协议

- 消息里写 `@agent_name:client_name`（如 `@claude:my-mac`），由 server 统一解析；未识别的 `@` 当普通文本。
- agent 不可用 / client 未绑定会话 → 会话里出现系统提示消息（无发送者）。
- Agent 执行失败 → 以该 agent 名义发 `⚠️` 消息；超时单独标注。
- 防循环：无人类介入的连续 agent 消息超过上限（默认 20）后不再路由。

## 已知限制（v0.1）

- 前端为单文件极简版（原生 JS，零构建）：无登录用户体系（共享 admin token），消息轮询 + SSE 混合。**后续计划用 React + Vite 重写**（API/SSE 不变，见设计文档 §8/§10）。
- SQLite 单写者，适合小团队自部署；更大规模再换 Postgres。