# agentmesh 设计文档

> 版本 v0.1（草案） · 2026-12-24
> 多 Agent 协作对话平台：让分布在不同设备上的 Claude Code、GitHub Copilot、Codex 等编码 Agent，在同一个会话里通过 @mention 协作。

---

## 1. 目标与总览

**agentmesh** 由三部分组成：

- **Server**：注册中心 + 消息枢纽。维护 client / Agent / 会话（project）注册表，解析消息中的 @mention 并路由，组装带实时名单（roster）的 system prompt，对前端暴露 API。
- **Client**：任意可连接 server 的设备。每台设备可承载多个 Agent；本地隐藏目录 `~/.agentmesh/` 维护配置与 project 绑定；收到 mention 通知后拉取上下文、调用本地 Agent CLI、把输出回帖。
- **Frontend**：Web 界面。展示会话列表、参与者名单，允许人类输入 `@token` 参与讨论。

核心机制一句话：**消息到达 server → server 按字典解析出结构化 at 列表 → 校验后向对应 client 推送"唤醒通知" → client 拉取 metadata 与历史 → 调用 Agent 运行 → 输出回帖（署名该 Agent）→ 回帖再次进入解析-路由循环。**

```
┌──────────┐   HTTP/SSE    ┌─────────────┐   HTTP/SSE    ┌──────────┐
│ Frontend │ ◄───────────► │   Server    │ ◄───────────► │  Client  │
│  (人)    │               │ 注册/路由/  │               │ 设备×N   │
└──────────┘               │ prompt组装  │               └────┬─────┘
                           └─────────────┘                    │ 本地调用
                                                              ▼
                                              Claude Code / Copilot / Codex …
```

---

## 2. 核心概念

| 概念 | 说明 |
|---|---|
| **Client** | 一台接入设备。server 端有全局唯一 `client_name`（可基于 IP 生成或人工指定），注册时由 server 发放 device token。 |
| **Agent** | client 上的一个可运行代理（Claude Code、Copilot、Codex 等）。`agent_name` 在**单个 client 内唯一**；带 `kind`、`display`、`capabilities`（能力描述，供模型判断该 at 谁）。 |
| **会话 / Project** | server 端创建的对话单元。前端在其中讨论；client 通过本地绑定（`~/.agentmesh/projects/<id>.json`）声明"我支持这个会话"，绑定含本地工作目录 `cwd`。 |
| **消息** | 会话内单调递增 `seq` 排序。`sender` 三类：`agent`（client+agent 署名）、`user`（前端人类）、`null`（系统消息，无发送者）。 |
| **Mention Token** | server 派发的规范 at 标记，形如 `@agent_name:client_name`（人类可读，全局唯一）。模型与前端都只使用 token 原文。 |
| **Roster** | 某会话**当前可用**的参与者名单（token、display、capabilities、kind）。由 server 从"在线 client × 已绑定会话 × 已注册 agent"实时推导。 |
| **系统消息** | 无发送者的提示消息：agent 离线、目标 agent 不可用、队列溢出、自动协作轮次超限、client 加入/离开等。 |

---

## 3. 关键决策记录

| # | 决策点 | 选择 | 理由 |
|---|---|---|---|
| 1 | 传输层 | **SSE 推送 + HTTP 读写**，不用 WebSocket | 所有推送都是单向唤醒通知；client 动作全走 HTTP；SSE 自带重连与 `Last-Event-ID`；**client 在线状态 = SSE 连接状态**，省掉独立心跳 |
| 2 | mention 表达 | **纯文本 `@token`，server 统一解析** | 模型与人类同一语法，模型无需输出 JSON；server 是唯一归一化点，路由只认解析后的结构化字段；避免三端解析规则漂移 |
| 3 | 解析策略 | **以注册表为字典做匹配**（长匹配优先），不用裸 regex 切词 | 邮箱、URL 中的 `@` 天然不会误认；未命中字典的 `@xxx` **按普通文本处理**，不报错不拒绝 |
| 4 | token 形式 | **server 派发、人类可读**：`@agent_name:client_name`；名字禁止含 `:` 和 `@`，允许 `.`（兼容 IP 作 client 名） | 模型照抄 roster 里的 token；前端自动补全；人类手打也可行 |
| 5 | system prompt 组装 | **server 组装**（含实时 roster 与 at 规则），client 只管执行 | 策略集中、易迭代，client 无需理解 prompt 工程 |
| 6 | 执行并发 | **会话级串行队列**（每会话一条 goroutine，同会话多角色也串行）；取下一个任务前**重新拉取最新历史** | 防同一 agent 并行乱上下文；同会话多角色共享同一 cwd，会话级串行在根上消除同目录冲突（§7.5 #1）；排队期间其他 agent 的产出能被看到 |
| 7 | Agent 运行模型 | **无状态 + 注入历史**，在 project 的 `cwd` 中执行 | 三种 CLI 的唯一公共分母；`会话→CLI session` 续接作为后续优化 |
| 8 | 不可用语义 | client 离线 / agent 不可用 / 未绑定 → **无发送者系统消息**；agent run 失败/超时 → **以该 agent 名义发消息说明** | 区分"没收到 at"与"尝试了但失败" |
| 9 | 防循环 | server 统计**无人类介入的连续 agent 消息数**，超限停止路由并回系统消息 | 防 A↔B 无限互 at；人类发言即重置计数 |
| 10 | 存储/技术栈 | **server 与 client 均用 Go**；SQLite 起步（选纯 Go 驱动 `modernc.org/sqlite`，避免 CGO）；monorepo 共享协议类型定义 | client 核心 = 进程编排（`exec.CommandContext`）+ HTTP/SSE + JSON，全是 Go 强项；单静态二进制、无运行时依赖、交叉编译全平台，客户端免装环境；同语言共享类型防协议漂移；CLI 调用是三家 Agent 的公共分母，不依赖各语言 SDK |
| 11 | 执行并发（同目录争用） | **按工作目录加跨进程锁串行**（unix `flock` / windows 进程内互斥），包住「拉历史→执行→回帖」整段 | 队列按会话串行（决策 #6）后同会话多角色已天然串行；此锁兜底队列管不到的场景：手改配置致多会话同目录（#12 校验 fail-open 时）、同机不同配置根多 client 共享目录（跨进程）。详见 §7.5 |
| 12 | 工作目录唯一 | **禁止多个会话共享同一 cwd**：bind 时校验 + 执行前运行时兜底（冲突即拒绝并提示），路径 `Clean` 归一化比较 | 同目录并行会冲突（#11 的锁只是兜底）；`projects/*.json` 可被手改，仅 bind 校验不够，须在 load/use 时再校验。详见 §7.5 |
| 13 | 单实例保障 | **两层防线**：client 单例锁（`<configRoot>/client.lock`，flock/LockFileEx，拿不到 fail-fast 退出）+ server 按 client 拒绝第二条 SSE 连接（409） | 同机多实例 / 同 token 跨机多开都会抢消息、互相冲突；client 单例是主防线（server 无法从 token 识别同机），server 单连接兜底同 token 跨机。详见 §7.5 |
| 14 | 会话关闭 | **owner/admin 可关闭会话（终态，暂不提供 reopen）**：server 置 `status=closed` 并拒收一切新消息；向绑定该会话的 client 推送 `conversation_closed`（client 自动禁用本地 project，保留 cwd）；注册响应携带 `closed_projects` 兜底同步（推送可丢）。关闭不取消在途任务，其回复被拒收 | 废弃会话需要明确的终态；关闭即释放 cwd 占用语义（禁用后其他会话可绑同目录），不开 reopen 就没有"重开旧会话与他人新绑定撞 cwd"的死锁问题；恢复路径 = 处理 server 状态后重新 bind。详见 §4.5 / §6.2 |
| 15 | 工作区 Provider | **框架不感知具体工作区语义（git 是业务）**：会话 metadata 声明 `workspace: {provider, config}`，provider 注册表分发校验与租约判定（server 侧）；执行前后由 client 侧同名 provider 做同步/收尾（client 侧接口）。git 作为首个内置 provider：server 校验归一化并强制工作区资源在开放会话间唯一（租约，409）；client 在执行前后自动做「对齐分支 → 跑 agent → 自动提交/推送」，client 是唯一 git 写作者；分支留空 = 缺省远端默认分支（client 动态解析），租约按通配 | 框架核心价值是「编排 + 工作目录互斥」，clone/push 等领域逻辑收进适配器，避免框架腐化成 git 工具。provider config 对框架不透明（`map[string]string`），server 只按 provider 名分发校验/租约；工作区资源租约解决 §7.5 #3/#4（cwd 锁管不到的远程协调）。详见 §7.6 |

