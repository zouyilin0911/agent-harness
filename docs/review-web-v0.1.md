# 网页端 Review（2026-12-17）

范围：`client/web/` 全部源码（`main.ts` / `client.ts` / `transport.ts` / `types.ts` / `style.css` / `index.html` / `package.json` / `tsconfig.json`）。
方式：读码 + 无头 Chrome 实测（mock 全流程、XSS 注入、审批交互、设置页增删、各页签、900px 窄视口、对比度计算）。

## 结论

骨架方向是对的：无框架、`strict` TS、62KB JS / 26KB CSS、传输层抽象清晰、`esc()` 覆盖到位（实测 `<img onerror>` 被转义未执行）、协议/类型基本对齐。**页面能跑起来，但有几处会在真实使用中直接咬人的正确性 bug，集中在「全量重渲染」和「事件未按线程隔离」两个根因上。**

建议先修 P0 六项（预计半天内），再排 P1；P2 里最值得提前做的是把渲染拆成分区增量更新，否则长会话和流式输出会越来越卡，同类状态丢失 bug 还会反复出现。

---

## P0 — 正确性 / 数据可信度，建议立刻修

### 1. 审批卡片勾选状态被重渲染重置

- **现象（实测）**：等待确认时勾上「同时允许写入」→ 0.9s 后状态变回 `checked=false`（后台任务 450ms 推进一次就触发）。用户以为勾了可写，点「允许」实际按只读取值授权。
- **根因**：`render()`（`main.ts:849`）每次 state patch 全量调用 `renderTimeline`，`renderTimeline` 用 `innerHTML` 重建全部 item + `approvalCard`（`main.ts:282` / `224`）。任何通知（后台进度、心跳、其他会话事件）都会抹掉 DOM 里的表单态。
- **修复**：
  - 审批区独立容器，只在 `approvals` 引用变化时重绘，或在重绘前把现有 `.writable` 勾选态回填；
  - 更彻底：把 `writable` 勾选提升进 `client.state`（或按 ticket 存 Map），DOM 只做投影。

### 2. 覆盖层顶部双重偏移，漏出 44px 聊天/文件树

- **现象（实测）**：`#fileview`、`#pageview` 的 `top` 比 `.layout` 顶边低 44px（88 vs 44），切到设置/用量页时顶部仍能看到一条聊天文字和文件树头部（见 review 截图）。
- **根因**：`.layout` 本身已从顶栏下方开始（`height: calc(100% - 44px)`），而 `.fileview`/`.pageview` 又写了 `top: 44px`（`style.css:290`、`343`）。
- **修复**：两处改为 `top: 0`。

### 3. 工具调用显示 `[object Object]`

- **现象（实测）**：时间线工具调用正文是 `delete [object Object]`。
- **根因**：`itemText` 里 `String(p.arguments ?? p.args ?? '')`（`main.ts:214`），arguments 是对象。
- **修复**：`typeof v === 'string' ? v : JSON.stringify(v)`，可再加截断。

### 4. `log` 通知未处理，事件日志丢失内容

- **现象（实测）**：停止后台任务后左侧事件日志第一条是「通知 log」；mock 的 steer/edit/cancel 文案全部丢失。
- **根因**：`MockTransport.noteMock` 推 `{method:'log', params:{line}}`，但 `client.ts` `onFrame` 没有 `case 'log'`，落入 default 的 `this.note('通知 ' + f.method)`（`client.ts:215`）。
- **修复**：加 `case 'log': this.note(String(params.line ?? '')); break;`。

### 5. 事件未按 `thread_id` 过滤，跨会话串台

- **现象**：`item/*`、`turn.started`、`background.task`、`server.request/*`、`approval.decision` 全部直接写进当前 UI 状态，不看 `params.thread_id`。
- **影响**：真实 daemon 下多会话并行时，A 会话的后台任务进度、审批卡片、文本流会出现在 B 会话里；后台任务列表被其他会话污染。
- **根因**：`client.ts:93-190` 的 `onFrame` 无过滤；状态是单线程扁平结构。
- **修复**：进入 switch 前取 `tid = String(params.thread_id ?? '')`，对 thread 级通知做 `if (tid && tid !== this.state.activeThreadId) return;`；后台任务建议另存 `backgroundByThread`，`selectThread` 时切视图。

### 6. 用量页成本计算错误

- **现象**：`renderUsage` 中 `by_model.reduce` 每个模型都把**全局** `uncached / cached_tokens / completion_tokens` 累加一遍，再整体 `* 0.01`（`main.ts:540-544`）。
- **影响**：两模型时成本直接翻倍、模型越多越离谱；且单价是 ¥/百万 token，多乘的 `0.01` 让金额小 100 倍。当前展示的「估算成本」不可信。
- **修复**：按总量算一次：`(uncached * in + cached * cache + completion * out) / 1e6`（模型混合时按各模型 token 占比加权），去掉 `* 0.01`；单测锁死一个样例。

