# 功能差分：harness vs OpenClaw（通用个人助手基线）

> 日期：2026-12-21 · 范围：`cmd/harness`（CLI）+ `cmd/harnessd` + Web 客户端
> 参照对象：OpenClaw（开源个人 AI 助手，渠道入口 + 工具执行 + 自动化 + Gateway）
> 参考来源：OpenClaw 仓库 `src/cron/`、`src/channels/` 模块结构与官方文档（Feishu 渠道、Automations/Cron、Payloads）

## 1. 一句话结论

**执行内核（执行面）已经基本对齐，缺的是"入口面 / 自动化面"。**

- 已具备：agent loop、工具集、记忆、skills、MCP（stdio）、策略/审批、沙箱、流式输出、`harnessd` 常驻服务 + Web/CLI 薄客户端、只读观测（用量/监控/审计）。
- 主要缺口：
  1. **定时任务（Automations）**：没有任何持久化调度器。`internal/sched` 只是 run 内的 DAG 调度，不是时间调度。
  2. **消息通道（Channels）**：没有通道抽象，也没有飞书/Telegram 等机器人接入；目前入口只有 CLI REPL 和本机 WebSocket。
  3. **事件入口**：只有 `127.0.0.1:19380/ws`，没有 HTTP Webhook / Hook 入口。
  4. **主动行为**：没有 heartbeat / 定时唤醒。
  5. **真实后台任务**：`background.list` 仍是返回 `[]` 的占位。
  6. **daemon 与常驻需求的冲突**：现有"无连接 + 无 turn → 30 分钟空闲退出"模型会在无人打开页面时杀掉进程，定时任务和消息通道无法存活。

## 2. 六层能力对照

| 层 | OpenClaw | 本仓库现状 | 差距 |
| --- | --- | --- | --- |
| 入口 · Channels | WhatsApp / Telegram / Discord / Slack / Feishu 插件，WebChat | CLI REPL、Web WS（`?transport=ws`） | 无任何 IM 通道，无通道抽象/插件 |
| 入口 · 自动化 | Automations（at / every / cron）、Webhooks、Hooks、Gmail Pub/Sub | 无 | 全缺；`internal/sched` 仅 DAG |
| 控制平面 · Gateway | WS + HTTP、鉴权/pairing、sessionKey 路由、事件广播 | `harnessd`：WS + JSON-RPC 2.0、租约 TTL、空闲退出、Origin 校验 | 无 HTTP 路由、无 token/pairing、无 sessionKey 路由 |
| 执行平面 · Agent | run/attempt、lane/queue、流式、子 agent | `loop.Engine`、`SessionStore`、`turn.start/steer/cancel`、SSE 流式 | 缺 `turn.edit`、真实后台任务、daemon 侧 spawn/worktree |
| 能力 · Tools | Files/Exec/Web/Browser/Message/Cron/TTS/Image/Canvas/Nodes + MCP | read/write/edit/list/search/move/delete/exec/finish/read_blob、memory_note/recall、read_skill、create_tool、MCP stdio、服务端 web search | 缺 browser、媒体/视觉/TTS、通道 message 工具、远程 MCP（HTTP/SSE）、cron 工具 |
| 数据层 | sessions、media、cron store、config、审计 | `var/runs`、`memory/` MD+索引、`calls.jsonl`、approvals、`config.local.json` | 缺定时任务库/运行历史、通道会话绑定与去重库、媒体存储 |

## 3. 定时任务：缺什么

OpenClaw 的 Automations（`src/cron/`）包含：任务持久化、调度（`at` 一次性 / `every` 间隔 / `cron` 表达式 + 时区）、运行历史、隔离会话、投递（渠道 / webhook / 不投递）、失败重试与告警、手动运行、版本 CAS 更新。

本仓库对应缺口：