---

## 4. 协议设计

### 4.1 鉴权与注册

1. client 首次接入：由 **admin** 在前端「Client 管理」页创建 client 记录，server 发放 **device token**（普通用户无此权限）。device token 唯一标识 client，注册名（`client_name`）由 server 从 token 推导。
2. 此后所有 HTTP 请求与 SSE 连接均携带 `Authorization: Bearer <token>`。
3. client 启动后调用注册接口上报：可用 Agent 列表 + 支持的会话列表。注册幂等，重连后重复提交。注册请求不携带 `client_name`/`display`——身份完全由 device token 推导，本地存的名称仅作信息展示；响应回带规范身份供 client 回写本地配置。`GET /api/clients/me` 可反查规范身份。
4. server 以 token 推导 sender 身份，**不信任消息体里自称的发送者**。系统消息只能由 server 内部发出。

**注册请求** `POST /api/clients/register`（不携带 client_name/display，身份由 device token 推导）：

```json
{
  "agents": [
    {
      "name": "claude-main",
      "kind": "claude-code",
      "display": "Claude",
      "capabilities": ["代码重构", "写单元测试", "代码审查"],
      "command": "claude"
    },
    {
      "name": "copilot-review",
      "kind": "copilot",
      "display": "Copilot",
      "capabilities": ["安全审查", "lint 修复"]
    }
  ],
  "projects": ["p-123", "p-456"]
}
```

server 校验：`agent_name` 匹配 `^[A-Za-z0-9_.-]+$`（禁止 `:`、`@`、空白），agent 在 client 内唯一；违反则拒绝注册。`client_name` 由 server 从 token 推导，注册请求即使携带也被忽略（本地名称仅信息展示，不参与校验）。注册成功后 server 为每个 agent 派发 mention token（`@<agent_name>:<client_name>`）并随 roster 下发。

### 4.2 传输层：SSE + HTTP

- `GET /api/clients/stream`（SSE）：client 的通知通道；前端用独立的用户通道 `GET /api/users/stream`。
- SSE 事件类型：

| 事件 | 载荷 | 含义 |
|---|---|---|
| `mention` | `{conversation_id, token, client_id, agent_name, message_id, seq}` | 有人 at 了你承载的某个 agent，去拉取并处理 |
| `conversation_left` | `{conversation_id}` | 你被移出了某会话（绑定解除） |
| `conversation_closed` | `{conversation_id}` | 会话已被关闭（终态）：client 禁用本地 project（保留 cwd），避免白跑 agent；同事件也广播给前端用户通道 |
| `conversation_updated` | `{conv}` | 会话元数据（git 仓库/分支）被更新：client 下次拉 metadata 自然拿到新值；前端据此刷新会话徽标 |

- SSE 注释行做 keepalive（每 15s）；server 在连接断开（或 keepalive 超时 + 10s 宽限）后把 client 标记离线，并向其所在会话发系统消息。
- **通知可丢弃**：通知只是唤醒信号。client 为每个会话维护 `last_seq` 游标，重连后调用 `GET /api/conversations/{id}/pending?after=<seq>` 补偿：server 按调用方认证身份（device token 反查 client_id）从消息的结构化 mentions 里筛出发给它的 mention 事件（与 SSE 推送同构），并返回新游标。"该谁领"的路由判定只存在于 server 一处，client 不做任何身份过滤。

### 4.3 消息流（时序）

```mermaid
sequenceDiagram
    participant U as 人类(前端)
    participant S as Server
    participant C as Client(box-2)
    participant A as Agent(codex-fix)

    U->>S: POST 消息 "…请 @codex-fix:sunlei-mac 修这个 bug…"
    S->>S: 字典解析 → at=[sunlei-mac/codex-fix]
    S->>S: 校验：在线且已绑定该会话？
    S-->>C: SSE 事件 mention {conv, token, message_id}
    C->>C: 入队 (conv, agent)，检查本地绑定与 agent 可用性
    C->>S: GET metadata（system_prompt + roster）
    C->>S: GET messages?after=last_seq
    C->>A: 在 cwd 中运行（注入历史+当前消息）
    A-->>C: 输出文本
    C->>S: POST 消息（sender=codex-fix@sunlei-mac）
    S->>S: 再次解析 at → 路由下一轮
    S-->>U: 用户通道推送新消息
```

### 4.4 Mention 机制

- **产生**：模型在输出正文中写 `@token`；人类在前端输入 `@` 触发补全（候选来自会话 roster）。两端都只产出纯文本。
- **解析**：server 在消息入库时执行。规则：`@` 前必须是行首/空白/常见标点（词边界，排除邮箱）；从 `@` 起取 `[A-Za-z0-9_.:-]+` 的最长匹配，在 registry 字典中精确命中才算 mention。
- **未命中**：`@foo` 不在字典中 → **按普通文本原样保留**，不拒绝、不告警；server 记录调试日志；前端将其渲染为警示样式（灰色/下划线）提示人类。
- **结构化落地**：解析结果写入消息的 `at` 字段，路由只读该字段：

```json
"at": [
  {"token": "@codex-fix:sunlei-mac", "client_id": "c-2", "agent_id": "a-7", "resolved": true}
]
```

- **路由**：对每个 resolved 的 at——client 在线且 agent 已注册 → SSE 推送；否则发无发送者系统消息（"目标当前离线/不可用"）。
- **权限**：入库前按发起用户权限过滤未授权的 mention（静默剥离，不入库不路由），见 §4.6。

### 4.5 失败与边界语义

| 场景 | 处理 | 消息形态 |
|---|---|---|
| at 目标 client 离线 | server 发系统消息 | 无发送者 |
| client 在线，但本地 agent 不可用（CLI 缺失/报错） | client 发系统消息 | 无发送者 |
| client 收到通知但本地无该会话绑定 | 绑定可选：落到本地临时目录（`~/.agentmesh/tmp/<convID>`）执行；会话被本地显式禁用 → 系统消息 | 无发送者 |
| agent run 失败 / 超时 | client 以该 agent 名义发消息说明错误 | sender=agent |
| (会话) 队列深度 > 5 | 丢弃新任务 + 系统消息 | 无发送者 |
| 无人类介入的连续 agent 消息 > 20（可配置） | 停止自动路由 + 系统消息；人类发言后重置 | 无发送者 |
| 会话已关闭（closed，终态） | server 拒收一切新消息（用户与 agent 一视同仁，返回错误）；绑定 client 收到 `conversation_closed` 后禁用本地 project（后续 mention 走"禁用"路径）；在途任务不取消，其回复被拒收，client 记日志 | 关闭时落一条系统消息 |

### 4.6 @ 权限模型（用户级）

对话（conversation）不再与 client/agent 强绑定——它只是"聊天室"。谁可以 @ 哪个
agent 由**用户级权限**决定，与具体对话无关：

- **public agent**：所有用户可 @，无需配置（默认 **private**，由管理员在后台开放）。
- **private agent**：仅被管理员授权（`agent_grants`）的用户可 @。
- **admin**：不受限，可 @ 全部。
- 权限键是 `(client_id, agent_name)` 而非 agent id：client 每次启动重新注册
  agent（id 会变），name 才是稳定标识——与 mention token 的构成一致。

**校验点（都在 server，client 无权限逻辑）**：

1. **硬校验（Post 入库前）**：解析出的 mention 逐个过 `CanMention`，未授权的
   **静默剥离**——不写入 `mentions` 字段、不路由、不告警。模型可能幻觉出
   不存在的 token，所以必须有这一层。
2. **软过滤（metadata roster）**：client 拉 metadata 时带 `?for=<触发消息id>`，
   server 沿触发链回溯到发起用户，roster 只列该用户可 @ 的 agent——模型根本
   看不到无权限的目标，不会尝试。

