# Harness App Protocol v1（契约）

> 状态：**M0 契约，待签字**。本文件是 `docs/client-architecture-v0.1.md` 第 3 节的可签字抽取版。
> 配套机器可读定义：[`api/protocol.schema.json`](../api/protocol.schema.json)。
> 规则：**本文件定死后，新增能力走 `capabilities` 协商，不改既有字段语义。** 主版本不兼容才升 v2。

---

## 1. 传输与帧

- 一行一个 JSON 对象，UTF-8，`\n` 结尾（JSONL 帧）。
- 信封采用标准 JSON-RPC 2.0：`{"jsonrpc":"2.0", ...}`。
- 四种帧：请求（带 `id`）、成功响应（`result`）、错误响应（`error`）、通知（无 `id`）。
- 服务端反向请求也带 `id`，客户端必须用同一 `id` 回 `approval.resolve`。

```
C→S  {"jsonrpc":"2.0","id":1,"method":"initialize","params":{...}}
S→C  {"jsonrpc":"2.0","id":1,"result":{...}}
S→C  {"jsonrpc":"2.0","id":42,"method":"server.request/approval","params":{...}}
C→S  {"jsonrpc":"2.0","id":42,"method":"approval.resolve","params":{...}}   // 注意：用 method+id 回，不是 result
S→C  {"jsonrpc":"2.0","method":"item/delta","params":{...}}                // 通知
```

> **反向请求的响应约定**：客户端回一个 method 为 `approval.resolve`、id 等于原请求 id 的消息；服务端据此匹配 pending ticket。这样响应同时携带决策与 ticket，便于审计。

- 大 payload 不入帧：工具结果原文走 `blobs/`，帧里只带 `blob_id` + `head` + `tail`（对齐现有 `read_blob`）。

---

## 2. 握手

`initialize` 之前只允许 `initialize`。主版本不一致 → 错误码 `-32000`，客户端提示升级，不静默降级。

```jsonc
// request
{
  "jsonrpc": "2.0", "id": 1, "method": "initialize",
  "params": {
    "protocol_version": 1,
    "client": {"name": "harness-web", "version": "0.1.0", "os": "browser"},
    "capabilities": ["diff_view", "file_tree"]
  }
}
// result
{
  "protocol_version": 1,
  "server": {"version": "0.1.0", "commit": "abc123"},
  "capabilities": ["sandbox.namespaces", "sandbox.microvm", "mcp", "skills"],
  "reconnect_supported": true
}
```

---

## 3. 方法表