- [ ] **任务模型与存储**：`Job`（schedule / payload / session / delivery / revision / next_run_at），追加式 JSONL + 运行历史；无
- [ ] **调度器**：`harnessd` 内定时扫描到期任务，按 `next_run_at` 唤醒；无（`internal/sched` 是 DAG 任务并发调度，不可复用为时间调度）
- [ ] **payload 类型**：agent turn（isolated/main/current/session）、system event、shell command、脚本；无
- [ ] **隔离会话语义**：每次运行独立 `cron:<jobId>` 会话，或复用指定会话；无
- [ ] **无人值守契约**：无人审批时的策略（低风险自动放行 / 其余 fail-closed，记失败而非阻塞）；无
- [ ] **投递**：结果回发到指定渠道会话、webhook 或静默；无
- [ ] **可靠性**：错过的运行如何处理（补跑/跳过）、重试退避、连续失败告警、时区/DST、单实例防重入；无
- [ ] **可观测**：运行历史查询、`audit`/`calls` 记录、监控页展示；无
- [ ] **入口**：CLI 管理命令、协议方法 `automation.*`、给模型用的 `cron` 工具、Web 页面；无

### 建议落地设计（贴合现有架构）

- 新包 `internal/automation`：
  - `Job{ID, Name, Enabled, Schedule, Payload, Session, Delivery, Revision, NextRunAt, LastRunAt, CreatedAt, UpdatedAt}`
  - `Schedule{Kind: at|every|cron, At, EverySeconds, Expr, TZ}`
  - `Payload{Kind: agent_turn|system_event|command|script, Text, Argv, Command, Model, Thinking, ToolsAllow}`
  - `Session{Kind: isolated|main|custom, Key}`
  - `Delivery{Mode: none|channel|webhook, Channel, Target}`
- 存储（沿用现有事实源约定，全部落 `data-dir`）：
  - `<data-dir>/automations/jobs.jsonl`：追加式 revision 记录（更新写新版本，读时取最新；`--expected-revision` 做 CAS）
  - `<data-dir>/automations/runs.jsonl`：每次运行一行（run_id / job_id / trigger / status / started_at / finished_at / output / error）
  - 每次运行的 agent 事件继续复用既有 `var/runs/<runID>` 事实源
- 调度器挂在 `harnessd`：ticker（1s 粒度）计算最近到期任务；触发时先持久化 `running` 再执行，结束后写回 `next_run_at`，用 `(job_id, scheduled_slot)` 去重防重复触发。
- 执行复用：
  - `agent_turn`：复用 `engine.RealRunner` + `SessionStore`，为每个 job 绑定/创建专用 thread，`turn.start` 等价的内部调用；无人值守时审批策略走 `policy` 自动档或直接拒绝。
  - `command`：复用沙箱 `ArgvRunner`，带超时与输出截断。
- **生命周期前置改动**：`Server.evaluateIdle` 目前只看 `conns / activeTurns / leases`。需要新增"系统 pin"（启用中的定时任务或已连接的消息通道持有 pin），有 pin 时永不因空闲退出；`-idle-timeout` 语义收窄为"无任何客户端、无任务、无通道时"。
- 协议与 CLI：
  - `automation.list/create/update/remove/enable/disable/run/runs`，通知 `automation.run`；能力位 `automations`
  - `harness automations add|list|show|edit|enable|disable|run|runs|remove`（`cron` 作别名）
  - 后续加 `cron` 工具让模型能创建提醒/周期任务（需审批）。

## 4. 消息模块（飞书机器人）：缺什么

OpenClaw 的通道层是插件式抽象：统一入站事件 → 路由（sessionKey）→ 会话队列 → Agent → 出站回复；飞书渠道特性包括 App ID/Secret 鉴权、默认 WebSocket 长连接（无需公网回调）、DM/群聊访问控制与 @ 触发、流式卡片回复、话题/线程回复、消息去重与持久化入站。

本仓库对应缺口：