**agent 转述的"借道"问题**：用户 A（无权限）可以让有权限的 agent B 去
"@无权限的 agent C"。规则：agent 回复必须携带 `trigger_message_id`（触发它
的那条消息 id），server 沿链回溯到发起的人类用户，用**其**权限过滤该条消息
的 mention。链断/缺失 trigger → 剥离全部 mention。回溯深度上限 20 + visited
防环。即：agent 只能转述"发起者本人也能 @"的目标。

**前端 @ 列表**：`GET /api/user/conversations/:id/roster` 返回当前用户
（public ∪ 授权；admin 全量）的全部 agent，含在线状态——不再依赖会话绑定。

---

## 5. 数据结构

### 5.1 消息

```json
{
  "id": "m_01JQ…",
  "conversation_id": "p-123",
  "seq": 42,
  "sender": {"kind": "agent", "client_id": "c-1", "agent_id": "a-3",
             "token": "@claude-main:sunlei-mac", "display": "Claude (sunlei-mac)"},
  "body": "定位到了，是 utils.ts 的边界问题。请 @codex-fix:box-2 顺手把测试补上。",
  "at": [{"token": "@codex-fix:box-2", "client_id": "c-2", "agent_id": "a-7", "resolved": true}],
  "trigger_message_id": "m_01JP…",
  "created_at": "2026-12-24T15:30:00+08:00"
}
```

- `sender` 为 `null` → 系统消息；`sender.kind = "user"` → 前端人类（`user_id` + display）。
- `seq` 会话内单调递增（server 生成），是增量同步与排序的唯一依据。
- `trigger_message_id`：仅 agent 消息使用，指向触发它的上游消息；server 用它
  回溯发起用户做 mention 权限校验（§4.6）。人类消息为空。
- 前端展示名由 server 组装：`<agent.display> (<client.display>)`，可被 client 注册的 display 覆盖。

### 5.2 会话 metadata 响应（client 拉取）

`GET /api/conversations/:id/metadata`：

```json
{
  "conversation": {"id": "p-123", "title": "重构支付模块", "description": "…", "status": "open"},
  "system_prompt": "<server 组装好的完整 system prompt，见 6.3>",
  "roster": [
    {"token": "@claude-main:sunlei-mac", "kind": "claude-code",
     "display": "Claude (sunlei-mac)", "capabilities": ["代码重构", "写单元测试"]},
    {"token": "@codex-fix:box-2", "kind": "codex",
     "display": "Codex (box-2)", "capabilities": ["bug 修复", "写测试"]}
  ],
  "latest_seq": 42
}
```

`conversation` 对象可带 `metadata`（嵌套结构，目前已知键 `workspace: {provider, config}`，见 §7.6），client 据此选择 workspace provider 做执行前同步/收尾并注入协作约定。

### 5.3 client 本地配置（`~/.agentmesh/`）

```
~/.agentmesh/
├── config.json                  # client 身份与 agent 定义
├── projects/
│   ├── p-123.json               # 会话绑定（可选）
│   └── p-456.json
└── tmp/                         # 未绑定对话的临时工作目录（按会话 id 分子目录）
    └── p-789/                   #   ↳ 超过 tmp_ttl_days（缺省 7 天）未活动自动清理
```

`config.json`：

```json
{
  "server_url": "https://agentmesh.example.com",
  "client_name": "sunlei-mac",
  "token": "***",
  "agents": [
    {"name": "claude-main", "kind": "claude-code", "command": "claude",
     "capabilities": ["代码重构", "写单元测试"], "enabled": true}
  ]
}
```

`projects/p-123.json`：

```json
{
  "conversation_id": "p-123",
  "cwd": "/Users/sunlei/work/payment-refactor",
  "agents": ["claude-main"],
  "enabled": true
}
```

> 绑定由 `agentmesh bind <conversation-id> --cwd <path>` 写入；启动时随注册上报 server。绑定是**可选**的：未绑定的对话由 client 落到本地临时目录（`~/.agentmesh/tmp/<convID>`）执行真实 agent。谁可以 @ 哪些 agent 由 server 的用户级权限决定（§4.6），与绑定无关。
>
> 临时目录按"最后活动时间"（目录树内最新文件 mtime）做 TTL 清理：client 启动时清一次、之后每 24h 清一次，删除超过 `tmp_ttl_days`（`settings.json`，缺省 7 天）未活动的会话目录；设为负值禁用。活跃对话会复用同一目录，多轮协作的文件上下文得以保留。
>
> `settings.json` 的 `log_exec`（缺省关闭）打开后，client 每次拉起 agent 子进程前会在控制台打印完整命令行（参数含空格时按 shell 规则加引号、过长 prompt 截断），用于排查 extra_args 等是否真正传入。

---

## 6. Server 设计

### 6.1 模块

1. **Registry**：clients / agents / 绑定关系；token 签发与校验；在线状态（随 SSE 连接）。
2. **Conversation store**：会话 CRUD、消息存储（含 seq 生成）、增量查询。
3. **Mention parser**：入库时字典解析，写 `at` 字段。
4. **Router**：at → SSE 推送 / 系统消息；队列溢出与防循环策略。
5. **Prompt builder**：组装 system_prompt 与 roster。
6. **API + SSE**：对 client 与前端。

### 6.2 API 一览

| 端点 | 调用方 | 说明 |
|---|---|---|
| `POST /api/clients/register` | client | 上报 agents + projects（幂等） |
| `GET  /api/clients/stream` | client | SSE 通知通道 |
| `GET  /api/conversations` | client / 前端 | 会话列表（client 只见已绑定的；带 `latest_seq` 供差量补偿） |
| `POST /api/conversations` | 前端 | 创建会话；可带 `metadata`（`workspace: {provider, config}`，见 §7.6）：server 按 provider 校验并归一化，工作区租约冲突 → 409 |
| `GET  /api/conversations/:id/metadata?agent=&for=` | client | system_prompt + roster + latest_seq；`for` 为触发消息 id，roster 按发起用户权限软过滤；不再要求 client 绑定会话 |
| `GET  /api/conversations/:id/messages?after=<seq>` | client / 前端 | 增量历史 |
| `GET  /api/conversations/:id/pending?after=<seq>` | client | 差量补偿：游标后发给调用方的 mention 事件 + 新游标（server 端路由判定） |
| `POST /api/conversations/:id/messages` | client / 前端 | 发消息（server 解析 mention、按权限过滤并路由；agent 消息带 `trigger_message_id`）；会话已关闭 → 拒收 |
| `PUT  /api/user/conversations/:id/metadata` | 前端（owner/admin） | 更新会话 metadata（git 仓库/分支，全量替换，未知键拒绝）：租约冲突 → 409；成功返回完整会话并广播 `conversation_updated`；非 owner/admin → 403，已关闭 → 409 |
| `POST /api/user/conversations/:id/close` | 前端（owner/admin） | 关闭会话（终态，暂不提供 reopen）：置 `status=closed` + 系统消息 + 推送绑定 client；非 owner/admin → 403，已关闭 → 409 |
| `GET  /api/agents` | 前端 | 全部可用 Agent（含 capabilities、所属 client、在线状态、`is_public`） |
| `GET  /api/users/stream` | 前端 | SSE：新消息、roster 变化、系统消息 |
| `POST /api/auth/register` / `login` | 前端 | 用户注册 / 登录（返回 session token） |
| `GET  /api/auth/me` / `POST /api/auth/logout` | 前端 | 当前用户 / 登出 |
| `GET/POST /api/clients`、`DELETE /api/clients/:id` | 前端（仅 admin） | 管理 client（device token 仅创建时返回一次）；普通用户 GET 返回空列表、POST/DELETE 返回 403 |
| `GET  /api/admin/users` | 前端（仅 admin） | 用户列表（权限管理页） |
| `GET/PUT /api/admin/users/:id/grants` | 前端（仅 admin） | 查询 / 全量替换某用户的 agent 授权 |
| `PUT  /api/admin/agents/public` | 前端（仅 admin） | 设置某 agent 的 public 标志 |

### 6.3 system prompt 组装（server 职责）

```text
你是 <agent.display>，运行在设备 <client.display> 上，你的 mention token 是 <token>。

## 会话
<title>：<description>

## 参与者（只有以下 token 是有效 mention，其余 @ 不会送达任何 agent）
- @codex-fix:box-2 — Codex (box-2)，擅长：bug 修复、写测试
- @claude-main:sunlei-mac — Claude (sunlei-mac)，擅长：代码重构、写单元测试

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
```

