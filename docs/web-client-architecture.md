# Web 客户端架构总结（v0.1）

> 实现状态：协议契约（M0）+ 网页端骨架（M5 前置）已完成，默认跑 `MockTransport`，daemon 尚未接入。
> 相关文档：[技术方案与决策 `client-architecture-v0.1.md`](./client-architecture-v0.1.md) · [协议契约 `protocol-v1.md`](./protocol-v1.md) · [评审与修复记录 `review-web-v0.1.md`](./review-web-v0.1.md)

## 1. 定位

网页端是 **WSL 里 `harnessd` 的本机遥控视图**，不是第二个执行环境：

- 任务、文件、终端、审批都发生在 daemon 侧；浏览器只渲染事件、发指令、回答审批。
- 当前阶段不接真实 daemon：`Transport` 抽象下有两个实现——`MockTransport`（默认，可完整演示交互）与 `WsTransport`（JSONL over WebSocket，指向未来 Gateway）。
- 桌面客户端（Wails）与 Web 端共用同一套协议；网页端先做，用来把契约和交互压出来。

```
浏览器（client/web，Vite + TypeScript，无框架）
  ├─ main.ts        DOM 模板 / 分区渲染 / 事件绑定 / 下拉与弹层
  ├─ client.ts      HarnessClient：单 store（UiState）+ 协议状态机 + 重连续传
  ├─ transport.ts   Transport 接口：MockTransport / WsTransport（缓冲、退避重连）
  ├─ types.ts       与 api/protocol.schema.json 手工对齐的 TS 类型
  └─ style.css      Design Token（CSS 变量）+ 响应式断点
          │ JSON-RPC 2.0 over WebSocket / JSONL（协议 v1）
          ▼
WSL: harnessd（待 M1 实现）
  ├─ internal/protocol   协议类型与帧编解码
  ├─ internal/loop       事件源（events.jsonl 为事实源）
  ├─ internal/policy     Authorizer / Scopes / Grants
  └─ Gateway             单条多路复用流 + 会话 token
```

## 2. 分层与职责

| 层 | 文件 | 职责 | 不做什么 |
| --- | --- | --- | --- |
| 契约 | `docs/protocol-v1.md`、`api/protocol.schema.json` | 方法表、通知、数据对象、错误语义、JSON Schema（24 个 `$defs`） | 不绑定前端框架或存储实现 |
| 传输 | `client/web/src/transport.ts` | 帧收发；WS 半行缓冲、指数退避重连；mock 推演完整会话流程 | 不解析业务语义、不持有 UI 状态 |
| 状态机 | `client/web/src/client.ts` | `HarnessClient`：请求/响应匹配、超时、通知路由、线程过滤、审批生命周期、重连 `resync()`、配置与模型合并 | 不操作 DOM |
| 呈现 | `client/web/src/main.ts` | 左栏工作区/会话、时间线、审批、目录树、diff、终端、数据页、设置页；分区渲染与局部状态 | 不做安全决策、不直连文件系统 |
| 样式 | `client/web/src/style.css` | 深色主题变量、三栏网格、响应式（1150/920/640）、组件样式 | — |

依赖单向：`main.ts → client.ts → transport.ts → types.ts`。`types.ts` 最终由 schema 生成替代。

## 3. 协议核心约定（v1）

### 3.1 三原语

- **Thread**：会话。含 `title`、`workspace_id`（归属工作区）、`pinned`、`model`、`reasoning`、`permission`、`branch/worktree`、`context_*`、`state`。
- **Turn**：一轮执行。`turn.start` 只表示 accepted；结果全部走通知。
- **Item**：时间线条目，`cursor` 在 thread 内单调递增，是断线续传的唯一游标。

### 3.2 反向请求与审批

- 服务端发 `server.request/approval` / `server.request/scope`（带 `id = ticket`）。
- 客户端用 **同一个 `id`** 回 `method = approval.resolve`，不是回 `result`。
- `pendingTickets` 防重复提交；审批卡片按 `expires_at` 自动置灰；15s 无回执兜底解锁。
- `approvalWritable` 保存「同时允许写入」勾选草稿，重绘不丢。