| 方法 | 方向 | 参数 | 结果 | 串行作用域 |
| --- | --- | --- | --- | --- |
| `initialize` | C→S | `InitializeParams` | `ServerInfo` | global |
| `thread.create` | C→S | `workspaces[]`, `workspace_id?`, `model?`, `reasoning?`, `permission?`, `policy_digest?` | `Thread` | global |
| `thread.resume` | C→S | `thread_id` | `Thread` + 恢复快照 | thread |
| `thread.fork` | C→S | `thread_id`, `after_turn_id?` | `Thread` | thread |
| `thread.list` | C→S | — | `Thread[]`（含 `workspace_id` / `title` / `pinned`，侧栏按工作区分组） | 并发 |
| `thread.pin` | C→S | `thread_id`, `pinned` | `Thread`（置顶会话在工作区内排前） | thread |
| `thread.archive` | C→S | `thread_id` | — | thread |
| `workspace.list` | C→S | —（`thread_id` 可选，兼容旧调用） | `Workspace[]`（全部工作区，侧栏分组用） | 并发 |
| `skill.list` | C→S | — | `SkillInfo[]`（已加载技能，输入框 `/` 唤起用） | 并发 |
| `workspace.add` | C→S | `path`, `label?`, `writable?` | `Workspace`（新工作区 `primary=false`；同名省略时取路径末段） | global |
| `workspace.pin` | C→S | `id`, `pinned` | `Workspace`（置顶工作区排最前） | global |
| `scope/grant.list` | C→S | `thread_id` | `ExternalGrant[]` | 并发 |
| `scope/grant.revoke` | C→S | `thread_id`, `key` | — | thread |
| `turn.start` | C→S | `thread_id`, `input`, `cwd_workspace_id?`, `background?`, `model?`, `reasoning?`, `permission?`, `context_limit?`, `client_message_id` | `{turn_id}`（仅表示 accepted） | thread |
| `turn.steer` | C→S | `thread_id`, `turn_id`, `instruction` | 运行中**追加**指令（不中断当前轮） | thread |
| `turn.cancel` | C→S | `thread_id`, `turn_id` | **中断**当前轮（thread 置 cancelled） | thread |
| `turn.edit` | C→S | `thread_id`, `turn_id`, `input` | **修改**当前轮指令并重新执行 | thread |
| `background.list` | C→S | `thread_id` | `BackgroundTask[]`（重连时补状态） | 并发 |
| `usage.summary` | C→S | `range`: `24h`/`7d`/`all` | `UsageSummary`（总量/趋势/按模型拆分） | 并发 |
| `monitor.snapshot` | C→S | — | `MonitorSnapshot`（活跃 thread/后台任务/工具调用/系统状态） | 并发 |
| `audit.list` | C→S | `kind?`, `since?`, `limit?` | `AuditEntry[]`（审批决策/工具调用/授权） | 并发 |
| `config.get` | C→S | — | `ConfigView`（**凭据脱敏**） | 并发 |
| `config.set` | C→S | `ConfigPatch`（白名单字段） | 更新后的 `ConfigView` | global |
| `event.subscribe` | C→S | `thread_id`, `after_cursor` | 订阅确认 + 补拉历史 | thread |
| `event.history` | C→S | `thread_id`, `after_cursor`, `limit?` | `Item[]` | 并发 |
| `file.tree` | C→S | `thread_id`, `workspace_id`, `path?` | `FileEntry[]` | 并发 |
| `file.read` | C→S | `thread_id`, `path`（服务端二次校验） | `{content, blob_id?}` | 并发 |
| `file.diff` | C→S | `thread_id`, `path` | `FileDiff`（hunks + 统计） | 并发 |
| `file.action` | C→S | `thread_id`, `path`, `action`: `revert`/`delete` | 触发审批；结果走 `approval.decision` + `file.tree` 刷新 | thread |
| `capabilities.list` | C→S | — | 能力集 | 并发 |
| `approval.resolve` | C→S | `ticket`, `decision`, `grant?`, `writable?` | — | thread |
| `server.request/approval` | S→C | `ApprovalRequest` | 等待 `approval.resolve` | — |
| `server.request/scope` | S→C | `ScopeRequest` | 等待 `approval.resolve` | — |

**幂等**：`client_message_id` 在 thread 内唯一，重复提交返回同一 `turn_id`，不重复执行。

**实现状态（2026-12-24）**：`turn.edit` 落地为「中断旧轮 + 用 `edit:<old_turn_id>` 幂等键启动替代轮」，旧轮保留 cancelled 审计记录；`file.read` / `file.diff` / `file.action` / `skill.list` 已真实实现，能力位 `workspaces=true` / `files=true`；`background.list` 与 `scope/grant.list` 仍为兼容空列表占位（能力位 `background=false`，无真实后台任务系统，新客户端不要依赖）。

---

## 4. 通知