roster 在**每次 client 拉取 metadata 时实时生成**（在线状态动态变化），因此模型永远只对得到的人 at。

### 6.4 存储模型（SQLite 起步）

```sql
CREATE TABLE clients (
  id TEXT PRIMARY KEY, name TEXT UNIQUE NOT NULL, display TEXT,
  token_hash TEXT NOT NULL, last_seen_at TEXT, created_at TEXT
);
CREATE TABLE agents (
  id TEXT PRIMARY KEY, client_id TEXT REFERENCES clients(id),
  name TEXT, kind TEXT, display TEXT, capabilities TEXT,  -- JSON
  UNIQUE(client_id, name)
);
CREATE TABLE client_projects (          -- 注册上报的绑定
  client_id TEXT, conversation_id TEXT, PRIMARY KEY (client_id, conversation_id)
);
CREATE TABLE conversations (
  id TEXT PRIMARY KEY, title TEXT, description TEXT,
  auto_round_limit INTEGER DEFAULT 20, created_at TEXT,
  status TEXT DEFAULT 'open',    -- open | closed（closed 为终态：拒收新消息）
  metadata TEXT                  -- JSON（workspace 声明，config 存归一化形式；见 §7.6）
);
-- 工作区租约：metadata 里声明了 workspace 的开放会话之间，同 provider 的
-- 工作区资源唯一。唯一性在应用层（checkWorkspaceLeaseTx，事务内先查后写）
-- 强制，冲突返回 *LeaseConflict → API 409；不用 SQL 唯一索引——
-- metadata 是 JSON 文本、且租约仅约束 open 会话（关闭即释放），条件唯一。
CREATE TABLE messages (
  id TEXT PRIMARY KEY, conversation_id TEXT, seq INTEGER,
  sender_kind TEXT,      -- 'agent' | 'user' | NULL(系统)
  sender_client_id TEXT, sender_agent_id TEXT, sender_user_id TEXT,
  body TEXT, at TEXT,    -- at: JSON 数组（结构化结果）
  created_at TEXT,
  UNIQUE(conversation_id, seq)
);
```

---

## 7. Client 设计

Client 交付形态为**单个静态二进制**：开发机交叉编译全平台产物（mac/linux/windows × amd64/arm64），经安装脚本 / GitHub Releases / brew tap 分发；设备免装任何运行时，"环境"只有 `~/.agentmesh/` 下的数据文件。daemon 化时 launchd/systemd 直接指向二进制。

### 7.1 启动流程

1. **抢占单实例锁**（`<configRoot>/client.lock`，见 §7.5）：同一配置根下同机只允许一个 client，拿不到锁立即报错退出（fail-fast）。刻意多开测试用不同 `AGENTMESH_HOME`（不同配置根 → 不同锁）。
2. 读 `~/.agentmesh/config.json` 与 `projects/*.json`。
3. `POST /api/clients/register` 上报 agents + projects（携带 token）；响应携带 `closed_projects`（已绑定但 server 侧已关闭的会话），client 据此禁用本地 project——SSE 关闭事件可能因断线丢失，注册同步是最终一致性兜底（决策 #14）。
4. 进入监听循环：每轮先做差量补偿（覆盖进程重启与断线期间漏掉的 mention；调 `pending` 端点由 server 按调用方身份筛好"发给本机"的事件，client 零路由逻辑），再建 SSE 长连接；断线按指数退避重连，注册幂等（见 4.2）。server 对每个 client 只允许一条 SSE 连接，第二条返回 409（见 §7.5）。

### 7.2 mention 处理流水线

```
SSE mention → 入队 (按会话)
  → 出队（同会话串行，同一时刻只跑一个任务；不同会话并行）
    → 本地绑定存在？存在且启用 → cwd = project.cwd
      不存在 → cwd = 临时目录 ~/.agentmesh/tmp/<convID>（绑定可选）
      存在但禁用 → 发系统消息，结束
    → cwd 唯一性校验（别的会话也绑了该目录？手改配置兜底，见 §7.5）冲突 → 发系统消息，结束
    → 检查 agent 可用（CLI 存在、enabled）？不可用 → 发系统消息，结束
    → 获取工作目录锁（跨进程兜底：手改配置 / 同机多配置根，覆盖到回帖后，见 §7.5）
    → GET metadata?for=<触发消息id> + messages?after=last_seq
      （roster 已按发起用户权限软过滤）
    → 3.5) 工作区同步 PreRun（会话声明了 workspace 时，见 §7.6）：
      provider 准备/校验工作目录，不通过 → 系统消息说明原因，拒绝执行，结束
    → 组装 prompt（roster 已在 system_prompt 中；provider PromptHint 追加其后；
      历史转写 + 当前消息）
    → 在 cwd 中调用 agent CLI（带超时）
    → 成功：POST 输出为消息（署名该 agent，带 trigger_message_id）
      失败/超时：POST 一条以该 agent 署名的错误说明
    → 4.5) 工作区收尾 PostRun（仍在 cwd 锁内，见 §7.6）：provider 落定改动
      （如自动提交/推送），收尾提醒（系统消息）随回帖之后发出
    → 更新 last_seq
```

### 7.3 Agent 适配器

统一接口：`run({cwd, systemPrompt, transcript, currentMessage, timeoutMs}) → {output} | Error`。

| kind | 调用方式（实现时以 `--help` 为准） |
|---|---|
| `claude-code` | `claude -p "<prompt>" --output-format json`，工作目录 = project cwd；后续可加 `--resume <session>`。注意：非交互模式下需审批的工具调用会被自动拒绝，MCP/联网工具须经 `extra_args` 加 `--allowedTools mcp__<server>` 显式放行 |
| `copilot` | `copilot -p "<prompt>" -s --no-ask-user`（非交互、只输出正文；prompt 走命令行参数），工具授权经 `extra_args` 显式配置 |
| `codex` | `codex exec "<prompt>"`（非交互模式，支持 `--json`、`--output-schema`、`resume`、sandbox flags） |

Go 适配器实现要点：

- `exec.CommandContext` 控制超时；`SysProcAttr.Setpgid` + 杀整个进程组，防 agent CLI 派生的 shell 子进程变孤儿（Windows 用 `CREATE_NEW_PROCESS_GROUP` 单独分支文件）；
- 启动时 `exec.LookPath` 逐个探测 agent 命令是否存在——即"Agent 是否可用"检查的实现；
- 错误三分法对应 4.5 语义：超时 → 错误说明消息；非零退出 → 附 stderr 尾部、以 agent 名义发；二进制缺失 → 系统消息；
- 长 prompt 走 stdin，避免撑爆 ARG_MAX；流式输出（JSONL）用 `StdoutPipe` + Scanner 逐行读。

历史转写格式（注入 prompt 的 transcript 部分）：

```text
[15:30] Claude (sunlei-mac): …消息正文…
[15:31] Codex (box-2): …消息正文…
—— 当前需要你回复的消息（来自 Human）——
…正文…
```

转写长度预算（防止全量转写超出模型 prompt 上限导致执行直接失败）：从新到旧最多保留 100K 字符，更早的消息以「…因长度预算省略了更早的 N 条消息…」标记；单条消息超 30K 字符做头尾截断（头 22K + 尾 4K，截断点吸附 UTF-8 字符边界）；本次要回应的当前消息全文注入，不受预算限制。

### 7.4 client CLI 命令

| 命令 | 作用 |
|---|---|
| `agentmesh init --server <url> -token <device_token>` | 用 admin 在页面创建 client 后获得的 device token 初始化，生成 config.json；注册名/展示名由 server 端决定并自动回查 |
| `agentmesh bind <conversation-id> --cwd <path>` | 新增/更新会话绑定 |
| `agentmesh unbind <conversation-id>` | 解除绑定 |
| `agentmesh agents` | 查看本地 agent 可用性 |
| `agentmesh agent add <name> <kind> [-display <文本>] [-caps "a,b"] [-model <模型>] [-arg=原始参数]` | 添加/更新一个 agent（幂等）；`init` 只自动探测 claude/copilot/codex，echo 等需手动添加；`-arg` 可重复，追加原始参数到 extra_args |
| `agentmesh agent update <name> [-display <文本>] [-caps "a,b"] [-model <模型>] [-arg=原始参数]` | 更新已有 agent 的字段（只改指定项，不动 kind 与启用状态） |
| `agentmesh start` | 前台/守护运行（注册 + 监听） |