---

## P1 — 明显影响使用 / 契约一致性

### 7. 设置页多模型编辑器两处小 bug

- 「＋ 添加模型」按钮同时带 `.mini-btn`（`width:20px;height:20px`）→ 实测按钮 20×20，文字竖排成一列（`style.css:72` vs `449`）。覆盖 `.model-add { width:auto; height:auto; padding:6px 10px; margin-left:0 }`。
- 温度输入用 `type=number` 且统一 `step="1"`（`main.ts:729`），默认值 0.2 不是合法步进值，上下箭头每次 ±1。温度应单独 `step="0.1" min="0" max="2"`。

### 8. 窄视口没有响应式

- 实测 900px 视口：三栏固定 `280 + 305 + 300`，中间栏被压到 305px，输入卡片只有 249px；再窄就横向溢出（`style.css:59` 无媒体查询）。
- 网页端定位是「本机遥控」，在笔记本分屏、桌面客户端小窗里都会遇到。
- 修复：`@media (max-width: 1100px)` 收起左/右栏为抽屉（或默认隐藏右栏）；`@media (max-width: 820px)` 单栏 + 顶栏按钮开抽屉。保证输入框最小宽度 ≥ 320px。

### 9. 「新建会话」点了没反应

- `main.ts:923` 直接 `client.call('thread.create', ...)`：不刷新 `threads`、不选中新会话；硬编码 `workspaces` 和 `model: 'deepseek-v4.1-flash'`（无视当前选择）；mock 的 `thread.list` 也只返回 `threadIds[0]`，所以新建永远不可见。
- 修复：给 client 加 `createThread()`，成功后重拉 `thread.list` 并 `selectThread(newId)`；model 用 `state.modelId`；mock 的 `thread.list` 返回全部 `threadIds` 对应对象。

### 10. 工作区切换是假交互

- 右栏 `ws-chip` 只切 `.active` class（`main.ts:367`），不重新拉目录；`selectThread` 与 `refreshFileTree` 都硬编码 `workspace_id: 'ws_main'`（`client.ts:231`、`290`）。
- 修复：state 记 `activeWorkspaceId`，切 chip 时用对应 id 调 `file.tree`；`refreshFileTree` 用当前 id。

### 11. 传输层没有重连 / 续传，帧解析不缓冲

- `WsTransport`：`onclose` 只设 `disconnected`，无重连退避、无重订阅、无 `after_cursor` 续传；连接建立后的 `onerror` 未处理；`queue` 会把断线前请求在重连后原样重放（可能重复执行 `turn.start`，虽有 `client_message_id` 幂等兜底，但 `event.subscribe` 等会被重放）。
- `ws.onmessage` 里 `text.split('\n')` 直接 `JSON.parse`（`transport.ts:64`），若一条 JSON 跨两个 WS 帧（或被合帧）会静默丢事件；应维护字符串 buffer，按 `\n` 切完整行后再解析（协议是 JSONL over WS）。
- `call()` 的 30s 超时 `setTimeout` 从不清理；transport 断开时 `pending` 不 reject，用户要等 30s 才见到失败（`client.ts:120`）。
- 这些与方案 M2 一致，但至少先补：buffer 解析、pending reject on close、`clearTimeout`。

### 12. 审批交互缺防重与反馈

- `approval.resolve` 直接 `transport.send` 无回执、无 pending 态（`client.ts:270` 附近）；按钮可连点；`expires_at` 未展示、过期 ticket 仍可点；服务端拒绝/超时时卡片不会消失也没有提示。
- 修复：点击后禁用该卡片按钮并显示「提交中…」；`approval.decision` 或错误帧到达再解除；过期时间到自动置灰提示「已过期，重新发起任务」。

### 13. 左侧会话状态点不实时

- `renderThreads` 用 `thread.list` 初始的 `t.state`（`main.ts:128`）；`thread.state` 通知只更新 `state.threadState`，左栏圆点永远停在 idle。
- 修复：收到 `thread.state` 时同步更新 `threads` 中对应项。

### 14. 滚动与重绘体验

- `renderTimeline` 无条件 `box.scrollTop = box.scrollHeight`（`main.ts:291`）：用户上翻看历史时，任何 delta/心跳都会把视图拽回底部。应仅在「原本就在底部附近」时自动跟随，并提供「回到底部」按钮。
- `renderFileTree` 每次全量 `innerHTML`，目录滚动位置和 hover 状态会丢；后台任务 tick 期间文件树每 450ms 重绘一次，长目录明显闪。

---

## P2 — 可访问性 / 安全加固 / 工程化

### 15. 可访问性（a11y）