```
turn.started        { thread_id, turn_id, model, reasoning, context_used_tokens, context_limit, context_breakdown, policy_digest }
turn.completed      { thread_id, turn_id, usage, finish_reason }
item/started        { thread_id, turn_id, item_id, item_type }
item/delta          { thread_id, turn_id, item_id, delta }
item/completed      { thread_id, turn_id, item_id, payload }
approval.decision   { thread_id, turn_id, ticket, allow, decided_by }
scope.granted       { thread_id, path, grant, expires_at, ticket, sandbox_visible }
scope.denied        { thread_id, path, reason }
scope.revoked       { thread_id, path, by }
thread.state        { thread_id, state, reason }
background.task     { thread_id, task_id, turn_id, title, state, progress?, started_at, finished_at? }
                    # 后台任务增量推送；state: running|completed|failed|cancelled
error               { thread_id?, message, recoverable }
heartbeat           {}                                    # 15s；45s 未收到视为失联
```

`item_type`：`user_message` / `assistant_message` / `reasoning` / `tool_call` / `tool_result` / `file_change` / `approval` / `scope_grant` / `sub_agent` / `final`。

---

## 5. 数据对象

### 5.1 Thread / Turn / Item

```jsonc
{
  "id": "th_abc",
  "title": "审查 retry 逻辑",         // 左侧会话列表显示名
  "workspace_id": "ws_main",         // 归属工作区（侧栏按此分组，一个工作区多个会话）
  "pinned": false,                   // 置顶会话在工作区内排前
  "workspaces": [
    {"id":"ws_main","path":"/home/me/repo","label":"repo","primary":true,"writable":true,"sensitive":false,"pinned":false}
  ],
  "model": "deepseek-v4.1-flash",
  "reasoning": "medium",      // minimal|low|medium|high（当前模型支持的档位）
  "permission": "default",    // read-only|default|auto|full（会话框下方权限选择）
  "branch": "feat_zyl_agent", // worktree 分支，显示在会话框下方
  "worktree": "worktrees/feat_zyl_agent",
  "context_used_tokens": 18400, "context_limit": 120000,
  "context_breakdown": {"system": 920, "tools": 2576, "messages": 12512, "mcp": 1840, "skills": 552},
  "policy_digest": "sha256:...",
  "state": "idle",             // idle|running|waiting_approval|completed|failed|cancelled
  "created_at": "...", "updated_at": "..."
}
```

`context_breakdown` 是上下文弹层（点会话框下方 `18.4k / 120k`）的数据源，各项为 token 数：系统提示词 / 工具及子智能体 / 对话消息 / 连接器及 MCP / 技能；`context_limit` 可由会话框弹层里的长度滑块按 `turn.start.context_limit` 会话级覆盖（128K 标准 / 256K 长 / 1M 超长），不写配置。

`Item`：`{id, cursor, thread_id, turn_id, run_id, seq, type, status, payload}`。
`cursor` 在 thread 内单调递增，断线续传的唯一游标。

### 5.2 Workspace / ExternalGrant

```jsonc
Workspace      {id, path, label, primary, writable, sensitive, pinned}
ExternalGrant  {key, path, label, writable, grant, ticket, decided_by, expires_at?}
                grant: once|session|always(30d)；默认 writable=false
```

侧栏排序：工作区按 `pinned=true` 优先、其余保持注册顺序；同一工作区内会话同样 `pinned=true` 优先、其余保持创建顺序。

**技能列表（`skill.list`）**：返回已加载技能索引，只含 validated/trusted（与 `internal/skills.Catalog` 一致），draft/deprecated 不下发。输入 `/` 唤起本地筛选菜单，选中后把 `/<name> ` 插入输入框，`turn.start.input` 原样带给 daemon（技能调用仍由服务端按 prompt 规则处理，前端不直接执行技能）。

```jsonc
SkillInfo {name, version, status, description, source?}
           status: validated|trusted；source: workspace|user|global（可选，仅用于展示）
```

### 5.3 后台任务

`turn.start(background=true)` 让任务在本 thread 的**独立 turn** 里跑，不占用前台输入框。后台任务与前台共享事件日志但各自有 `turn_id`，UI 以悬浮条聚合（数量徽章 + 向上展开平铺）。

```jsonc
// background.list result / background.task payload
{ "task_id": "bg_1", "turn_id": "tu_9", "title": "审查 retry 逻辑",
  "state": "running", "progress": 0.6, "started_at": "..." }
```