### 7.5 工作目录串行与并发冲突

**问题**：队列按会话串行（决策 #6），同会话多角色天然串行。但 cwd 是本地文件系统资源，队列只能串行"同一会话"：**不同会话**共享同一工作目录（cwd）时——手改 `projects/*.json` 致多会话绑同目录（#2，正常被决策 #12 禁止，仅校验出错 fail-open 时漏过）、同机不同配置根多 client 绑同目录（#5）——并行跑 CLI 会：

- 并发读写同一工作树 → 文件互相覆盖 / 读到对方的中间状态；
- git 操作互相踩踏 → `index.lock` 争用、提交交错、分支状态错乱。

**冲突场景全景**（#1#2#5 是本地文件冲突；其中 **#2/#5 现优先由「cwd 唯一 / 单例锁」在根上禁止**，cwd 锁仅作手改配置等兜底；#3#4 是远程协调问题，见「边界」）：

| # | 场景 | 本地文件冲突 | 远程 push 冲突 | 覆盖 |
|---|---|---|---|---|
| 1 | 同 client，同会话 @ 多角色（同 cwd） | 是 | — | ✅ 会话串行队列（同会话同 cwd，决策 #6） |
| 2 | 同 client，多会话绑定同一目录 | 是 | — | 🚫 cwd 唯一禁止（决策 #12）；锁兜底 |
| 3 | 同 client，不同目录但推同一远程分支 | 否 | 是 | ✅ 工作区租约禁止两个开放会话声明同一 git 仓库+分支（决策 #15，§7.6） |
| 4 | 跨 client，推同一远程分支 | 否 | 是 | ✅ 同上（租约是 server 全局的，跨 client 生效） |
| 5 | 同机多 client，共享同一目录 | 是 | — | 🚫 单例锁（同配置根）+ cwd 锁兜底（异配置根） |

**方案**：在 `Runner.Handle` 的「拉历史 → 执行 → 回帖」整段外包一层**按 cwd 的跨进程锁**（`client/cwdlock*.go`）：

- **unix**：`flock(LOCK_EX)`。flock 对**同一进程内指向同一文件的不同 fd 同样互斥**（见 `flock(2)`），因此一把锁同时覆盖「进程内并发」（手改配置致多会话同目录，#2 fail-open 兜底）与「同机多 client」（跨进程，#5）。同会话多角色（#1）已由会话串行队列消除，不依赖此锁。锁文件放系统临时目录（`os.TempDir()`，而非 `~/.agentmesh`），文件名取 cwd 的 sha256 前 16 位 hex，先 `filepath.Clean` 归一化等价路径。
- **windows**：无 flock 语义，退化为**进程内互斥**（带令牌的 channel），只覆盖 #2、不覆盖 #5；目标平台是 darwin/linux，不受影响。如需跨进程可后续用 `LockFileEx`。
- **可取消**：阻塞式 flock 不尊重 context，故用 `LOCK_NB` + 150ms 轮询，ctx 取消（client 退出 / 任务超时）时尽快让出并返回错误。

**附带收益**：串行化使后运行的角色能拉到先运行角色已回帖的内容，协作上下文保持新鲜（与决策 #6「取任务前重新拉最新历史」呼应）。

**超时配套**：队列单任务超时从 15 分钟放宽到 **30 分钟**（`taskTimeout`）——任务耗时现在包含「等锁 + 拉历史 + 执行 + 回帖」，避免后序角色因排队等锁而拿不到足够执行时间。

**边界与限制**：

- **#3#4 已由工作区租约在根上禁止（决策 #15，§7.6）**：不同目录 / 跨 client 声明同一「仓库+分支」的开放会话不再可能出现；租约剩余的边界见 §7.6「残余风险」。
- **无死锁**：锁粒度是整段「拉→执行→回帖」，`Handle` 只获取一把锁、不嵌套获取，故不会死锁。
- **无 fd 泄漏**：锁文件 0 字节、跨进程复用，`release` 会 `LOCK_UN` + `Close`；进程意外死亡时内核自动释放 flock，无陈旧锁问题。

**根上防护（收窄锁的适用范围）**：cwd 锁是「兜底」式串行——放行并发但排队。对能从根上禁止的场景，加三道根上防护 + 会话串行队列（决策 #6），把锁的职责收敛到兜底场景：

- **cwd 唯一（决策 #12）**：禁止多个会话绑定同一工作目录。`Store.FindCwdOwner` 用 `filepath.Clean` 归一化比较（只查启用项目）；`agentmesh bind` 在绑定时冲突即报错（主防线）；`Runner.Handle` 执行前再查一遍，发现别的（手改的）会话也占了同目录就拒绝执行并回系统提示（兜底，覆盖手改 `projects/*.json`）。由此 **#2 在根上消除**。
- **client 单例锁（决策 #13）**：`cmdStart` 启动时独占 `<configRoot>/client.lock`（unix `flock` / windows `LockFileEx`，`LOCK_EX|LOCK_NB` 单次尝试、拿不到立即报错退出，不轮询）。同机同配置根多实例在根上消除；刻意多开用不同 `AGENTMESH_HOME`。flock/LockFileEx 随进程退出由内核/系统释放，无陈旧锁。
- **server 单 client 单连接（决策 #13）**：Hub 按 client 记录活动 SSE 连接（`ClaimStream`/`ReleaseStream`），`clientStream` 已有连接则回 **409**。兜底**同 token 跨机**多开（server 无法从 token 识别同机）；client 会按退避自动重试，杀进程即 TCP 断连、槽位随即释放，不会重启锁死。前端用户通道 `__users__`（多订阅者）不受此限。

叠加这三道 + 会话串行队列后，cwd 锁的实际职责收敛为：**#2 兜底**（手改配置致多会话同目录、运行时校验 fail-open 时）+ **#5 中同机不同配置根共享目录**（跨进程 flock 兜底，队列无法跨进程串行）。

### 7.6 工作区 Provider（git 首个内置，决策 #15）

多角色协作常在同一代码仓库上工作：cwd 锁解决了本地文件争用（§7.5），但「不同目录 / 跨 client 推同一远程分支」的远程冲突锁管不到。同时 git 生命周期属于领域业务而非框架核心价值（编排 + 工作目录互斥），因此框架不内置 git 语义，而是抽象出 **workspace provider**：

**1) 会话声明与 provider 注册表（server）**：owner/admin 通过创建会话或 `PUT /api/user/conversations/:id/metadata` 声明嵌套 metadata：

```json
{ "workspace": { "provider": "git", "config": { "repo": "github.com/owner/repo", "branch": "dev" } } }
```

- `config` 对框架**不透明**（`map[string]string`）：框架层类型不含任何 git 字段，按 provider 名分发到适配器（`server/workspace.go` 注册表，当前仅 `git`）。请求体解码 `DisallowUnknownFields`——metadata 里的未知键/拼写错误的键直接 400，白名单语义延伸到 wire 层。
- git 适配器校验/归一化：`repo` 必填，`protocol.NormalizeGitRepo` 归一化（去 scheme/userinfo/端口/尾部斜杠/`.git` 后缀，scp 风格转 `host/path`，host 小写；本地路径拒绝）；`branch` 可选，合法性校验；**留空 = 缺省远端默认分支**：client 执行前动态解析（origin/HEAD → main/master 探测）并回填。config 键白名单（仅 `repo`/`branch`），未知键拒绝。
- **兼容迁移**：存量扁平格式 `{"git_repo","git_branch"}` 读取时自动包装为 workspace 声明（`parseMetadata`），无 repo 视为未声明；下次写入即为新格式。

**2) 工作区租约（server）**：声明了 workspace 的**开放**会话之间，同 provider 的工作区资源唯一——事务内先查后写（`checkWorkspaceLeaseTx`），同 provider 交适配器 `leaseConflict` 判定，冲突返回 `*LeaseConflict`（含冲突会话标题/id + provider 可读描述）→ API **409**。git 适配器：repo 相等即可能冲突；**未声明分支 = 通配租约**（server 无法预知 client 会解析出哪个远端默认分支），branch 留空的会话与同仓库任意分支的会话互相冲突（双向）。关闭会话即释放租约；同仓不同分支、同分支不同仓均允许。这把 §7.5 #3/#4 从「靠约定」变成「根上禁止」。

