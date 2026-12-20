# harness web

网页端骨架：daemon 的**本机遥控视图**。任务仍跑在 WSL 的 `harnessd` 里，浏览器只渲染事件、发指令、答审批。

契约：[`docs/protocol-v1.md`](../../docs/protocol-v1.md) · [`api/protocol.schema.json`](../../api/protocol.schema.json)

## 跑起来

```bash
cd client/web
npm install
npm run dev            # http://127.0.0.1:5173  （默认 MOCK 模式）
```

**默认 mock**：`MockTransport` 在前端模拟 daemon，会依次推送：文本流式 → 工具调用 → `delete` 审批卡片 → 目录外授权卡片。可以先验证交互，不需要 daemon。

**连真实 daemon**（M5 完成后）：

```bash
npm run dev -- --transport=ws --url=ws://127.0.0.1:19380/ws
# 或打开 h ttp://127.0.0.1:5173/?transport=ws&url=ws://127.0.0.1:19380/ws
```

生产构建：`npm run build` → `dist/`。`harnessd` 用 `go:embed client/web/dist` 内嵌，`api/protocol.schema.json` 是生成 TS 类型的唯一真源（当前 `src/types.ts` 手工对齐，后续可加 `json-schema-to-typescript` 自动生成）。

## 界面分区

| 区 |   | 内容                                                              | 对应协议                                                                                                  |
| - | - | --------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------- |
| 左 |   | **顶部「＋ 新建对话」主按钮**（在当前工作区创建并自动切换，旁边显示工作区名）；**工作区分组侧栏**：每个工作区下挂多个会话（可折叠），支持添加工作区、工作区/会话置顶（置顶项排前）；目录外授权；事件日志 | `workspace.list` / `workspace.add` / `workspace.pin` / `thread.list` / `thread.create` / `thread.pin` |
| 中 |   | 事件时间线（增量、`item/delta` 流式）、输入框                                   | `event.subscribe` / `turn.start`                                                                      |
| 右 |   | **项目目录树**（VS Code 风格）：点文件打开 diff，hover 出现 ↩ 撤销 / ✕ 删除           | `file.tree` / `file.diff` / `file.action`                                                             |

顶栏有五个页面 tab（覆盖主区）：对话 + 四个数据页。

| 页面 | 内容                                                       | 协议                     |
| -- | -------------------------------------------------------- | ---------------------- |
| 用量 | 总 token / 缓存命中率 / 估算成本 / 调用数；token 趋势柱状图（总量 vs 命中）；按模型拆分 | `usage.summary(range)` |
| 监控 | 活跃会话 / 后台任务数 / 沙箱后端 / 运行时长；工具调用表（次数/耗时/错误/分布）            | `monitor.snapshot`     |
| 审计 | 审批决策 / 工具调用 / 目录外授权 / run 错误的时间线，带风险/来源/授权粒度标签           | `audit.list`           |

价格表在前端（`PRICE` 常量，¥/百万 token），daemon 只报 token 不嵌价格——避免调价改协议。三个页面数据来自 calls.jsonl / events.jsonl，不新增记录路径。

**设置页**（唯一可写页面）：多模型管理（增删模型、显示名/ID/Provider/上下文上限/支持的推理强度/默认强度、选默认模型）、默认推理强度、默认权限、温度、联网搜索、预算与上下文、沙箱后端、自动授权开关，改动走 `config.get` / `config.set`（白名单字段，服务端校验）。

- **多模型**：`ConfigView.models[]` 存模型列表与 `default_model`；设置页本地草稿编辑，保存时校验「至少一个、ID 唯一、默认模型存在」，不通过不发请求、服务端同样整体拒绝。
- **凭据铁律**：前端只看到 `configured` / `key_source` / 脱敏尾号，**永远读不到 api_key 明文**；改密钥必须回 daemon 侧改 `config.local.json` 或 env 文件（600 权限），协议不提供写凭据路径（D8）。
- `base_url` 与所有路径只读（改动影响面大，需 daemon 配置 + 重启）。
- 开启 `auto_approve` 有二次确认弹窗；沙箱后端只能从 `sandbox_available` 选，服务端拒绝不可用项、不静默降级。  
  |  |  |  |  
  | --- | --- | --- |  
  | 确认 | 待确认卡片**内联在对话流里**（Codex 风格），含动作审批 + 目录外授权 | `server.request/approval` / `server.request/scope` → `approval.resolve` |

### 技能斜杠菜单

- 输入框输入 `/`（行首或空白后）唤起技能菜单，继续输入按**名字或描述**实时筛选；`↑↓` 选择、`Enter`/`Tab` 或鼠标点击插入，`Esc` / 点外部关闭。
- 选中后把 `/token` 替换为 `/<skill name> `（带尾随空格），光标落在后面继续写说明；`/home/x` 这类路径不会误触发。
- 数据来自 `skill.list`（`SkillInfo{name,version,status,description,source}`），只含 validated/trusted；**前端只插入名字，技能调用仍由 daemon 按 prompt 规则处理**。老 daemon 没有该方法时静默降级为空列表。

### 发送区状态化 + 后台任务