### 3.3 事件与重连

- 通知带 `thread_id`；`HarnessClient` 用 `isOtherThread()` 过滤，避免多会话串台；`thread.state` 额外同步左栏状态点。
- 重连顺序：重新 `initialize` → `thread.list` 补状态 → `event.subscribe(after_cursor=lastCursor)` 续流。`needResync` 只在真实断线后置位，避免首次连接误触发。
- 断线时 pending 请求立即 reject 并清理超时计时器；重连后 `WsTransport` 回放队列。

### 3.4 工作区 / 会话 / 置顶

- `workspace.list` 返回全部工作区（侧栏分组用）；`workspace.add` / `workspace.pin` 管理；`thread.create` 带 `workspace_id`，`thread.pin` 置顶会话。
- 排序：置顶优先，其余保持原顺序（稳定排序）；侧栏支持按工作区折叠。
- 多工作目录与目录外授权沿用 `client-architecture-v0.1.md` 的 D11/D12：工作区在 `thread.create` 冻结；外部路径走同一个审批通道 + `external scope`，不写进 system prompt。

### 3.5 会话级选择与配置

- 模型 / 推理强度 / 权限 / 上下文长度是**会话级选择**，随 `turn.start`（`model`、`reasoning`、`permission`、`context_limit`）传给 daemon，不落配置。
- 设置页管理**全局默认**：`models[]`、`default_model`、`default_reasoning`、`permission_mode`、预算、沙箱等，走 `config.get/set` 白名单；保存时保留当前会话有效选择。
- **凭据铁律**：`ConfigView` 只返回 `configured / key_source / masked_tail`，api_key 明文永不经过客户端。

### 3.6 后台任务

- `turn.start(background=true)` 在独立 turn 运行；`background.task` 增量推送；UI 以输入框上方胶囊聚合，向上平铺，逐卡可停止（`turn.cancel(turn_id)`）。
- 停止是显式动作：断线、切会话、收起列表都不等于取消。

### 3.7 上下文用量

- `Thread.context_breakdown` 与 `turn.started` 提供 5 类 token（系统提示词 / 工具及子智能体 / 对话消息 / 连接器及 MCP / 技能）。
- 会话框下方胶囊显示 `used / limit`；点击弹层展示占比、堆叠条与 128K 标准 / 256K 长 / 1M 超长 三档滑块。

## 4. 前端状态与渲染

### 4.1 单一状态源

`HarnessClient.state: UiState` 是唯一可变状态，字段涵盖：连接态、线程/工作区/授权/文件树/审批/后台任务/会话设置/上下文/日志。所有变更通过 `patch()` 替换对应切片并广播。

### 4.2 分区增量渲染

- `render(s)` 对每个区域用**引用比较**决定是否重绘：侧栏、授权、时间线、文件树、日志互不牵连；后台 tick 不会重建时间线。
- 时间线内维护小范围局部状态：`approvalWritable`、滚动贴底判断（`nearBottom || grew`）、`searchQuery` 过滤态。
- 文件树保留 `scrollTop`、折叠态 `collapsed`；侧栏折叠态 `wsCollapsed`。
- 已知待优化：流式 `item/delta` 仍整段重建时间线，长会话需改 keyed 增量追加。

### 4.3 组件与交互约定

- **左栏**：工作区分组（折叠、置顶、添加工作区内联表单、每工作区 `＋` 新建会话）→ 目录外授权 → 事件日志。
- **中栏**：时间线（`role=log`）+ 内联审批卡片 + 文件 diff 覆盖层 + 终端抽屉 + 后台胶囊 + 会话输入卡片。
- **会话输入卡片**：下方工具条含 worktree 分支、权限/推理强度/模型自定义下拉（深色菜单 + 勾选 + 说明）、上下文胶囊与弹层、发送/后台/追加/修改/中断。
- **右栏**：项目目录树（`role=tree`、键盘可达），变更带 `+N−N`，点文件看 diff，hover 行内操作；操作只发意图，服务端二次校验。
- **数据页**：用量（token、缓存命中率、成本、趋势、按模型）、监控、审计（只读，不新增记录路径）、设置。
- **响应式**：`--left/--right` 变量驱动；≤1150 收缩、≤920 左栏变抽屉（☰/点外部关闭）、右栏默认收起可覆盖展开、≤640 单列化。