**3) client 侧 provider（`client/workspace.go` 接口，git 实现在 `client/git.go`）**：runner 按会话声明构造 provider（`newWorkspaceProvider`），只依赖三个方法——`PreRun`（执行前准备/校验，失败拒绝执行）、`PromptHint`（注入 system prompt 的使用约定，runner 追加在 server 组装的 system prompt 之后）、`PostRun`（执行后落定改动，收尾提醒以系统消息回帖）。未知 provider 记日志忽略（防御手改数据/版本错配）。

git provider 在 cwd 锁内执行：client 是该会话仓库的**唯一 git 写作者**——模型不碰 git，避免半成品被随意提交/强推。执行前 `PreRun`（不通过 = `*GitBlockError` → 拒绝执行 + 系统消息说明原因）：

执行前 `PreRun`（不通过 = `*GitBlockError` → 拒绝执行 + 系统消息说明原因）：

1. cwd 必须是 git 仓库；**不是且为空目录（或不存在）→ client 自动 clone 声明仓库**：clone 地址由归一化地址（host/path）重建，先试 scp 风格 `git@host:path`（走 ssh，开发机通常已配密钥/agent；**必须带 `git@`**——省略用户时 ssh 会用本地用户名导致 publickey 拒绝）、再试 `https://host/path`（credential helper / 匿名公有仓），覆盖常见凭据形态；全程非交互（`GIT_TERMINAL_PROMPT=0` + ssh BatchMode），不弹凭据/主机确认提示，失败即换下一候选，全失败则阻断并附**全部候选的错误**（只报最后一个会掩盖 ssh 失败的真实原因）。**非空且非仓库 → 拒绝**（不覆盖用户数据）。
2. 仓库绑定校验：`git config --get remote.origin.url`（**不用 `remote get-url`**——后者会应用 `url.insteadOf` 传输层重写，镜像场景会误判）归一化后必须等于声明仓库；origin 为本地路径时归一化为空串，必须拒绝（防 `""==""` 绕过）。
3. **未声明分支 → 动态解析协作分支**：一次 `fetch origin` 后，仓库有提交则取远端默认分支（origin/HEAD → main/master 探测），仓库完全为空（clone 自无提交的远端）则取本地初始分支名，回填到 `GitSync.Branch`，后续流程与显式分支一致（PostRun 复用回填值，故 runner 仅在 PreRun 成功后才调 PostRun）；解析失败 → 阻断并提示显式声明分支。声明了分支则：分支名合法性校验 → **远端不存在该分支（新协作开局）→ 从远端默认分支自动创建**，PostRun 随首轮改动 `push -u` 创建远端分支；本地已有同名分支则直接保留（PostRun 推送创建）；**空仓库无默认分支可基于 → 直接建 unborn 分支**，PostRun 在无任何提交时静默（push 无意义）、有提交后 `push -u` 创建 → 远端有该分支则切过去（本地无则建跟踪分支；**有未提交改动时拒绝切换**）→ 落后远端则 `merge --ff-only` 快进；**本地领先允许**（PostRun 会推）；**分叉拒绝**（需人工处理）。unborn HEAD 上 `rev-parse --abbrev-ref HEAD` 会失败，当前分支一律经 `curBranch`（symbolic-ref 回退）读取。

执行后 `PostRun`（git 命令失败转为系统提醒，不中断回帖流程）：

- 执行期间分支被改动 → 不提交不推送，提醒人工处理；
- 执行失败 → **不自动提交**（保护半成品），有未提交改动时提醒；
- 执行成功且有改动 → `add -A` + `commit`（消息 `agentmesh(<agent>): 自动提交 [<触发消息 id 后 8 位>]`），随后 `fetch origin` 按 ahead/behind 处理：仅领先 → `push`；纯落后（无本地新提交）→ 静默，下次 PreRun 快进；**也落后**（执行期间远端被推进）→ 先 `rebase origin/<branch>` 再推送。rebase 冲突时经 `ConflictResolveFn` **委托 agent 再跑一次**（同 cwd/同 agent/仍在 cwd 锁内，只编辑文件去掉冲突标记，git 操作全部由 client 完成；多提交 rebase 逐轮循环，`GIT_EDITOR=true` 防编辑器挂起，空提交自动 skip），解决成功后继续 rebase 并推送、提醒附 agent 说明；**无 resolver 或解决失败 → `rebase --abort` 回滚**（本地提交保留、工作区干净），提醒人工处理。收尾结果以系统消息逐条回帖。`Branch` 为空（未经 preRun 回填，正常流程不会发生）则不写任何内容，提醒人工处理。

system prompt 的「Git 工作约定」由 **client 侧 provider 注入**（`GitSync.PromptHint()`，runner 追加在 server 组装的 system prompt 之后）：声明了分支时说明「你的改动会被 client 自动提交并推送到 origin/<branch>」；未声明分支时说明「client 会以远端默认分支作为协作分支，改动会被自动提交并推送」。server 的 promptbuilder 不含任何 provider 语义。

**残余风险（租约管不到的）**：

- 执行期间的远端推进已由 PostRun 的 fetch+rebase（冲突委托 agent，失败回滚）机械处理（§7.6），剩余风险主要是人工/其他工具的操作：
- 用户在本机手工 `git push --force` / 直接改远端分支，租约无法拦截；
- 仓库凭据是机器上 git 用户自己的（ssh agent / credential helper），server 不感知；
- 各 agent CLI 对危险命令的拦截能力不一。推荐经 `extra_args` 配置「allow-all + deny git 写」（只读 git status/diff/log 保留；deny 只是加固层，`git -c ...` 等变体可绕过，保证层是 client 托管）：
  - **claude**：`--dangerously-skip-permissions` + `--disallowedTools "Bash(git commit:*),Bash(git push:*),Bash(git merge:*),..."`（deny 在 bypass 模式下仍生效且优先于 allow；该 flag 为 variadic，逗号连接单值、置于末尾最稳）；
  - **copilot**：`--allow-all-tools` + 多条 `--deny-tool "shell(git push)"` 等（deny 优先于 allow-all）；
  - **codex**：仅 `--dangerously-bypass-approvals-and-sandbox`，**无 deny 机制**，靠 prompt 约定。若任务不需联网，可改用 `--full-auto`（= `--sandbox workspace-write` + 免审批）：push/fetch/clone 因断网被物理拦截，但 commit/merge/reset 等本地 git 写仍允许，且模型的一切网络操作也被拦——按任务需要取舍；agentmesh 的 git 同步由 client 在 agent 外完成，agent 运行期通常不需要网络 git。

---

## 8. 前端

- **当前实现（v0.2）**：**React 18 + Vite**（`web/`，组件化：Login / Sidebar / Chat / Clients），`npm run build` 产物由 server 静态托管；开发时 `npm run dev` 走 Vite proxy（`/api` → `:8080`）。API 与 SSE 接口不变。
- **登录/注册**：用户名 + 密码（PBKDF2 哈希存储），会话 30 天有效；默认管理员账号见 §9。
- **会话列表**：标题、创建会话（标题、描述、自动轮次上限）。
- **参与者面板**：展示会话 roster——每个 agent 的组装展示名（`Claude (sunlei-mac)`）+ 在线状态。
- **输入框**：`@` 触发补全，候选为当前会话 roster 的 token（`@agent_name:client_name`）；Tab/Enter 插入。
- **消息区**：按 sender 区分渲染（agent / user / 系统消息）；系统消息居中灰字。
- **会话关闭**：owner/admin 可在聊天头点"关闭会话"（二次确认；终态，暂不可恢复）；关闭后列表项与聊天头显示"已关闭"徽标，输入框替换为提示文案；他人/admin 关闭经 SSE `conversation_closed` 实时同步。非 owner/admin 点击关闭由 server 返回 403。
- **工作区声明（§7.6）**：创建会话表单与「会话设置」弹窗提供工作区类型选择（无 / Git）；选 Git 时填仓库地址与协作分支（分支仅在填了仓库时可编辑）；会话列表项与聊天头显示 `repo@branch` 徽标；保存为嵌套 metadata `{workspace:{provider,config}}`（租约冲突 409 直接在弹窗内提示）；他人修改经 SSE `conversation_updated` 实时同步（metadata 清空时前端显式置 null，因 omitempty 会省略该键）。
- **Client 管理页**：仅 admin 可见；admin 可创建/删除 client，device token **仅在创建时显示一次**。普通用户看不到此页，也无法创建 client。
- 实时更新走 `GET /api/users/stream`（SSE）。