- **停止后台任务**：`turn.cancel(thread_id, turn_id)` 带后台任务的 `turn_id`。停止是**显式动作**——断线、切会话、收起悬浮条都不等于停止；只有这个调用才把 state 置 `cancelled`。UI 在每张后台任务卡上放停止按钮。
- 后台任务也可被 `turn.steer`（追加指令）。
- `client_message_id` 同样保证幂等；重连用 `background.list` 补状态，不靠 UI 内存。

### 5.4 用量 / 监控 / 审计

三个只读视图，数据来自现有事实源，**不新增记录路径**：

```jsonc
// usage.summary —— 对齐 schema.Usage 字段
{ "range": "24h",
  "total": {"prompt_tokens":0,"completion_tokens":0,"total_tokens":0,"cached_tokens":0},
  "cache_hit_rate": 0.0,
  "by_model": [{"model":"deepseek-v4.1-flash","total_tokens":0,"calls":0}],
  "trend": [{"bucket":"2026-12-17T20:00Z","total_tokens":0,"cached_tokens":0}] }

// monitor.snapshot
{ "threads_active": 2, "background_running": 1,
  "tools": [{"name":"exec","calls":12,"avg_ms":340,"errors":1}],
  "system": {"data_dir":"...","backend":"local","uptime_s":3600} }

// audit.list —— 对齐 policy.AuditEvent + calls.jsonl
{ "id":"...", "at":"...", "kind":"approval.decision"|"tool.call"|"scope.grant",
  "tool":"delete", "category":"delete", "level":"medium", "scope":"workspace",
  "targets":[], "allow":true, "decided_by":"human(remote)", "grant":"once", "reason":"" }
```

成本估算由前端按模型单价表计算（可配置），daemon 只报 token，不嵌入价格——避免价格变更要改协议。

### 5.5 设置（config.get / config.set）

**凭据铁律**：`ConfigView` 里**永不出现 api_key 明文**，只有 `key_source`（`config/env/envfile/none`）与脱敏尾号。改凭据必须回 daemon 侧（`config.local.json` / env 文件），不提供 `config.set` 路径——防止密钥经客户端/日志外泄（D8）。

```jsonc
// config.get result —— 脱敏视图
{
  "default_model": "deepseek-v4.1-flash",
  "models": [
    {"id":"deepseek-v4.1-flash","label":"DeepSeek V4.1 Flash","provider":"deepseek",
     "context_limit":120000,"reasoning":["low","medium","high"],"default_reasoning":"medium"},
    {"id":"deepseek-v4.1-pro","label":"DeepSeek V4.1 Pro","provider":"deepseek",
     "context_limit":200000,"reasoning":["low","medium","high"],"default_reasoning":"high"}
  ],
  "default_reasoning": "medium",
  "permission_mode": "default",
  "temperature": 0.2, "web_search": "deepseek",
  "max_steps": 16, "context_limit": 120000, "compact_at_tokens": 96000,
  "tool_result_chars": 6000, "memory_budget_chars": 6000,
  "sandbox_backend": "local", "sandbox_available": ["local","namespaces","microvm"],
  "auto_approve": false, "data_dir": "runlog/ai-agent/var",
  "credentials": {"configured": true, "key_source": "env", "masked_tail": "…4f2a"}
}

// config.set params —— 仅白名单字段，服务端校验后原子写入
{ "temperature": 0.3, "max_steps": 20, "default_model": "deepseek-v4.1-pro",
  "models": [ /* 至少 1 个，id 唯一 */ ], "default_reasoning": "high", "permission_mode": "default" }
```

