# harnessd 架构方案（v1.0 · 定稿 2026-12-18）

> 状态：**方案定稿，进入实现**。本文回答两个问题：CLI 与网页端如何对齐、单任务执行器如何支撑多会话遥控。
> 契约来源：[`protocol-v1.md`](./protocol-v1.md) · [`web-client-architecture.md`](./web-client-architecture.md) · [`client-architecture-v0.1.md`](./client-architecture-v0.1.md)
> 配套实现：`cmd/harness`（单任务壳，保留）、`cmd/harnessd`（常驻服务，新增）、`internal/insight`（只读聚合，已完成）。

## 1. 一句话结论

**不是"每窗口一个 CLI"，而是"一个常驻 `harnessd` + N 个会话状态机 + M 个薄壳客户端"。**

`internal/` 里的执行内核（loop / tools / policy / llm / memory / sandbox）全部复用；新增代码只有三层：传输层、服务壳、协议方法表。CLI 保留为单任务执行器，同时也是 daemon 的一个 attach 客户端。

## 2. 差分：网页端能力分两类

网页端是 `harnessd` 的**遥控视图**，daemon 尚未实现（M1 待办）。能力盘点后分两类：

| 类别 | 能力 | 归属 | 处理 |
| --- | --- | --- | --- |
| 交互态 | thread / workspace / turn / 反向审批 / 事件流 / 后台任务 / 文件树 / 终端 | daemon 工程（M1–M5） | 本方案主体，分阶段实现 |
| 只读观测 | 用量 / 监控 / 审计 / 脱敏配置 | 可从事实源直接聚合 | **已完成**：`internal/insight` + CLI 四命令 |

已完成部分（2026-12-18）：`internal/insight`（calls.go / usage.go / monitor.go / audit.go / configview.go）+ CLI `-usage` / `-monitor` / `-audit` / `-config-show`（含 `-insight-json`）。WSL Go 1.22 下 build / test / vet 全绿，真实 runlog 跑通；凭据只回 `key_source` + `masked_tail`，明文永不输出。

## 3. 进程模型

```
浏览器 / CLI attach / 桌面壳（薄客户端，可多实例）
        │  JSON-RPC 2.0 over WS · protocol v1
        ▼
harnessd（一个常驻进程）
  ├─ Gateway       鉴权 · 心跳 · 租约 · 单实例锁
  ├─ Session Reg   thread_id → Session 状态机
  ├─ Protocol      方法表 · cursor · 幂等
  └─ Event Broker  反向审批 · 断线续传 · 事件扇出
        │
        ▼
执行内核（现有 internal/ 直接复用）
  loop / tools+policy / llm+router / memory+sandbox
        │
        ▼
事实源（不新增记录路径）
  events.jsonl / calls.jsonl / config / approvals
```

**为什么不是每窗口一个 CLI**：状态会分裂到各进程；审批反向请求路由不到正确窗口；断线后拿不回 cursor；多会话无法共享上下文与工具集。会话状态必须从"进程栈"搬到"堆对象 Session"，由 daemon 持有。

## 4. 生命周期：租约模型（定稿参数）

daemon 的生死由客户端租约决定，不设开机常驻。

### 4.1 状态机

```
无客户端 ──首个连接──▶ 运行中（N≥1 或 M≥1）
                          │
                          └─租约与活跃 turn 归零──▶ 空闲计时
                                                      │
                                          新租约到达 ─┤（取消退出）
                                                      └─超时──▶ flush + 退出
```

退出判定：`N = 有效租约数`，`M = 活跃 turn 数`。
- `N > 0 或 M > 0` → 保持运行。
- `N = 0 且 M = 0` → 空闲计时；计时内出现新租约则取消；超时则 flush 事件与未决审批后优雅退出。

### 4.2 定稿配置

| 参数 | 默认值 | 说明 |
| --- | --- | --- |
| `idle-timeout` | `30min` | N=0 且 M=0 后的空闲退出等待；`0` = 永不退出（显式常驻） |
| `lease-ttl` | `2min` | 客户端租约有效期；心跳 45s 续租，超时自动释放 |
| `listen` | `127.0.0.1:19380` | 只监听本机，不接公网（v1 不做远程中继） |
| `keepalive` | 可选 | `harness attach --keep` 显式持租约常驻 |

### 4.3 三类客户端形态

| 形态 | 租约行为 | 窗口全关后 |
| --- | --- | --- |
| Web 标签页 | 自动持有 + 心跳续租 | 关掉后等 30min，无新租约则退出 |
| CLI attach | 临时持有，断开即释放 | 立即释放该租约 |
| `attach --keep` | 显式常驻租约 | daemon 不退出，直到显式停止 |