- 目录树行是 `div` + `onclick`：`tabIndex = -1`、无 `role`、无 Enter/Space 支持（实测）。改为 `role="treeitem"` + `tabindex="0"` 或直接用 `button`。
- 页签 `.page` 无 `role="tab"` / `aria-selected`；输入框 `#input` 只有 placeholder 无 `aria-label`；`#timeline`、`.toast` 无 `aria-live`（审批/流式内容对读屏静默）。
- 对比度实测：`--muted #6e7787` on panel 3.94、on bg 4.19；`.hint`/`.empty #515b6b` 2.59/2.75；`.cursor` 2.40；`.log` 2.80——小字号均低于 4.5:1。至少把说明文字提一档（如 `#8b95a6`），纯装饰再降级。

### 16. 安全

- **XSS 现状是好的**：实测输入 `<img src=x onerror=window.__xss=1>` 被 `esc()` 转义、DOM 无 img、未执行。保持「所有拼接都过 `esc`」纪律；`syncSelect`、diff、审批卡、设置值都已覆盖。
- 建议 `index.html` 加 CSP（`default-src 'self'; connect-src 'self' ws://127.0.0.1:*; style-src 'self' 'unsafe-inline'; img-src 'self' data:`），即使将来漏一处转义也有第二道防线。
- favicon 404（控制台唯一报错）：加一个空 favicon 或 `<link rel="icon" href="data:,">`。
- 会话 token / 发送者白名单属于 M6，但协议里 `WsTransport` 目前无任何鉴权参数，接 daemon 时别直接裸奔到 0.0.0.0（dev 已限 127.0.0.1，保持）。

### 17. 工程化

- 无 ESLint/Prettier/Biome、无单测、无 E2E、无 `browserslist`。当前逻辑集中在 `main.ts`（~1000 行），建议至少：
  - Vitest 覆盖 `client.ts` 的 `onFrame` 状态机（thread 过滤、item upsert、approval 生命周期、`applyConfig`）与 `renderUsage` 成本函数；
  - Playwright 一条核心链路：发任务 → 流式 → 审批（勾选可写）→ 后台任务 → 停止 → 设置多模型保存；
  - `vite.config.ts` 里加构建体积提示（当前 gzip ~30KB，预算宽松）。
- 类型仍是手写对齐 schema（已记录）；`types.ts` 的 `ConfigView.credentials.key_source` 写成 `string`，schema 是 enum——mock 的 `'env:TOKEN_HUB_APIKEY'` 实际违反 enum（`transport.ts:235`，协议文档示例同）。统一为 `key_source: 'env'` + 单独 `key_detail` 字段，或放宽 schema。

### 18. 结构 / 性能（长会话前必做）

- `render()` 每次 patch 重绘 sidebar + timeline + filetree + composer + log；流式输出 16ms 一个 delta 就是整页重绘。当前数据量小看不出，几百条 item 后会卡，且是 P0-1/P0-2 类 bug 的温床。
- 建议按区拆分渲染：`renderThreads / renderTimeline` 只在对应 slice 变化时跑；时间线按 item id 做 keyed 增量追加，流式只更新当前 item 的文本节点；文件树按 `fileTree` 引用缓存。
- 其他小问题：
  - `mockFileDiff` 把 `@@` 行放进 `lines` 而 `header` 留空，UI 会把它渲染成普通行（符号 `@` 当上下文），应在渲染时识别 `@@` 前缀走 `.dl.hunk`。
  - 搜索过滤态在重绘后丢失（`search-input` 依赖 DOM 内联 style）；把 query 放进 state。
  - `applyConfig` 在 `configSet` 后会重置会话级 `permission` 为配置默认值（保存设置时用户当前会话的权限选择被覆盖），`keepSelection` 应一并保留 permission。

---

## 做得好的地方（保持）

- `esc()` 全覆盖，XSS 实测通过；审批只发意图、服务端二次校验收敛（`file.action`）。
- 传输层 `Transport` 接口干净，`MockTransport` 可完整演示流式/审批/授权/后台任务，接 daemon 时只换实现。
- 协议契约与实现同仓推进，`turn.start` 的 model/reasoning/permission、`background.*`、`config.*` 已同步到 doc + schema。
- 无重型依赖，构建 62KB JS / 26KB CSS；多模型编辑器「本地草稿 + 保存校验 + 服务端整体拒绝」的思路正确。
- 视觉层级清晰：会话框卡片、下方工具条、后台胶囊、右侧目录树都符合参考产品的交互习惯。

## 建议修复顺序

1. **P0**：#1 审批勾选保留 → #2 覆盖层偏移 → #3 tool 文本 → #4 log 通知 → #5 thread 过滤 → #6 成本计算。
2. **P1**：#7 编辑器样式/step → #8 响应式 → #9 新建会话 → #10 工作区切换 → #11 传输健壮性 → #12 审批防重/过期 → #13/#14 状态与滚动。
3. **P2**：a11y + CSP + 测试与 lint + 渲染拆分。