- [ ] **通道抽象**：`internal/channel` 接口（Start/Stop/Send、入站归一化、能力声明、健康状态）；无
- [ ] **飞书适配器**：无
  - 鉴权：`tenant_access_token`（App ID + App Secret）
  - 入站：默认长连接（WebSocket 事件订阅，`im.message.receive_v1`）；可选 Webhook 模式（`/feishu/events`，需 challenge / 验签 / 解密）
  - 出站：`im/v1/messages` 回复/发送；文本、富文本/卡片、图片/文件
  - 消息类型：text、post（富文本）、image、file、@ 提及解析
- [ ] **会话路由**：`sessionKey = channel + account + chat_id (+ thread_id) (+ sender for DM)` → `th_` 映射与持久化；群聊共享/按人隔离策略；无
- [ ] **访问控制**：DM pairing/白名单、群白名单、@ 才响应、忽略机器人自身消息；无
- [ ] **入站可靠性**：按 `event_id`/`message_id` 去重、3 秒内 ack、异步处理、重启恢复；无
- [ ] **回复投递**：回复到原消息/话题、长文本分片、流式卡片更新（节流）、失败降级纯文本重发；无
- [ ] **审批桥接**：`server.request/approval` 在聊天里发审批卡片/文本（`y / s / a`，可映射 `grant`），回调 `approval.resolve`；超时 fail-closed；无
- [ ] **媒体**：入站图片/文件下载到 blob 存储、出站上传发送、图片理解；无
- [ ] **控制命令**：`/status /model /reset /followup` 映射到现有能力（`/followup` 即 `turn.steer`）；无
- [ ] **多账号 / 多用户**：多账号配置、按用户独立工作区；无
- [ ] **生命周期与观测**：通道随 daemon 启动并持有 pin、断线重连退避、状态进 `monitor.snapshot`、凭据不出 `config.get`；无

### 建议落地设计

- 新包 `internal/channel`：
  - `InboundMessage{Channel, AccountID, ChatID, ThreadID, MessageID, SenderID, SenderName, Text, MentionsBot, Attachments, Raw}`
  - `OutboundMessage{ChatID, ThreadID, ReplyTo, Text, Card, Files}`
  - `Channel` 接口 + `Manager`（启动/停止/健康/路由绑定/去重/投递）
- 飞书实现在 `internal/channel/feishu`。长连接 + 事件解密 + token 刷新用官方 Go SDK（`github.com/larksuite/oapi-sdk-go/v3`）最省成本，把依赖隔离在该包内；若坚持零新依赖，则需自行实现 WS 帧协议与 HTTP 客户端，成本高，不推荐作为第一版。
- 配置示例（secrets 只走 config/env，不经协议回传）：
  ```json
  {
    "channels": {
      "feishu": {
        "enabled": true,
        "accounts": [
          {
            "id": "feishu-main",
            "app_id": "cli_xxx",
            "app_secret_env": "FEISHU_APP_SECRET",
            "domain": "feishu",
            "dm_policy": "pairing",
            "group_policy": "allowlist",
            "group_allowlist": ["oc_xxx"],
            "require_mention": true,
            "streaming": true
          }
        ]
      }
    }
  }
  ```
- 入站链路：飞书事件 → 去重（`event_id`）→ 3s 内 ack → `sessionKey` 查绑定 thread（无则创建）→ 等价 `turn.start`（`client_message_id = message_id`）→ 订阅 `item/delta` → 流式编辑卡片（如 500ms 节流）→ `turn.completed` 后定稿。
- 出站链路：结果/审批/通知统一走 `Delivery`；失败重试 + 分片；凭据不进事件与日志。
- 协议/CLI：`channel.list` / `channel.status`（脱敏）；CLI `harness channels list|status|test`；`monitor.snapshot` 增加通道在线状态。

## 5. 其他通用能力缺口