### 4.4 防残留与防误杀的硬约束

1. **单实例**：pid 写 `data-dir/harnessd.pid` + 文件锁，防止多开；连不上时按 pid 判断存活并清理旧锁。
2. **状态先落盘再退**：退出前 flush 全部事件与未决审批快照到事实源，重启完整恢复（即协议 §6 断线续传）。
3. **活跃任务优先**：有 turn / 后台任务在跑时不退出。
4. **租约 TTL**：防客户端崩溃 / 网络闪断导致租约泄漏——心跳 45s 续租，TTL 2min 自动释放。

### 4.5 取舍说明

有常驻客户端时 daemon 不自杀，这是设计意图。若担心忘记关页面导致 daemon 长期占用，可调小 `idle-timeout`；是否给 keepalive 加总时长上限（如 8h 强制续租确认）暂不做，等真实使用数据再定。

## 5. 分阶段开发点（按信息价值排序，每阶段可独立证伪）

| 阶段 | 开发点 | 新增 | 复用 |
| --- | --- | --- | --- |
| **M1 内核服务化** | 把 `main.go` 组合根的 runtime/toolset/agent 装配抽成可重入的 `engine.Session`，CLI 改为调用（行为不变） | `internal/engine/` | wiring.go / modes.go 全部逻辑 |
| **M1.5 传输与握手** | WS 监听、`initialize`、`capabilities.list`、帧编解码、单实例锁、租约与空闲退出 | `cmd/harnessd/`、`internal/protocol/` | insight 包、config |
| **M2 会话闭环**（最高价值切片） | `thread.create/list`、`turn.start`、`event.subscribe`、`item/delta`、`turn.completed`；先 fake provider 端到端跑通一轮 | 协议方法表 + Session | loop / event bus |
| **M3 审批与续传** | `server.request/approval`、ticket 租约、cursor 重放、断线 `resync` | Event Broker | policy.Authorizer、approvals store |
| **M4 数据页接入** | `usage.summary` / `monitor.snapshot` / `audit.list` / `config.get` 接协议 | 薄适配层 | `internal/insight` 直接上移 |
| **M5 其余窄动词** | `workspace.*`、`file.tree/diff/action`、`background.*`、`turn.steer/edit` | 协议层 | tools 授权链原样走 |

## 6. 激进架构师三段式（时间盒与决断点）

| # | 假设 H | 实验 E | 阈值 T | 决断日 |
| --- | --- | --- | --- | --- |
| H1 | 内核可无副作用服务化，CLI 行为不回归 | 抽 `engine.Session`，跑原有用例 + 手工 CLI 冒烟 | 全绿且单任务输出逐字一致 | 2026-12-19 |
| H2 | 网页端无需改造即可连真 daemon | M2 用 fake provider 跑一轮，`WsTransport` 对准 daemon | 时间线出现真实 `item/delta`、审批可答、`turn.completed` 到达 | 2026-12-20 |
| H3 | 断线续传不丢审批 | M3 注入断线，重连后重放 ticket | 无重复审批、cursor 无回退、final 不重复 | 2026-12-21 |

## 7. 失败封顶与红线

- **影响面隔离**：M1 / M1.5 只新增包与新二进制，`cmd/harness` 原路径不动；随时删掉 `cmd/harnessd` 回到纯 CLI，回滚 < 1 小时。
- **不碰红线**：不做资金 / 支付；凭据只在 daemon 侧，协议永不回传明文（D8）；v1 只监听 `127.0.0.1`，不做多租户 / 云执行。
- **止损信号**：H2 若协议字段对不上需要大改前端 → 停止，转稳健方案（先只做只读遥控，不做 turn 执行）。

## 8. 技术债登记

| 债 | 原因 | 利息 | 到期日 |
| --- | --- | --- | --- |
| daemon 首版单进程、无租约抢占 | 先验证链路 | 多客户端竞争同一 thread 时需人工协调 | M3 完成时 |
| `insight` 聚合与协议层可能重复 | 刻意先独立以验证 CLI | 两套口径需同步 | M4 上移后消除 |
| keepalive 无总时长上限 | 等真实使用数据 | 忘记关页面会长期占用 | 观察到实际影响后 |

## 9. 当前进度