---

## 修复记录（2026-12-17）

| # | 问题 | 状态 | 修复要点 |
| --- | --- | --- | --- |
| 1 | 审批勾选被重渲染重置 | ✅ | 审批勾选草稿存入 `approvalWritable`（DOM 重建前后读写）；`render()` 改为按状态切片引用比较，仅对应区域重绘；实测勾选后后台 tick 仍保持 `checked=true` |
| 2 | 覆盖层顶部 44px 偏移 | ✅ | `.fileview` / `.pageview` 改为 `top:0` 并用 `--left/--right` 变量定位；实测 gap=0 |
| 3 | 工具调用 `[object Object]` | ✅ | `itemText` 对非字符串参数 `JSON.stringify`；实测显示 `delete {"path":"cmd/harness/retry.go"}` |
| 4 | `log` 通知未处理 | ✅ | `client.onFrame` 增加 `case 'log'`；实测停后台任务日志为 `cancel tu_xxx` 而非「通知 log」 |
| 5 | 事件未按 `thread_id` 过滤 | ✅ | `isOtherThread()` 过滤 thread 级通知；`thread.state` 单独更新左栏线程状态；mock 通知补齐 thread_id 且记录 activeThreadId；实测新建会话后任务不串台、左栏状态点实时变化 |
| 6 | 用量成本算错 | ✅ | 按 by_model 占比加权混合单价后对总量算一次，去掉 `*0.01`；实测 24h 成本 ¥1.080（旧逻辑约 ¥0.021×2） |
| 7 | 设置页编辑器样式/step | ✅ | `.model-add` 覆盖 `mini-btn` 的 20×20（实测 84×29）；温度 `step=0.1` |
| 8 | 窄视口无响应式 | ✅ | `--left/--right` + 1150/920/640 三档断点；≤920px 左栏变抽屉（☰）、右栏默认收起可覆盖展开；显式 grid-column 防止 absolute sidebar 挤掉 center；实测 900px 下 center/composer 864px 无横向溢出 |
| 9 | 新建会话无效 | ✅ | `client.createThread()`：用当前模型/工作区创建 → 重拉列表 → 自动选中；mock thread.list 返回全部会话；实测列表 2 条且新会话可正常对话 |
| 10 | 工作区切换是假交互 | ✅ | `UiState.activeWorkspaceId` + `setWorkspace()` 重拉对应 `file.tree`；mock ws_docs 返回 docs 目录；实测切换到 docs 只显示 2 个文档 |
| 11 | 传输层健壮性 | ✅ | WS 半行缓冲；指数退避自动重连；断线 reject pending + 清理超时 timer；重连后 `resync()` 重新握手并从 `lastCursor` 续订阅；修复 mock 首次 connecting→connected 触发多余 resync 的问题 |
| 12 | 审批无 pending/过期 | ✅ | `pendingTickets` 防重、按钮/勾选禁用并显示「正在提交…」、15s 兜底解锁；过期按 `expires_at` 置灰并提示；每秒检查过期状态变化触发重绘；mock approval.resolve 补回执 |
| 13 | 左栏会话状态点不实时 | ✅ | `thread.state` 同步更新 `threads[]` 与 `activeThread` |
| 14 | 滚动/重绘体验 | ✅ | 时间线仅「在底部附近或消息增长」时自动贴底；文件树保留 scrollTop；分区渲染避免后台 tick 重绘时间线/文件树 |
| 15 | a11y | ✅（部分） | 目录树行 `role=treeitem` + `tabindex=0` + Enter/Space；页签 `role=tab/aria-selected`；textarea/搜索框 label；timeline `role=log aria-live`；toast `role=status`；`--muted` 提亮到 `#8590a2`（对比度 ≥5.1），hint/cursor/log/empty 统一用 muted；焦点可见 outline |
| 16 | 安全/404 | ✅ | `index.html` 加 CSP meta 与空 favicon（实测无 CSP 报错、无 404）；mock `key_source` 改为 `env` 对齐 schema enum，协议文档同步 |
| 17 | 工程化/测试 | ⏳ 未做 | 仍无 ESLint / 单测 / E2E；建议下一步补 Vitest（client 状态机、成本函数）+ Playwright 核心链路 |
| 18 | 渲染结构与细节 | ✅（大部分） | 分区渲染 + 引用比较已落地；`applyConfig` 保存配置不再覆盖会话级 permission；`@@` 行按 hunk 样式渲染；搜索过滤态在重绘后保留。未做：时间线按 item id 的 keyed 增量追加（长会话流式仍需优化） |

验证：`npm run build` 通过（tsc strict + vite，70KB JS / 28KB CSS，gzip ~29KB）；无头 Chrome 回归全部断言通过、控制台 0 错误。