- 可写白名单：`default_model` / `models` / `default_reasoning` / `permission_mode` / `temperature` / `web_search` / `max_steps` / `context_limit` / `compact_at_tokens` / `tool_result_chars` / `memory_budget_chars` / `auto_approve` / `sandbox_backend`。
- `models` 服务端校验：至少 1 条、`id` 唯一、`reasoning` 非空、`default_reasoning` 属于该模型支持的档位、`default_model` 必须存在于 `models`；不通过则整体拒绝，不做部分写入。
- **会话选择不落配置**：会话框下方的模型/推理强度/权限只是**会话级选择**，随 `turn.start` 的 `model` / `reasoning` / `permission` 传给 daemon；改默认值走设置页 `config.set`。
- **不可写**：`base_url` / 所有路径 / 凭据 / 策略规则——这些改动影响面大，走 daemon 配置文件 + 重启。
- `sandbox_backend` 只能从 `sandbox_available`（按平台 capabilities）里选；不可用时服务端拒绝，不静默降级。
- `auto_approve=true` 是高危开关，客户端必须二次确认弹窗，服务端在审计日志记录 `decided_by=config`。

### 5.6 文件查看与操作

```jsonc
// file.diff result
{ "path": "cmd/harness/retry.go", "additions": 28, "deletions": 2,
  "hunks": [
    {"header": "@@ -12,6 +12,8 @@", "lines": [" context", "-old line", "+new line"]}
  ],
  "truncated": false }

// file.action params —— 只发意图，服务端照常走 policy 授权链
{ "thread_id": "...", "path": "cmd/harness/retry.go", "action": "revert" }
```

**安全边界**：`file.action` 的删除/撤销在服务端仍是 `delete` / `write` 工具调用，必须过 `Scopes` + `AssessFile` + `policy.Engine`，前端不得直接改文件。操作成功后服务端推 `file.tree` 刷新事件（新增通知 `file.tree.changed {thread_id}`），客户端据此重拉目录。

### 5.4 反向请求 payload

```jsonc
// server.request/approval
{
  "ticket": "sig.xxxx", "thread_id": "...", "turn_id": "...", "item_id": "...",
  "kind": "action",
  "request": {                         // 对齐 policy.Request
    "tool": "delete", "category": "delete", "level": "medium",
    "scope": "workspace", "targets": ["src/x.go"], "reversible": false,
    "summary": "delete src/x.go?", "details": ["not reversible"], "preview": "..."
  },
  "expires_at": "..."
}

// server.request/scope
{
  "ticket": "sig.yyyy", "thread_id": "...", "turn_id": "...",
  "kind": "scope",
  "path": "/etc/hosts", "operation": "read", "suggest": "file",
  "sandbox_visible": false, "expires_at": "..."
}

// approval.resolve（客户端回）
{
  "ticket": "sig.xxxx",
  "decision": "allow",                 // allow|deny
  "grant": "session",                  // once|session|always，可省略=once
  "writable": false                    // 仅 kind=scope 有意义，默认 false
}
```

---

## 6. 断线续传（顺序硬约束）

1. `initialize` / 订阅权限校验；
2. 回放 `cursor > after_cursor` 的历史 Item；
3. **重放该 thread 所有未过期、未解决的反向请求**（同一 ticket，幂等）——审批与 scope 请求都要；
4. 发送 thread 状态快照 + token 用量 + active turn 信息；
5. 注册实时订阅。

顺序错会出现审批卡片消失或 final 重复。

---

## 7. 错误码

| code | 含义 |
| --- | --- |
| `-32000` | protocol_version 不兼容 |
| `-32001` | thread not found |
| `-32002` | not initialized |
| `-32003` | path outside allowed scopes |
| `-32004` | ticket invalid / expired / already used |
| `-32005` | lease conflict（同一 thread 已被另一个 owner 接管） |
| `-32600` | invalid request |

---

## 8. v1 冻结范围（不做什么）

- 不做云执行、不做多租户、不做远程中继（v2+）。
- 不做 `@label/path` 显式定位语法（用绝对路径消歧）。
- 不做会话中途增删工作区（走 D12 外部授权）。
- 不做文件写入/命令执行的通用前端动词（前端只能发窄动词）。