## 5. 安全边界

| 项 | 做法 |
| --- | --- |
| XSS | 所有模板插值经 `esc()`；CSP meta（`default-src 'self'` 等）作为第二道防线 |
| 凭据 | 不进前端包、不在协议返回明文；改密钥只能回 daemon 侧 |
| 权限 | 前端不直接读写文件/执行命令；`file.action`、外部路径授权均走服务端审批链 |
| 会话 token / 发送者白名单 | 方案 D6/D8 + M6 落实；当前 dev 仅监听 `127.0.0.1` |
| 错误处理 | 断线 reject pending；请求 30s 超时；审批 15s 兜底；加载失败可重试 |

## 6. 仓库与构建

- 同仓库多目录：主 module（内核 + 未来 `cmd/harnessd`，纯 Go）+ `client/web/`（独立 npm 项目）+ 未来 `client/desktop/`（独立 go.mod，Wails/CGO 隔离）。
- 契约真源：`api/protocol.schema.json`；文档：`docs/protocol-v1.md`。
- 构建：`cd client/web && npm run build`（`tsc --noEmit` + Vite），产物 `dist/` 由 daemon `go:embed`；`dist/`、`node_modules/` 已忽略。
- 开发：`npm run dev`（默认 MOCK）；`?transport=ws&url=ws://127.0.0.1:19380/ws` 切真实 daemon。

## 7. 当前完成度与路线

| 阶段 | 状态 | 说明 |
| --- | --- | --- |
| M0 契约 | ✅ | `protocol-v1.md`、`protocol.schema.json`（24 定义） |
| Web 骨架（M5 前置） | ✅ | 五页面 + 工作区/多会话/置顶/审批/后台/文件/diff/终端/设置/上下文弹层，mock 可全流程演示 |
| M1 内核服务化 | ⏳ 下一步 | `internal/protocol` + `cmd/harnessd`；`thread/turn/item` 投影、事件总线 Sink |
| M2 重连与审批服务端 | ⏳ | lease / serializer / 审批重放；前端已具备 pending、游标续传与重连 |
| M3 WSL↔Windows 通道 | ⏳ | `harnessd start/attach/status`、stdio 中继 |
| M4 桌面壳（Wails） | ⏳ | 复用同一协议；壳只做渲染 |
| M5 Web 遥控 | ⏳（骨架已提前） | Gateway、鉴权、单流多路复用 |
| M6 发布硬化 | ⏳ | 签名、自动更新、会话 token 撤销 |

### 已知待办

1. 接入 `cmd/harnessd`：`WsTransport` 对准 Gateway；替换 `MockTransport`。
2. 补 `terminal.exec` / `file.read` 的真实实现与协议字段。
3. 前端工程化：ESLint、Vitest（client 状态机、成本函数）、Playwright 核心链路。
4. 时间线 keyed 增量追加，控制长会话流式重绘成本。
5. `types.ts` 改为由 schema 自动生成，避免手工漂移。

## 8. 验证记录

- `npm run build`：tsc strict + Vite 通过（约 79KB JS / 32KB CSS，gzip ≈ 33KB）。
- 无头 Chrome 回归：多工作区/多会话/添加工作区/置顶排序、审批勾选保持、线程过滤、断线重连 mock、下拉与上下文弹层、900px 窄屏抽屉、XSS 注入转义、CSP 无报错，控制台 0 错误。
- 审查与逐项修复见 [`review-web-v0.1.md`](./review-web-v0.1.md)。