- **会话框下方工具条**：左侧 `⎇ worktree 分支`（`thread.branch` / `worktree`）与权限模式（只读 / 默认权限 / 自动授权 / 完全访问，`thread.permission`）；右侧上下文已用长度（环形进度 + `used / limit`，≥75% 变黄、≥90% 变红，数据来自 `thread.context_used_tokens` 与 `turn.started`）、推理强度（只列当前模型支持的档位）、模型选择（来自设置的多模型列表）。权限/推理强度/模型都是**自定义深色下拉菜单**（勾选 + 说明，替代原生 select）。
- **上下文用量弹层**：点击 `18.4k / 120k` 打开——大号百分比 + 已用/上限、按类别拆分的堆叠条与占比（系统提示词 / 工具及子智能体 / 对话消息 / 连接器及 MCP / 技能）、以及 128K 标准 / 256K 长 / 1M 超长 三档上下文长度滑块；选择后按 `turn.start.context_limit` 会话级覆盖。
- **模型 / 推理强度 / 权限 / 上下文长度是会话级选择**，随 `turn.start` 的 `model` / `reasoning` / `permission` / `context_limit` 传给 daemon；设置页改的是默认值，新写回配置不会覆盖当前会话有效选择。
- **空闲**：主按钮「发送」；**没有独立的「后台」按钮**——后台任务由 AI 在对话过程中派生，统一出现在输入框上方的胶囊里。
- **运行中/等待确认**：主按钮变「中断」（`turn.cancel`），并出现「追加」（`turn.steer`，不中断当前轮补指令）与「修改」（`turn.edit`，改指令重跑）。
- **后台任务胶囊**：悬浮在输入卡片**上方**（参考 WorkBuddy），显示「N 个后台任务运行中」；点击胶囊**向上平铺**任务卡，每张带进度条与「■ 停止」按钮（停止 = `turn.cancel(task.turn_id)`，只有显式停止才置 cancelled，收起/切会话/断线都不等于停止）。
- 重连用 `background.list` 补状态，不靠 UI 内存；协议 5.3 节定义。

### 顶栏与快捷操作（参考 WorkBuddy）

- **左上角**：`⌘ 终端` 按钮——打开底部终端抽屉（mock 可输入命令，接 daemon 后由 `terminal.exec` 提供真实会话）。
- **左栏顶部**：`＋ 新建对话 ▾`（常驻主按钮，在左侧栏最上方）。点击弹出**工作区选择**列表（repo/docs…，置顶优先，当前工作区带「当前」标记），选中后在该工作区创建对话——**不默认到当前工作区**；点外部或 Esc 关闭。右上角菜单不再重复放"新建临时对话"。
- **右上角**：`⊞ 打开`（会话菜单：浏览器 / 查看变更 / 产物列表）、`⌕ 查找`（过滤文件树与时间线）、`↗ 分享`（复制会话链接）、`▥ 展开`（收起/展开右栏）。
- **右栏项目文件右上角**：单独的 `▣ 文件夹` 按钮（高频操作，独立出来；接 daemon 后在文件管理器打开工作区）。

三栏对应决策：多工作目录（D11）、目录外授权（D12）、单条多路复用流（D6）。

## 关键实现点

- **反向请求的回法**：客户端收到 `server.request/approval`（带 id=ticket），用**同一个 id** 回 `method=approval.resolve`，不是回 `result`。见 `client.ts:resolveApproval`。
- **断线续传**：`event.subscribe(thread_id, after_cursor)`；`WsTransport` 带半行缓冲与指数退避重连，重连后 `client.resync()` 重新握手并从 `lastCursor` 续订阅。心跳 45s 未收到显示"daemon 疑似失联"。
- **分区渲染**：`render()` 按状态切片引用比较，只重绘变化区域；审批卡片勾选草稿存在 `approvalWritable`，后台 tick/队列变化不会清掉用户已勾的「同时允许写入」。
- **审批生命周期**：`pendingTickets` 防重复提交，按钮置灰显示"正在提交…"，15s 无回执兜底解锁；`expires_at` 过期自动置灰提示。
- **响应式**：`--left/--right` 变量 + 1150/920/640 断点；≤920px 左栏变抽屉（☰ 或点外部关闭）、右栏默认收起，可通过 `▥` 覆盖展开。
- **a11y / 安全**：目录树可键盘操作（treeitem + Enter/Space）、页签 role/aria-selected、时间线 aria-live；`index.html` 带 CSP，所有拼接过 `esc()`。
- **双闸**：目录外授权卡片默认只读；`sandbox_visible=false` 会明确提示"授权后仍可能无法访问"。
- **文件查看/操作**（Codex + VS Code 风格）：右侧目录树点文件 → 打开 diff 面板（`file.diff`，带 `+N−N` 与逐行着色）；hover 文件行出现 ↩ 撤销 / ✕ 删除，或在 diff 面板底部操作。`file.action` **只发意图**，服务端照常走 `Scopes` + `AssessFile` + `policy.Engine`，前端不直接改文件；批准后服务端推 `file.tree.changed`，前端重拉目录。

## 接 daemon 时要替换的点

1. `WsTransport` 默认地址 `ws://127.0.0.1:19380/ws` 要与 Gateway 实际监听端口对齐。
2. `MockTransport` 的 `simulateTurn` 删除，`client.ts` 无需改——它只依赖 Transport 接口。
3. 类型真源切到 schema 自动生成后，`src/types.ts` 改成生成产物。

## 不做

- 不放 api_key（只在 daemon 侧，D8）。
- 不做云执行、多租户、远程中继（v2+）。
- 不在前端做路径校验兜底之外的任何安全决策——服务端 Scopes 才是权威。