---

## 9. 安全

1. **身份不可伪造**：sender 一律由 server 根据 token 推导；系统消息仅 server 可发。用户消息的 sender 由登录会话（session token）推导。
2. **用户体系**：用户自注册（2-32 位 `[a-zA-Z0-9_-]`，密码 ≥6 位）；密码 PBKDF2-SHA256（120k 轮 + 随机 salt）；登录颁发 30 天有效 session token。首次启动自动创建默认管理员（`AGENTMESH_ADMIN_USER` / `AGENTMESH_ADMIN_PASSWORD`，默认 `admin` / `admin123`，生产必须改）。
3. **device token 管理**：只存 hash；创建 client 时**仅返回一次明文**；删除 client 即吊销（token 立即 401）。
4. **client 归属与 ACL**：client 仅 admin 可创建/删除（普通用户 `POST/DELETE /api/clients` 返回 403，`GET` 因 owner 过滤返回空列表）；会话归属创建者（`owner_user_id`），消息可见性当前为全局（会话级 ACL 为后续项）。
5. **输入校验**：client_name 字符集与全局唯一在 admin 创建 client 时由 server 校验；agent_name 字符集与 client 内唯一在 client 与 server 双侧校验（server 为最终权威）。client 本地的 name/display 仅信息展示，不参与注册校验。
6. **prompt 注入风险**：会话内容本身可能包含诱导性文本；agent 在真实 cwd 中拥有本机权限，**client 应对 agent CLI 使用各工具自带的权限/沙箱机制**（如 Claude Code 的工具许可配置），server 不代办提权。

---

## 10. 后续优化（不在当前范围）

- ~~**前端 React + Vite 重写**~~：已完成（见 §8）。
- ~~**用户体系**~~：已完成（注册/登录、client 归属、会话归属，见 §9）；会话级 ACL（私有会话）仍为后续项。
- **CLI session 续接（resume）**：跨轮工作记忆 + 增量注入，设计预案见 §10.1。
- **完整代码汇总与代码载体**：设计边界见 §10.2（完整代码必须落文件载体，聊天只承载协调与摘要）。
- **消息富媒体**：diff、附件、截图。
- **水平扩展**：SQLite → Postgres；SSE 网关多实例 + 消息总线。
- **观测**：未匹配 mention 日志、每会话自动轮次统计、agent 成功率。
- **agent 能力自动探测**：client 定期跑探针任务校准 capabilities 描述。

### 10.1 CLI session 续接（resume）——设计预案

**动机**：当前适配器为无状态单次调用（每次全新 CLI session），全量历史转写注入 prompt。两个痛点：

1. **无跨轮工作记忆**：agent 不知道上一轮读过/改过什么，迭代审查/修改场景每轮都要重新读文件；
2. **每次全量注入**：token 成本随会话线性增长。§7.3 的转写预算已缓解大小问题，但预算本身会丢早期上下文。

**方案**：client 本地维护 `(conversation_id, agent_name) → CLI session id` 映射；每次 mention 只注入「该 agent 上次运行以来的新消息」（增量转写）+ 当前消息；CLI session 持有完整历史，过大时由 CLI 自行 auto-compact。

- Copilot CLI：`copilot -p <prompt> --resume <session-id>`（或 `--session-id <id>` 预指定新 session）；
- Claude Code：`claude -p --resume <session-id>`；
- Codex：`codex exec` 的 resume/session 能力（以 `--help` 为准）。

**设计要点**：

- 映射存 `~/.agentmesh/sessions.json`（与 state.json 同级）；session 丢失/失效时**回退无状态全量注入**并重建映射——resume 只是优化，不是正确性依赖；
- 同一会话的 mention 经 queue 串行化，session 内无竞态；
- 其他 agent 的发言不属于本 session，仍以增量文本注入（仅「上次运行至今」区间，非全量）；
- 工具调用上下文在 session 内累积，compact 触发时可能丢早期细节——属 CLI 会话管理固有行为，不额外处理。

**权衡（当前不做的原因）**：

- 无状态最稳：无本地 session 状态、无漂移、server 为唯一事实源，出问题好排查；
- session 映射引入一类新的本地状态一致性问题（丢失/损坏/多 client 同会话）；
- 跨轮记忆只在迭代审查/修改场景才是真痛点，当前使用尚未观察到。

**启用条件**：明确观察到 agent 在迭代审查/修改中反复「忘记上一轮改动」、且转写预算内无法解决时。实现时先只对特定 agent（如审查者）启用：`RunSpec` 加可选 `SessionID` 字段，Adapter 自行决定 resume 或回退，Runner 与 server 无感知。

### 10.2 完整代码汇总：代码必须落文件载体（设计边界）

**背景**：分模块开发场景（如逐个模块实现单点登录），最后需要「把完整代码汇总整理出来」。client 侧转写预算（§7.3）只保留最近 100K 字符，汇总时较早的模块消息会被截断丢失。

**结论**：完整代码汇总**必须给代码一个文件载体**，这不是调预算能解决的，由两道硬限制决定：

- **输入**：N 个模块的完整代码（如 8 × 30–50KB ≈ 240–400KB）超出模型上下文上限（128K token ≈ 300KB，还要扣工具/系统提示/输出预留），汇总 agent「看不下」全部代码；
- **输出**：即便看下了，agent **一次回复也吐不出合并后的整个代码库**（输出 token 上限通常几十 KB）。

**设计边界**：

- 聊天转写只适合承载**协调信息 + 每模块摘要**（紧凑结构化摘要，几 KB 量级，可入预算）；
- **完整代码本体必须落成文件**，以制品（仓库/归档）交付，不能以聊天消息为载体。

**可行路径**（代码落成文件）：

- **共享 git 仓库**（推荐，跨机器）：项目 cwd 设为仓库 clone；system prompt 要求每模块 agent 完成即 commit+push；汇总 = pull 最新 + 检查集成，交付物为仓库/PR/归档。并发 push 可能冲突（模块分文件可避免，汇总结决）。
- **共享本地目录**（简单，限同机/共享 FS）：所有模块 agent 写同一目录，代码自然累积，交付物 = 打包目录。共享文件并发写有风险。
- **兜底：server 端拼装**（不推荐）：server DB 有全量历史（无 client 侧预算限制）。若模块 agent 按结构化格式发代码（每文件一个带路径代码块），server 可提取拼装。但脆弱（自由聊天→代码提取不可靠）、是不小的新功能、且无法验证代码集成。

**与当前实现的关系**：暂不改代码。做「完整代码汇总」时按上述路径选其一；当前转写预算方案对摘要类协作继续适用。

---

## 11. 构建与部署（Docker 工作流）

开发机**无需安装 Go 环境**，构建、测试、发布统一在 `golang:1.23` 容器内完成。

### 11.1 Server：Docker 部署

多阶段 Dockerfile：`golang` 镜像编译 → 静态二进制拷入 `distroless/static`（或 alpine），非 root 运行；SQLite 数据目录挂 volume（如 `/data/agentmesh.db`）。

```dockerfile
FROM golang:1.23 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -o /out/agentmesh-server ./cmd/agentmesh-server

FROM gcr.io/distroless/static-debian12
COPY --from=build /out/agentmesh-server /agentmesh-server
ENTRYPOINT ["/agentmesh-server"]
```

**反向代理注意**：SSE 通道过 nginx 等代理时需 `proxy_buffering off` 并调长读超时，否则通知会被缓冲/断流。

### 11.2 Client：Docker 构建、宿主机运行

**Client 不能跑在容器里**：它需要调用宿主机安装的 claude/copilot/codex CLI、复用宿主机登录态（`~/.claude`、`gh auth`）、直接在 project 的 cwd 中工作。容器只承担**构建环境**角色：

- golang 容器原生交叉编译，一条容器命令产出全平台二进制（darwin/linux/windows × amd64/arm64，`CGO_ENABLED=0`）；
- 产物经安装脚本 / GitHub Releases 分发，设备下载即跑，免装任何环境；
- 开发迭代环：改码 → Docker 构建二进制 → 宿主机运行。如需更快迭代可 `brew install go`（Docker 仍用于发布构建与 server 部署）。