- [x] 差分分析与方案定稿（本文）
- [x] CLI 只读观测命令（`internal/insight` + 四 flag）
- [x] M1.5 protocol 帧编解码（`internal/protocol`：JSON-RPC 2.0 帧、错误码、握手/能力集，带单测）
- [x] M1 engine 接缝（`internal/engine`：`Runner` 接口 + `FakeRunner` 占位，M2 换真实实现）
- [x] M1.5 harnessd 骨架（`cmd/harnessd` + `internal/daemon`：租约 TTL、空闲退出、单实例 pid 锁、优雅关闭）
- [x] M2 会话闭环（`internal/engine/session.go` 会话状态机 + `internal/daemon/methods.go` 方法表 + `internal/daemon/ws.go` WebSocket 适配）
- [x] M2 真实执行内核（`internal/engine/real.go` RealRunner：real loop + 内置工具 + local 沙箱 + 事件桥接；替换 FakeRunner）
- [x] M3 审批与续传（`internal/daemon/approval.go` 远程审批代理 + `approval.resolve` + ticket 重放 + 断线续传）
- [x] M4 数据页接入（`internal/daemon/insight_methods.go` 把 `internal/insight` 接到 `usage.summary` / `monitor.snapshot`；`config.get` 注入真实脱敏视图；能力集打开 usage/monitor）
- [x] M4 后半（`audit.list` 接协议 + `internal/engine/assembly.go` 补全技能/MCP/记忆 + calls.jsonl 事实源闭环）
- [x] config.set 补齐（`internal/daemon/config_store.go` 白名单补丁 + 校验 + 原子写 `data-dir/config.local.json`；ConfigView 补 reasoning/permission/auto_approve 字段）——修复设置页"保存改动"无反应
- [x] M5 第一批（`turn.cancel` + `file.tree` 真实文件树 + `workspace.add/pin`）——解决 P2-3 债与空工作区树
- [x] M5 窄动词收尾（2026-12-24）：`turn.steer/edit`、`file.read/diff/action`、`skill.list` 真实实现；
  `background.list` / `scope/grant.list` 保持兼容空列表（能力位 `background=false`）。
  - `turn.steer`（2026-12-21）：运行中追加指令不中断当前轮——`engine.RealRunner.Steer` 把 instruction 写入该 turn 的消息流（loop 下一步 `prepareMessages` 读到），daemon `turnSteer` 分发 + 按 user_message item 进时间线。单测 `TestM5TurnSteer`。前端「提交 → 中断/追加」选择即用它。
  - `turn.edit`（2026-12-24）：取消旧 turn 并等其退出，再用 `edit:<old_turn_id>` 幂等键启动替代 turn；旧轮保留 cancelled 记录供审计。单测 `TestTurnEditCancelsAndReruns`。
  - `file.read/diff/action`（2026-12-24）：`internal/daemon/file_actions.go` 经 `tools.Scopes` 校验；diff 用 `git diff`（未跟踪文件按新增行生成）；action 走 `policy.AssessFile` + `ApprovalBroker`，审批通过后才执行 delete/revert，并推 `file.tree.changed`。单测 `TestFileReadAndRejectsTraversal` / `TestFileDiffUntrackedFile` / `TestFileActionDeleteRequiresApproval`。
- [x] daemon 系统 pin（2026-12-24）：`Server.Pin/Unpin/Pinned` + `IdleWatcher.Hold/Unhold`，任意 pin 存在时彻底暂停空闲倒计时；`-pin` flag 可启动常驻，定时任务/通道后续自行 Pin；`monitor.snapshot` 的 `system.pins` 可见。单测 `TestSystemPinPreventsIdleExit`。
- [x] 流式服务端工具上下文（2026-12-24）：`openai_stream.go` 逐片累积 `server_tool_calls` / `annotations` 写入 `schema.Message`，多轮原样回传；流式 400 直接降级重试并置位 `serverToolsOff`。单测 `TestOpenAIChatStreamPreservesServerToolContext` / `TestOpenAIChatStreamServerTools400Fallback`。

### 骨架验证记录（2026-12-18）

- `go build ./...` / `go test ./...` / `go vet`（新包）全绿，无 CLI 行为回归。
- `scripts/smoke-harnessd.sh` 端到端通过：
  - `initialize` 握手返回 protocol_version=1 + 能力集；
  - `capabilities.list` 正常；
  - 未知方法返回 `-32601`；
  - 空闲退出：`idle-timeout=1s` 无连接时进程自动结束；
  - 单实例锁：第二个 daemon 启动失败并打印已运行 pid。
- 骨架阶段能力集全部为 false（显式声明未实现），避免前端调用不存在的方法。