| 缺口 | 现状 | 建议 |
| --- | --- | --- |
| HTTP Webhook / Hook 入口 | `harnessd` 只有 `/ws` 升级，无 HTTP 路由 | 加 HTTP mux：`POST /hooks/wake`、`POST /hooks/agent`，token 鉴权；作为定时任务之外的事件入口 |
| Heartbeat / 主动唤醒 | 无 | 用内置周期性 automation 实现，不单独造机制（OpenClaw 也已并入 automations） |
| 真实后台任务 | `background.list` 固定返回 `[]`；exec 为同步 | 增加后台作业注册表（job_id / 输出流 / cancel），补 `background.*` 事件与 `background.list` |
| 协议收尾 | `turn.edit` 仅常量未实现；`file.read`/`file.diff`/`file.action` 未分发；`scope/grant.list` 返回 `[]`；`skill.list` 返回 `[]` | 逐个补齐或从协议表删除；`harnessd` 能力位补 `Workspaces/Files`（已有 `workspace.*`、`file.tree` 实现） |
| daemon 装配差集 | `assembly.go` 注释明确未搬：`spawn_agent`、microVM/jail 后端、`policy.json` 规则/授权、服务端 web_search | 按使用频率补齐；定时任务依赖的命令/工具策略需要先对齐 |
| 浏览器自动化 | 无 | 优先走 Playwright MCP，不写内置 browser 内核 |
| 媒体 / 视觉 / TTS | 无 | 依赖 provider 能力，P2；飞书图片/文件收发属通道 P1 |
| 远程访问与鉴权 | 只监听回环 + Origin 校验，无 token | 通道接入后仍然只监听回环；远程访问另设 token/pairing，不做公网暴露 |
| 工具集对照 | 缺 message（主动发消息）、cron、browser、TTS、image | `cron` / `message` 工具随本次两块能力一起做；其余排后 |

## 6. 建议优先级

### P0（先动地基，再上两块新能力）

1. **daemon 生命周期**：增加系统 pin（automations / channels 持有），解决空闲退出杀进程；`idle-timeout` 只在无 pin 时生效。
2. **定时任务 MVP**：`internal/automation` 存储 + `at`/`every`/`cron` 调度 + `agent_turn`（隔离）/`command` 负载 + 运行历史 + CLI + 审计。
3. **飞书通道 MVP**：通道接口 + 飞书长连接收发文本 + 路由到 thread + `event_id` 去重 + 白名单 + 流式卡片回复。
4. **协议存根清理**：`turn.edit`、`file.diff`/`file.action`、`background.list`、`skill.list`、能力位修正。

### P1

- 定时任务投递到渠道 / 失败告警 / 错过的运行策略
- 审批桥接到飞书（卡片按钮或回复 `y/s/a`）
- 通知型工具 `cron` / `message`
- HTTP Webhook 入口与 heartbeat（基于 automation）
- 真实后台任务与输出流
- daemon 装配补齐（policy 规则、subagent）

### P2

- 更多通道（Telegram 优先，接入最简单，可用来先验证通道抽象）
- 媒体/图片理解/出站文件
- 浏览器自动化（Playwright MCP）、TTS
- 远程访问与多用户鉴权

## 7. 与 OpenClaw 的取舍

1. **不做多通道插件生态**：先抽象 `internal/channel` + 飞书一个实现；Telegram 作为第二个验证。
2. **复用执行内核而非另起一套**：定时任务和通道都走现有 `SessionStore` / `turn.start` / `turn.steer` / 审批 / 审计；不要复制 OpenClaw 的 `isolated-agent` 独立运行时。
3. **调度器随 daemon 常驻**：单实例锁已有，天然避免多进程重复触发；不引入外部 cron 或数据库依赖。
4. **审批边界不放宽**：无人值守任务默认 fail-closed，只有低风险可逆操作按现有 `-auto` 规则放行。
5. **凭据纪律（D8）**：飞书 `app_secret`、token 只存在于 daemon 配置/env 与通道进程内，协议、日志、审计一律脱敏。