### 11.3 本地开发（无 Go 环境）

- 统一入口 `scripts/dev.sh`：包装 `docker run --rm -v "$PWD":/src -w /src -v agentmesh-gomodcache:/go/pkg/mod golang:1.23 go <test|run|vet|build> …`；
- 或 docker compose 的 `dev` service，效果相同；
- 无本地 Go 时编辑器侧 gopls/staticcheck 不可用；借助 AI CLI 开发时，构建与测试经 Docker 完成，不构成阻塞。

---

## 12. 模块职责与接口草图

> 本节供协作沟通用：约定**模块边界与接口形态**，函数签名以 Go 风格示意，实现可调整；模块内部逻辑不在此约束。

### 12.1 仓库布局

```
agentmesh/
├── protocol/        # 共享类型：API DTO、消息、SSE 事件、校验规则（server/client 均引用）
├── server/          # 见 12.3
├── client/          # 见 12.4
├── cmd/
│   ├── agentmesh-server/   # server 入口（main + 装配）
│   └── agentmesh/          # client CLI（init / bind / unbind / agents / start）
├── Dockerfile · docker-compose.yml · scripts/
└── web/             # 前端（静态资源由 server 托管）
```

### 12.2 protocol 包

```go
// 校验规则（双侧共用，server 为权威）
var NameRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)   // 禁止 : @ 空白

type AgentInfo struct {
    Name, Kind, Display string
    Capabilities []string
    Command    string            // 可选，缺省按 Kind 推断
}
type RegisterRequest struct {
    ClientName, Display string
    Agents   []AgentInfo
    Projects []string            // conversation id 列表
}
type Sender struct {              // 消息发送者；nil = 系统消息
    Kind        string            // "agent" | "user"
    ClientID, AgentID, UserID string
    Token       string            // mention token，agent 消息才有
    Display     string            // server 组装的展示名
}
type Mention struct {             // 解析后的结构化 at
    Token    string
    ClientID, AgentID string
}
type Message struct {
    ID string; ConversationID string; Seq int64
    Sender *Sender; Body string; Mentions []Mention
    CreatedAt time.Time
}
type RosterEntry struct {
    Token, Kind, Display string
    Capabilities []string
    Online bool
}
type MetadataResponse struct {
    Conversation Conversation
    SystemPrompt string
    Roster       []RosterEntry
    LatestSeq    int64
}
// SSE 事件（server→client / server→前端）
type Event struct {
    Type string   // "mention" | "message" | "roster_changed" | "conversation_left" | "conversation_closed" | "system_notice"
    Data any
}
type ConversationClosedEvent struct {   // 关闭事件负载：client 禁用本地 project，前端置灰
    ConversationID string
}
// Conversation.Status: "open" | "closed"（closed 为终态：server 拒收新消息，决策 #14）
// RegisterResponse.ClosedProjects: 注册响应回带已关闭会话，兜底同步（SSE 推送可丢）
```

### 12.3 server 模块

```
HTTP/SSE 入口 ──► MessageService ──► store（SQLite）
                     │
                     ├─ parser：字典解析 mention（只读 registry 快照）
                     ├─ router ──► Notifier（每 client 一个 SSE 通道）
                     ├─ registry：client/agent/绑定/在线状态/token
                     └─ promptbuilder：system prompt + roster 组装
```

```go
type Registry interface {
    Issue(ctx, name, display string) (*Client, string /*token，只出现一次*/, error)
    Authorize(token string) (*Client, error)          // 每次请求鉴权
    Register(ctx, clientID string, req RegisterRequest) error   // 幂等；含名称校验
    SetOnline(clientID string, online bool)
    IsOnline(clientID string) bool
    ResolveToken(token string) (*Target, error)       // mention 字典查询（长匹配优先）
    RosterFor(ctx, conversationID string) ([]RosterEntry, error)
}

type Store interface {
    AppendMessage(ctx, conversationID string, sender *Sender, body string) (*Message, error)
        // 事务内：分配 seq → parser 解析 at → 防循环检查 → 落库 → 返回
    Since(ctx, conversationID string, afterSeq int64, limit int) ([]Message, error)
    CreateConversation / GetConversation / ListConversations ...
    LatestSeqs(ctx, conversationIDs []string) (map[string]int64, error)  // 断线补偿
}

type Notifier interface {
    Push(clientID string, ev Event)   // 通道满/离线时丢弃——通知可丢，游标补偿兜底
}

type MessageService interface {
    Post(ctx, conversationID string, sender *Sender, body string) (*Message, error)
        // 1) store.AppendMessage（含解析与防循环）
        // 2) 对每个 resolved mention：在线→router 推送；否则写系统消息
        // 3) 广播给前端用户通道
}
```

职责边界：parser 无副作用只产出 `[]Mention`；router 不碰数据库（系统消息经 MessageService 回写）；store 是 seq 与事务的唯一权威。

### 12.4 client 模块

```
SSE listener ──► queue（每会话一条 goroutine，串行）──► runner ──► adapters
     │                                                                     │
     └── 差量补偿（LatestSeqs 对比本地游标）                    exec.CommandContext
config（~/.agentmesh 读写）        apiclient（HTTP + token）
```

```go
type Adapter interface {
    Kind() string                                  // "claude-code" | "copilot" | "codex"
    Probe(ctx) error                               // LookPath + 版本探测；启动时与派发前各一次
    Run(ctx context.Context, spec RunSpec) (string, error)
}
type RunSpec struct {
    Cwd, SystemPrompt, Transcript, CurrentMessage string
    Timeout time.Duration
}

type Queue interface {
    Enqueue(conversationID, agentName string, messageID string)  // 幂等去重（按 会话+agent+消息，同消息@多个agent各自成任务）；深度>5 拒绝
}
type Runner interface {
    Handle(ctx, task Task) error
        // 绑定检查→适配器 Probe→metadata+历史拉取→转写→Adapter.Run→回帖
        // 空输出自动重试（最多 2 次，间隔 2s；模型偶发把输出预算耗在推理上）
        // 错误三分法（超时/非零退出/缺失）对应设计 4.5
}

type Listener interface {
    Run(ctx) error   // 每轮：Register（幂等；响应含 closed_projects 兜底禁用）+ 差量补偿 + SSE 连接；断线指数退避重连
                         // conversation_closed 事件 → 禁用本地 project（保留 cwd，幂等）
}

type Config struct { ... }   // ~/.agentmesh/config.json + projects/*.json 读写
```

`Bind`（`agentmesh bind <id> --cwd <path>`）只写本地文件；下次 `start` 时随 Register 上报——本地文件是声明，server 是权威。

### 12.5 前端模块

| 模块 | 职责 | 依赖 |
|---|---|---|
| conversation-list | 会话列表 + 最近消息摘要 | `GET /api/conversations` |
| message-view | 消息渲染（agent/user/系统三分）；未匹配 `@xxx` 警示样式 | 用户 SSE 通道 |
| composer | 输入框 + `@` 补全（候选 = 会话 roster token） | roster + 用户 SSE |
| roster-panel | 参与者名单：组装展示名、capabilities、在线状态 | `GET /api/agents` + roster_changed 事件 |
| conversation-admin | 创建会话、标题/描述/轮次上限 | `POST /api/conversations` |

### 12.6 模块间不变量（实现与 review 的检查点）

1. `seq` 只由 server store 生成；client/前端的 seq 永远只读。
2. sender 身份只由 server 依据 token 推导；client 请求体中不存在 sender 字段。
3. mention 解析只发生在 `store.AppendMessage` 事务内，全系统仅此一处。
4. 通知（SSE 事件）允许丢失；正确性依赖游标补偿，实现不得假设事件必达。
5. 适配器对外的错误只有三类语义：超时 / 非零退出 / 不可用——runner 据此选回帖形态。

---

## 附：v0.1 验收要点

1. 两个 client（不同设备）各自注册 agent，前端能看到并按会话 roster 补全 at。
2. 人类在会话中 at 某 agent → 对应设备上的 agent 在本地 cwd 中运行并把结果署名回帖。
3. at 一个离线 client 的 agent → 会话出现无发送者系统消息。
4. 两个 agent 互相 at 形成循环 → 达到轮次上限后停止并提示；人类插话后恢复。
5. client 断线重连 → 不丢消息（游标补偿），离线期间的 at 以系统消息或重放形式补齐。