### M2 验证记录（2026-12-18 · H2 决断点）

- `go build ./...` / `go test ./...` / `go vet`（新包）全绿，CLI 无回归；前端 `npm run build` 通过。
- `scripts/smoke-harnessd.sh` 用**真实 WebSocket 客户端**（Python 手写 RFC6455 帧）端到端通过：
  - WS 升级握手 → `initialize`（threads/turns/events/config 能力为 true）；
  - `thread.create` → `event.subscribe` → `turn.start`；
  - 通知序列：`thread.state → turn.started → item/started → item/delta×N → item/completed → thread.state → turn.completed`；
  - 空闲退出与单实例锁仍然通过。
- **H2 判定：协议层达标（go）**——前端 `WsTransport` 与 daemon 在同一端口路径（19380/ws）、
  同一帧格式（JSONL over WS text frame）、同一通知序列上打通。浏览器逐帧点击由人工确认
  （当前环境无浏览器自动化工具）。
- 竞态修复：`turn.start` 的 `thread.state`/`turn.started` 通知改在 goroutine 内推送，
  保证 accepted 响应先于通知到达（前端按 id 匹配响应本不受影响，但先响应后通知更稳健）。

### 实现说明

- 传输层与协议层解耦：`internal/protocol` 只做帧，`internal/daemon.Conn` 是传输接口；
  当前实现 **WebSocket 适配**（`internal/daemon/ws.go`，标准库手写 RFC6455，文本帧 + JSONL，无外部依赖），
  与前端 `WsTransport` 的 `ws://127.0.0.1:19380/ws` 对齐。
- `internal/engine.Runner` 是服务化的接缝：`cmd/harness` 是 `package main` 无法被 daemon 导入，
  M2 用 `FakeRunner` 跑通协议与生命周期；**真实执行内核（复用 wiring.go 装配逻辑）尚待替换**，
  这是 M2 后半 / M4 的工作。
- `internal/engine/session.go` 是 daemon 持有的会话堆状态：thread 注册表 + 每 thread 的 items +
  单调 cursor + `client_message_id` 幂等，支撑断线续传（当前仅 item 回放，反向请求重放在 M3）。
- 首版 WS 不支持分片/二进制/扩展协议（v1 范围外）；单帧上限 8 MiB。

### 真实执行内核（2026-12-18 · M2 后半）

- `internal/engine/real.go` 的 `RealRunner` 用**真实 `loop.Engine`** 跑 turn：内置工具集（read/write/edit/list/search/move/delete/exec/finish）+ local 沙箱 + `event.Bus` 事件桥 + blob 外置；provider 由 daemon 按 config 注入（`-fake` 离线或真实模型）。
- `internal/engine/provider.go` 的 `BuildProvider` 与 CLI 的 buildProvider 同口径（fake / 多模型路由 / 单模型），重试收口到路由层。
- `harnessd` 新增 `-fake`/`-config`/`-dir` flag；凭据只在 daemon 侧解析（`ResolveAPIKeyWithFiles`），协议永不回传（D8）。
- **item/delta 口径**：`recordAssistant=true` 让 `LLMResponse` 事件带 `assistant.content`；`extractAssistantDelta` 统一兼容真实 loop 的 `assistant.content` 与 FakeRunner 的 `delta` 字段。默认 fake 脚本是 list→write→finish 工具链（无文本），故该场景无 delta；带文本的脚本化 provider 单测证明 delta 链路通。
- **债**：当前 delta 是"每步一条"粗粒度流式，非 token 级 SSE；token 级流式需 provider 层支持，等真实使用反馈再定。技能/MCP/记忆事实库已在 M4 后半补上（见下）；子 agent（spawn）/worktree 仍未装配，Runner 接口不变。
- 验证：`go build/test ./...` 全绿；`TestRealRunnerProducesAssistantDelta` 证明真实 loop 引擎产出 assistant 文本；WS 冒烟用真实内核跑通完整工具链闭环 + 空闲退出 + 单实例锁。

### M3 审批与续传（2026-12-18 · H3 决断点）

- `internal/daemon/approval.go` 的 `ApprovalBroker` 把 `policy.Engine.Ask` 桥接到协议：
  - 需要人工时发 `server.request/approval`（带 ticket + PolicyRequest），阻塞等 `approval.resolve`；
  - `approval.resolve(ticket, decision, grant)` 用**同一 ticket** 回（`id=ticket`），唤醒等待的 turn 并推 `approval.decision`；
  - ticket 有 TTL（默认 5min）、过期/取消自动 fail-closed；重复 resolve 返回 `-32004`。
