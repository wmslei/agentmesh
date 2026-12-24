# agentmesh

多 Agent 协作对话平台：一个 server 管理任意设备上的 client（每台 client 承载多个本地 Agent：Claude Code、Copilot、Codex…），人类在会话里用 `@agent:client` at 某个 Agent，server 解析后路由到对应 client，client 调用本地 Agent 执行并把结果回帖到会话。

设计文档见 [agentmesh-design.md](./agentmesh-design.md)。

## 目录结构

```
protocol/       双端共享协议类型
server/         服务端：SQLite 存储、client/agent 注册表、mention 解析、SSE 路由、防循环
client/         客户端：SSE 监听、串行队列、runner、agent 适配器（claude/codex/copilot/echo）
cmd/            agentmesh-server（服务端）、agentmesh（客户端 CLI）
web/            React 18 + Vite 前端（登录/注册、会话、@ 补全、client 管理）
scripts/        dev / build-client / e2e
```

## 开发（本机无需 Go，全部走 Docker）

```bash
# 跑 go 命令（vet / test / build / fmt 等）
scripts/dev.sh vet ./...
scripts/dev.sh test ./...

# 启动 server（前端 http://localhost:8080；默认管理员 admin / admin123，
# 可用 AGENTMESH_ADMIN_USER / AGENTMESH_ADMIN_PASSWORD 环境变量覆盖）
# 数据落在 ./data 目录（与 e2e 测试的命名卷分开；e2e 通过后会自动 down -v 清理）
docker compose -f docker-compose.yml -f docker-compose.local.yml up -d server

# 前端开发（热更新，proxy /api → :8080）
cd web && npm install && npm run dev

# 端到端验证（两个 echo client + 用户体系断言；用命名卷，通过后自动清理）
scripts/e2e.sh
```

## 真实使用

```bash
# 1. 构建 client 二进制到 dist/（macOS / Linux / Windows）
scripts/build-client.sh

# 2. 在跑 Agent 的机器上初始化并启动
#    device token 由 admin 在前端「Client 管理」页创建后获得；
#    注册名/展示名由 server 端决定，init 自动回查写入本地
agentmesh init -server http://<server>:8080 -token <device_token>
agentmesh bind <conversation_id> -cwd ~/my-project
agentmesh start
```

client 本地配置在 `~/.agentmesh/`：`settings.json`（server 地址，缺省 `http://localhost:8080`，init 时写入）、`config.json`（token、agent 列表）、`projects/<会话>.json`（会话 → 本地目录绑定）、`state.json`（游标/去重状态）。

### Agent 适配器与本地 CLI

client 通过"起进程收 stdout"调用本地 CLI。`init` 时探测 claude/copilot/codex 二进制、存在才默认启用；`echo`（内置测试 agent）不默认添加：

| kind | 默认二进制 | 非交互调用 |
|---|---|---|
| claude-code | `claude` | `claude -p --output-format json`（prompt 走 stdin） |
| copilot | `copilot` | `copilot -p <prompt> -s --no-ask-user` |
| codex | `codex` | `codex exec --skip-git-repo-check -`（prompt 走 stdin；bind 绑定的目录视为已信任） |
| echo | —（内置测试 agent，永远可用） | 需 `agent add` 手动添加 |

- 手动添加/更新 agent：`agentmesh agent add <name> <kind> [-display <文本>] [-caps "a,b"] [-model <模型>]`（幂等；如 `agentmesh agent add echo echo` 添加测试 agent）；只改已有 agent 的某些字段用 `agentmesh agent update <name> [-display ...] [-caps ...] [-model ...]`（不动 kind 与启用状态）。flag 写在位置参数前后均可。
- `-caps` 写入 capabilities 声明（进系统提示词的"擅长"与前端 @ 列表，供模型判断该 at 谁）；`-model` 写入 extra_args 的 `--model`（copilot 无头模式必须显式指定模型）。
- `config.json` 中每个 agent 可配 `command`（覆盖二进制名）与 `extra_args`（追加参数，如 copilot 的 `--allow-tool='shell'`、`--model`）。
- 默认不带工具授权参数：需要 agent 实际改文件/跑命令时，自行在 `extra_args` 里授权（如 `["--allow-all"]`），避免过度放权。

## mention 协议

- 消息里写 `@agent_name:client_name`（如 `@claude:my-mac`），由 server 统一解析；未识别的 `@` 当普通文本。
- agent 不可用 / client 未绑定会话 → 会话里出现系统提示消息（无发送者）。
- Agent 执行失败 → 以该 agent 名义发 `⚠️` 消息；超时单独标注。
- 防循环：无人类介入的连续 agent 消息超过上限（默认 20）后不再路由。

## 用户与 client 管理

- 用户在前端自行注册；首次启动自动创建默认管理员（`admin` / `admin123`，生产请用 `AGENTMESH_ADMIN_PASSWORD` 修改）。
- **client 仅 admin 可创建**：admin 在「Client 管理」页创建 client，device token **只在创建时显示一次**，请妥善保存；删除 client 即吊销 token。普通用户看不到该页，也无法创建 client。
- 拿到 device token 后 `agentmesh init -server <url> -token <token>` 即可：注册名由 server 从 token 推导，init 时自动回查并写入本地配置；`start` 注册时也会自动同步。

## 已知限制

- 会话消息当前全局可见（无会话级 ACL）；client/会话已关联创建用户，私有会话为后续项（见设计文档 §10）。
- SQLite 单写者，适合小团队自部署；更大规模再换 Postgres。