- `RealRunner` 通过 `AuthorizerFactory` 注入远程审批桥：用 `policy.Engine` 包一层，规则/自动授权先判，只有真正需要人工的走远程桥。
- **断线续传**：`event.subscribe` 时重放该 thread 所有未过期未决 ticket（同 ticket 幂等，前端按 ticket 去重）；加上已有的 item cursor 回放，覆盖协议 §6 顺序约束的这两部分。
- 能力集新增 `approval=true`。
- `-fake-approve` 离线演示脚本（delete → finish）：预置 `approve-demo.txt`，供 M3 冒烟触发审批。
- 验证：`TestApprovalBroker*` 4 项（resolve/deny 幂等/重放/过期）、`TestM3ApprovalFlowThroughDaemon`、`TestM3TicketReplayOnSubscribe` 全通过；WS 冒烟（真实 socket）跑通 approval request → resolve(allow) → approval.decision → turn.completed。
- **H3 判定：达标（go）**——ticket 不丢、不重复审批、cursor 无回退、final 不重复（测试覆盖）。浏览器逐帧人工确认待做。

- **债**：`server.request/scope`（目录外授权）本轮未接，仍只有 action 审批；`scope/grant.revoke` 未实现。

### M4 数据页接入（2026-12-19 · usage / monitor）

- `internal/daemon/insight_methods.go` 把 `internal/insight` 的两个聚合函数接到协议方法，**daemon 与 CLI 共用同一批聚合逻辑、单一口径**（此前登记的"两套口径"债已消除）：
  - `usage.summary`：解析 `range`（24h/7d/all）→ `insight.UsageSummary` → 直接返回 `Summary`（total / cache_hit_rate / by_model / trend / estimated_cny / calls）。
  - `monitor.snapshot`：`insight.MonitorSnapshot` → 协议投射：`threads_active`/`background_running`/`tools` 保持顶层，`backend`/`uptime_s`/`data_dir`/`total_calls` 包进 `system` 对象（对齐前端 `types.ts` 的 `Record<string,string|number>` 与 `Object.entries(m.system)` 渲染）。
- **事实源注入**：`harnessd` 加载配置后调 `SetInsightSource(dataDir, backend, configView)`，`callsPath=data-dir/logs/calls.jsonl`；`config.get` 同步改为返回注入的真实脱敏视图（不再是默认配置），明文 api_key 仍不回传（D8）。
- 能力集新增 `usage=true` / `monitor=true`（`audit.list` 在 M4 后半补上）。
- 验证：`TestM4UsageSummary`（total 1200/400、by_model、cache_hit_rate≈0.4）、`TestM4MonitorSnapshot`（system 对象、tools、uptime_s）、`TestM4ConfigGetUsesInjectedView` 全通过；WS 冒烟用真实 calls.jsonl fixture 验证两方法返回真实聚合值。`go build/test ./...` + vet 全绿。
- **债**：`uptime_s` 用"事实源最早记录 → now"近似（CLI 离线语义），daemon 常驻后更准确的值应取进程启动时间，等真实使用反馈再定。

### M4 后半：audit.list + 内核完整装配（2026-12-19）

- **`audit.list` 接协议**：`insight_methods.go` 的 `auditList` 调 `insight.AuditList(calls, kind, limit)`；协议层补 `id`（schema required，前端 types.ts 也要求）——对 `at|kind|run_id|tool|reason` 取 sha256 前 8 字节，稳定幂等。能力集加 `audit=true`。
- **因果闭环（最高价值）**：此前 daemon 的 turn **不写 calls.jsonl**（bus 只有事件桥），数据页只能看到 CLI 的历史。现在 `RealRunner.Run` 每轮挂 `event.NewCallLogSink(data-dir/logs/calls.jsonl)` + `memory.NewRunJSONLStore(data-dir/runs/<turnID>/messages.jsonl)`，与 CLI 同约定；daemon 自己的活动进入事实源，usage/monitor/audit 能读到真数据。
- **`internal/engine/assembly.go` 可重入装配**：把 CLI `wiring.go` 里与 CLI 类型无关的三块搬到 daemon 侧复用：
  - 长期记忆：`memory.FactStore`（user/project/session 真源）+ `memory.Index`（派生索引）+ `note`/`recall` 工具 + 记忆快照注入 system prompt（预算同 CLI 6000）。
  - 可插拔能力：`skills.NewProvider` + `mcp.NewProvider` 走 `capability.Provider` 统一契约，工具注册 + prompt 段；构造时装配一次，Close 逆序释放。
  - 失败封顶：记忆与能力提供方装配失败只降级（记 warning），不阻塞 turn；只有 calls.jsonl sink 失败才报错（数据页依赖它）。
- **刻意不搬**（高风险，留后续）：spawn_agent、microVM/jail 后端、policy rules/grants（daemon 授权走 M3 远程审批桥）、web_search server tools。这些深度绑定 CLI 的 options/layout，强搬会把 daemon 拖进 CLI 类型系统。
- **测试隔离修复**：装配会从 CWD 解析默认 `memory/`，测试用 `config.Default()` 会污染包目录；新增 `isolatedCfg(t)` 与 m3_test 内联隔离，把 memory/skills/mcp 指向 `t.TempDir()`。已清理污染目录。
- 验证：`TestM4AuditList`（3 条审计、倒序、id、kind 过滤）、`TestRealRunnerWritesCallLog`（calls.jsonl + messages.jsonl 落盘）全通过；WS 冒烟 `ALL SMOKE PASSED`（M2+M3+M4，audit.list 返回 3 条带 id）；`go build/test ./...` + vet 全绿。
- **债**：`uptime_s` 仍为离线近似；MCP 提供方在 daemon 构造时装配一次（非每 turn 热重载），新增 MCP 服务器需重启 daemon；web_search 未接，system prompt 明确声明无联网工具。
- **当前边界（CR P2-3 已部分修复）**：`turn.cancel` 已在 M5 第一批实现（Server 维护 turnID→cancel 注册表，取消后经 RealRunner `result.Canceled` 推 `turn.completed(finish_reason=cancelled)`，注册表在 turn 收尾时清理）。**剩余**：连接断开时未主动取消该连接的进行中 turn（前端关闭页面不会中断后台 turn），且 `evaluateIdle()` 因 `activeTurns>0` 仍不退出——此场景留待后续切片。

### CR 修复记录（2026-12-19 · 代码评审 P1/P2）

- 评审报告：`.workbuddy/review/harnessd-m0-m4.md`（2 P1 / 3 P2 / 2 P3），已全部修复 P1+P2。
- **P1-1 幂等键**：`SessionStore.turns` 从全局 `client_message_id` 改为 `threadID+"\x00"+clientMessageID` 复合键，符合协议 §93「thread 内唯一」；跨 thread 同 id 不再静默吞掉第二个 turn。单测 `TestSessionStoreTurnIdempotencyScopedToThread`。
- **P1-2 CSWSH**：`ws.go upgrade()` 校验 Origin，仅放行 loopback（127.0.0.1/localhost/::1）与 `null`（file:// 前端），无 Origin 的非浏览器客户端放行；用 `url.Parse` 防 `127.0.0.1.evil.com` 前缀绕过。单测 `TestIsLoopbackOrigin`。
- **P2-1 审批审计落盘**：`RealRunner` 给 `policy.Engine` 加 `Audit` 回调，经 bus → `CallLogSink` 把每次授权决策写成 `approval.decision` 到 calls.jsonl；无人值守时也注入只带 Audit 的空壳 Engine（与原 fail-closed 行为一致）。断言并入 `TestM3ApprovalFlowThroughDaemon`。
- **P2-2 审批 context**：Ask 闭包捕获 `baseCtx`（原始 turn ctx）而非 `context.Background()`，turn 取消能中断审批等待；`baseCtx` 独立于 `runCtx` 避免闭包递归捕获。单测 `TestRealRunnerCancelInterruptsApproval`（取消后 2s 内返回）。

### config.set 补齐记录（2026-12-20 · 设置页"保存改动"无反应）

- **现象**：网页端设置页改参数点"保存改动"看似无反应——实际是 `config.set` 返回 `-32601 method not found`，错误只显示在底部小状态栏。前端 `client.ts` 一直在调，daemon 端只有常量无分发。
- **实现**：`internal/daemon/config_store.go` 的 `configStore`：
  - **白名单**：`configPatch` 13 个指针字段对齐协议 §5.5 与前端 `ConfigPatch`，多一个都不收；`api_key`/`base_url`/路径/策略规则经 `json.Unmarshal` 天然忽略，D8 铁律守住（实测塞 `api_key` 被静默丢弃，落盘无痕）。
  - **校验**：temperature∈[0,2]、各 int≥0、permission_mode/web_search/default_reasoning 白名单值、sandbox_backend 必须在 `sandbox_available` 内；models ≥1、id 唯一、reasoning 非空、default_reasoning 属该模型档位、default_model 必在 models。整体校验通过才写盘+改内存，无部分写入。
  - **原子写盘**：`<data-dir>/config.local.json`（0600，临时文件+rename），不污染 CLI 的 `-config` 文件；启动时 `load()` 叠加，重启后设置仍生效。
  - **ConfigView 补齐**：`insight.ConfigView`/`ModelView` 补 `reasoning`/`default_reasoning`/`permission_mode`/`auto_approve`/`sandbox_available`，ConfigSnapshot 给默认值（reasoning=medium、permission=default、sandbox 按平台 local[/namespaces]）。
- **验证**：`TestConfigSetUpdateAndPersist`（落盘 0600 + 重启恢复）、`TestConfigSetRejectsInvalidPatch`（9 种非法补丁全拒 + 无部分写入）、`TestConfigSetWhitelistDropsCredentialFields`、`TestConfigSetDispatch`；WS 实测 temperature 0.2→0.77、max_steps 16→22、非法值拒绝、api_key 不落盘。`go build/test ./...` + vet 全绿。

### 首条消息"发送无反应"修复（2026-12-20）

- **现象**：网页端首次打开（daemon 刚重启，thread.list 为空）在聊天框输入任务点"发送"，界面无任何反应。
- **根因**：daemon 的 `turnStart` 要求 thread 存在，否则返回 `-32001 thread not found`；前端 `initSession` 在 thread.list 为空时把 `activeThreadId` 设为 null，提交处理器直接 `void client.sendTurn(text)` 带 `thread_id: null` 被拒，错误被 void 吞掉且无 UI 提示。
- **修复**：`client/web/src/main.ts` 的 composer submit 处理器——若 `activeThreadId` 为空先 `await client.createThread()` 再 `sendTurn`；用 try/catch + toast 显示错误，失败时把文本还回输入框。typecheck + build 通过。
- **验证**：WS 复现修复后完整流程——thread.list 空 → 自动建 thread → turn.start 接受 → 通知序列到 turn.completed 全到达。
- **边界（债）**：daemon 的 session（thread/item/cursor）是内存态，重启即丢失；刷新页面后 thread.list 为空是预期行为，前端会自动建新 thread。若要跨重启保留会话，需把 SessionStore 持久化到 data-dir（M5+ 候选）。

### 连续消息 failed + 助手空输出修复（2026-12-20）

- **现象**：网页端第一条消息后，第二/三条全部 `thread.state → failed`，助手消息为空。
- **根因**：`FakeProvider` 用实例上的累加 `cursor` 消费有限脚本（默认 3 轮 list→write→finish）。CLI 每次运行新建 provider 无碍；daemon 常驻复用同一实例，第二条消息脚本耗尽 → `llm: fake script exhausted after 3 turns` → turn failed。
- **修复**：
  - `internal/llm/fake.go`：新增 `Reset()`（cursor/callSeq 归零）。
  - `internal/engine/real.go`：`Run()` 开头对 `r.provider` 做 `interface{ Reset() }` 类型断言并重置——只对脚本化 provider 生效，真实 provider 无影响。
  - `DefaultFakeScript` 每步加中文 `Content` 文本，使界面能看到流式 delta（此前只有工具调用，助手消息为空）。
- **验证**：`TestRealRunnerReusesProviderAcrossTurns`（同一 RealRunner 连跑 2 turn 均 finish）；WS 实测连发 3 条全部 `finish_reason=completed` tokens=480；连发 2 条各收到 3 段中文文本 delta。全量 build/test/vet 绿。

### M5 第一批实现记录（2026-12-20）

- **turn.cancel**（P2-3 债）：`Server.turnCancels map[turnID]context.CancelFunc`（受 s.mu 保护），turn.start 注册、goroutine defer 清理；`turnCancel` 调用 cancel 后由 turn 自身收尾推 `turn.completed(finish_reason=cancelled)`，不重复推通知；对已结束 turn 幂等返回 `cancelled=false`。单测 `TestM5TurnCancel`（blocking runner 验证真取消 + 注册表清理 + thread 状态 cancelled）。
- **file.tree**（真实文件树）：此前返回空数组。新 `internal/daemon/file_methods.go` 基于 `Config.WorkDir`（harnessd `-dir`）用 `tools.NewScopes` 安全解析路径（防目录穿越），`os.ReadDir` 列一层，返回前端 FileEntry 形状（name/path/kind/size/mode/workspace_id），目录在前、名字升序、过滤隐藏项。单测 `TestM5FileTree`（排序/过滤/字段）+ `TestM5FileTreeRejectsTraversal`。
- **workspace.add/pin**：`Server.workspaces` 全局注册表（默认 ws_main），`workspace.add` 校验路径存在且是目录、在 workDir 范围内，同路径幂等；`workspace.pin` 切换 pinned；`workspace.list` 改返回全局注册表。单测 `TestM5WorkspaceAddPinList` + `TestM5WorkspaceAddRejectsOutside`。
- **验证**：`go build/test ./...` + vet 全绿；WS 端到端实测 file.tree 列出真实目录、workspace.add/pin/list 往返、turn.cancel 幂等空转。
- **剩余 M5**：`file.diff/action`（需 git diff 数据源）、`background.*`（需后台任务调度）、`turn.steer/edit`（需 loop 中途干预支持）、`scope/grant.revoke`（目录外授权回退）、skill.list 真实技能列表。

### 切换真实模型（2026-12-20）

- **凭据来源**：WSL `/home/zouyilin/.config/ai-agent/env`（600 权限）含 `TOKEN_HUB_APIKEY`，`config.local.json` 用 `api_key_env=TOKEN_HUB_APIKEY` + `base_url=https://cn-api.tokenhub.com/v1` + `model=deepseek-v4.1-flash`。`BuildProvider` 经 `ResolveAPIKeyWithFiles(DefaultEnvFiles()...)` 读到，无需手动 export。
- **启动方式**：`harnessd -config config.local.json ...`（去掉 `-fake`）。CLI 冒烟先验证 key 有效、网关可达（"只回复两个字：收到" → 3664 tokens，网关对 server tools 命名冲突警告后自动重试成功）。
- **配置视图修复**：`insight.ConfigSnapshot` 原用 `ResolveAPIKey()`（只读进程环境）导致 daemon 能调用但界面显示"未配置"；改为 env 文件兜底 `ResolveAPIKeyWithFiles(DefaultEnvFiles()...)`，口径与 provider 一致。单模型配置（无 models 数组）时补一个 ModelView，避免前端模型下拉为空。
- **真实模型答案可见性**：真实模型用 `finish` 工具返回最终答案（summary → tool.result.content），不带 assistant.content，前端时间线助手消息为空。修复：`SessionStore.EmitItem` 加 `KindToolResult` 分支，当 `tool=="finish"` 且非空、本轮无文本时把 content 作为 assistant delta 推给前端（`appendAssistantDelta(..., onlyIfEmpty=true)` 避免重复）。单测 `TestSessionStoreFinishToolBecomesAssistantText`。
- **验证**：WS 端到端真实调用——config 显示 credential=true/models=1、turn.completed(finish_reason=completed, 3148 tokens)、assistant text="收到"。

### 流式输出 + 审计分组 + 原样展示（2026-12-20）

- **流式输出（token 级 SSE）**：
  - `internal/llm/llm.go` 加可选接口 `StreamingProvider{ChatStream(ctx,req,onDelta)}`；不实现的 provider 自动降级同步。
  - `internal/llm/openai_stream.go`：`OpenAI.ChatStream` 用 `stream=true` + SSE 解析，逐片回调 content delta，按 index 拼接 tool_calls 分片（含 finish），usage 从末尾 chunk 归一；非 SSE 响应报错让 loop 降级。`encodeRequestWithStream` 支持 stream 标志。
  - `internal/schema`：加 `KindLLMDelta`；`internal/loop`：检测 StreamingProvider，逐片 emit delta，失败降级同步 Chat（失败封顶）；`internal/engine/session.go`：`EmitItem` 把 delta 转 `item/delta`，用 `streamedTurns` 标记避免 KindLLMResponse 整段重复。
  - 实测真模型：85 个 delta 分片在 0.53s–0.96s 陆续到达，文本完整，无降级。
- **流式空框修复**：首个 delta 到达才建 item（前端 `item/started` 不再插入空 item，`item/delta` 在无 item 时创建），in_progress 从虚线框+光标块改为文本末尾小「运行中」标（`running-badge`）。
- **审计按对话分组**：`event.CallLogSink` 加 threadID（`NewCallLogSinkWithThread`），`RealRunner` 建 sink 时传 `req.ThreadID`；`insight.Call/AuditEntry` 加 `ThreadID` 透传；前端 `AuditEntry` 加 thread_id，审计页按 thread 分组（无 thread 归"其他/CLI 历史"）。
- **验证**：全量 build/test/vet 绿；WS 实测 audit.list 条目带 thread_id 且分组正确；真模型流式 85 分片。
