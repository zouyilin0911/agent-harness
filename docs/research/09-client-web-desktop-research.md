# Agent 网页端 + Windows 客户端调研报告

> 调研日期：2026-12-15
> 调研对象：OpenAI Codex、Anthropic Claude Code、Google Gemini CLI / Antigravity、DeepSeek Harness（dsh）、腾讯 WorkBuddy
> 目标场景：**Go 写的 agent harness 跑在 WSL，要补一个 Web 端和一个 Windows 客户端**
> 资料口径：优先官方文档/官方博客；逆向分析与社区项目只用来补实现细节，文中会标注。产品迭代快，套餐/模型名/版本号可能已变。

---

## 0. 一句话结论

**别把 Windows 客户端做成「`wsl.exe` 包一层终端 + 解析 stdout」，也别把 Web 做成「浏览器直连模型」。**
这组产品里最值得抄的是 Codex 的 **App Server**：把 agent 内核变成一个长期驻留、拥有持久化会话状态的**独立服务进程**，桌面端、IDE、Web、手机都只是它的客户端；协议只有 `Thread / Turn / Item` 三个原语，审批是**服务端反向请求**，重连时能从事件日志补齐。你的 `events.jsonl` + `seq` 连续性校验已经具备了做这件事的一半地基。

第二重要的结论：**WSL 的最大坑不在协议，在文件系统和网络边界**。你现在仓库路径是 `/mnt/d/...`（README 里的交互示例），这是 WSL2 的 9P 跨边界挂载，文件读写、搜索、测试会比 ext4 慢一个数量级，而且搜索结果可能**静默变少**。客户端做任何路径展示和跳转之前，先解决这件事。

---

## 1. 竞品速览

| 产品 | 核心架构 | Web 端是什么 | 桌面端技术 | 与内核的连接 | 多入口状态归属 |
| --- | --- | --- | --- | --- | --- |
| **OpenAI Codex** | Codex core + **App Server**（JSON-RPC 2.0 / JSONL over stdio），官方称 "single agent, multiple ingress" | 容器里跑同一套 App Server，浏览器只经 HTTP + **SSE** 看事件；关标签页任务继续 | 官方 Desktop / IDE 扩展，内置平台专属 App Server 二进制并**钉测试过的版本** | 本地客户端拉起长驻子进程，双向 stdio；Web worker 容器内同样机制 | 服务端（Thread Store / Rollout），浏览器不是事实源 |
| **Claude Code** | 单一引擎；CLI 是唯一完整能力入口 | ① 云会话（Anthropic VM，`claude.ai/code`）② Remote Control（本机进程，浏览器只是窗口） | Desktop 为 Electron（第三方逆向：Electron 41 / React 18 / Vite / SQLite / node-pty / ws） | 社区复刻普遍是「本地 sidecar Server（REST + WS）→ 每会话拉起一个 CLI 子进程」 | 本地会话归本机；云会话归托管 VM |
| **Google Gemini CLI** | Node.js，core/cli 分层，`sendMessageStream` 事件是前后端契约 | **无官方 Web**；社区项目用 Express/WS + node-pty 派生 CLI | **无官方桌面** | 自身即终端进程 | 本地进程 |
| **Google Antigravity** | Electron 壳 + **Go language server**，UI 是 LS 内嵌网页，本地 HTTPS + CSRF token | 2.0 App 是独立 Agent 指挥中心；IDE 是 VS Code fork | Electron + Go LS，Connect-RPC v1 | Electron 直接加载 `https://127.0.0.1:<port>/` | 本地 LS |
| **DeepSeek Harness (dsh)** | **Cordis「一切皆插件」**，TS 运行时；会话是仅追加事件日志 | `dsh web` 在 `127.0.0.1:3080` 提供本地 Web 应用 | Electron 壳启动私有 Desktop Host（默认 19387），共用 `~/.dsh` | Node IPC 只传启动注入/就绪/退出，不传业务 | 本地运行时 |
| **腾讯 WorkBuddy** | 桌面工作台 + 云沙箱 + Claw 远程控制 + Skills/MCP | 网页版/小程序走云沙箱；本机模式需电脑开机 | 官方未披露框架（推测 Electron/Tauri） | 本地执行、云端推理；IM 走 WebSocket 长连接 + Webhook | 分本机模式与云端模式，两者不互通 |

**关键观察：这里的「Web 端」有三种完全不同的含义**，立项前必须选清楚：

1. **云执行**（Codex Web、Claude 云会话、WorkBuddy 云沙箱）：任务跑在别人/自己的服务器，关本机也能跑；Web 是主入口。
2. **本机遥控**（Claude Remote Control、WorkBuddy 本机模式、dsh web）：任务仍跑在你的 Windows/WSL 上，Web/手机只是遥控器；**电脑必须开着**。
3. **本机浏览器 UI**（Antigravity LS 内嵌页、dsh web）：本质是个本地网页，浏览器只是渲染器。

你的场景（CLI 在 WSL）**先做第 2 种**，第 1 种作为远期可选；不要一上来就试图把 harness 搬上云。

---

## 2. 逐家拆解：设计优劣与可吸取点

### 2.1 Codex App Server —— 最值得照抄的协议设计

**架构**：开源 Rust core 与 App Server 解耦。客户端拉起 App Server 子进程，保持双向 stdio JSON-RPC（JSONL）；Web 则在容器里启动同一个 App Server，浏览器经 HTTP + SSE 消费 worker 产生的事件。已有 Go / Python / TypeScript / Swift / Kotlin 客户端绑定，`codex app-server generate-ts` / `generate-json-schema` 可从 Rust 协议生成类型。

**三个原语**（这是整个设计的精华）：

- `Thread`：可创建、恢复、fork、归档的**持久会话容器**，历史落盘。
- `Turn`：一次用户输入驱动的完整工作单元，`turn/started → turn/completed`。
- `Item`：原子事件，`item/started → item/*/delta → item/completed`，类型包括用户消息、agent 消息、工具执行、审批请求、diff。

**反向请求（server request）**：agent 需要审批时，服务端发一个带 id 的请求，**暂停该 turn**，等客户端回 allow/deny。这是「审批不能做成前端本地弹窗」的教科书示范。

**重连语义**：rejoin 时按 listener 命令顺序恢复「历史 + 当前 turn 快照 + 订阅 + token 用量 + **未决请求**」；未决的审批请求会重放到新连接上。也就是说，断线不会让一个等待审批的任务永久卡死。

**优劣**：
- 优：协议窄而稳（内部事件经过映射才暴露，客户端不依赖 core 的事件churn）；向后兼容，老客户端能连新 server；单一 runtime 支撑多前端；Web 关标签页任务继续。
- 劣：需要额外一个常驻进程和一层协议；WSL1 自 0.115 起不支持；CLI 与桌面 App 可 running 不同版本，功能不同步；沙箱默认断网，常见「命令被拦截」。

**可直接吸取**：
1. `initialize` 握手：协商协议版本、clientInfo、capabilities，之后才允许其他方法。
2. 把「请求被接受」和「进度事件」分开：RPC response 只说 accepted，长任务时间线走 notification。
3. 反向请求必须有 id、回调、重连重放、解析通知四件套。
4. 客户端**钉住测试过的 server 版本**，同时允许指向更新的 server（Xcode 的做法）——解决版本漂移。

### 2.2 Claude Code —— 一套引擎，多种入口

**官方口径**：同一底层引擎，各界面优化点不同。CLI 功能最全（脚本、Agent SDK 仅 CLI 有），Desktop 换来可视化 diff、并行会话、应用预览。

**三种「离开终端」的方式必须分清**：

| 方式 | 任务跑在哪 | 断连后 |
| --- | --- | --- |
| Remote Control | 你的机器 | 本机进程活着就在；server 模式离线约 10 分钟退出 |
| 云会话 | Anthropic VM / 自托管 runner | 继续跑 |
| Desktop Code 标签页 | 可选 Local / Remote / SSH / **WSL 2** | 取决于所选模式 |

**WSL 支持是正面参考**：Code 标签页可选在 WSL2 发行版内跑会话，进程/工具/git 全在发行版内，用 Linux 路径和工具链。**明确不支持 WSL1**。信任按「发行版 + 文件夹」授予，一个发行版里信任过的目录换发行版要重新信任。官方文档点破原因：从 Windows 操作 WSL 里的文件会走网络文件系统，慢且**破坏文件监视**。

**坑（Remote Control）**：
- 不支持 API key，不支持 Bedrock / Vertex / Foundry，`ANTHROPIC_BASE_URL` 指向网关时不可用。
- `claude setup-token` 出来的长期 token 只能发模型请求，**不能建 Remote Control 会话**，必须 `claude auth login`。
- Team/Enterprise 要 Owner 先开开关。
- 只出站 HTTPS、不开入站端口；但本机必须开着，笔记本睡眠后唤醒会重连。
- `/plugin`、`/resume` 等终端专属命令远端用不了。

**优**：能力边界文档写得极清楚，用户不会误以为 Web 等于 CLI。**劣**：入口能力不对等本身是认知负担；社区复刻（如 cc-haha）显示的拓扑——「本地 Server 是唯一入口，桌面端/手机 H5/IM adapter 共用 REST + WS」——值得借鉴，但要区分官方与社区。

**可直接吸取**：为每个入口写一张「能力矩阵」，明确哪些命令只在 CLI 可用；WSL 会话要做成**一等选项**而不是事后补丁；远程控制不要承诺 API key 可用。

### 2.3 Google Gemini CLI / Antigravity —— 分层 clearest，但平台门槛坑最多

**Gemini CLI**：Node.js ≥ 20，Apache-2.0。`packages/core`（GeminiChat / ToolRegistry / CoreToolScheduler / Logger）与 `packages/cli`（Ink TUI）分离，`sendMessageStream` 的 `ServerGeminiStreamEvent` 联合类型是后端与任意前端的契约——这正是社区能做 Web UI 的原因。

控制面设计得比多数竞品正式：
- **策略引擎**：TOML 规则，allow / deny / ask_user，五级优先级（Default / Extension / Workspace / User / Admin）。
- **审批模式**：default / autoEdit / plan / yolo。
- **沙箱**：Seatbelt / Docker / Podman / gVisor / LXC，**默认关闭**。

实测坑：`--yolo` 并未自动启用沙箱；对象形式的沙箱配置要显式 `"enabled": true`；项目级 `.gemini/settings.json` 里的 `tools.sandbox` 未生效；Windows 上 `chmod` 类命令崩溃；并发进程无文件锁。2026-06 起个人用户被闭源的 `agy` 取代，功能尚未 1:1 对齐。

**Antigravity**：逆向显示 Electron 壳 + Go language server，UI 是 LS 内嵌网页包，由 LS 在 `https://127.0.0.1:<port>/` 提供，Electron 直接加载；本地 RPC 是 Connect-RPC v1，`--csrf_token` 是必需请求头，端口和 token 每次重启都变。

**最值得警惕的坑**：
- **Go 标准库不读 Windows 系统代理（WinINet），只认 `HTTP_PROXY`/`HTTPS_PROXY` 环境变量** → 浏览器能上 Google，Antigravity 卡住/白屏。你的 Go daemon 在 WSL 里跑，同样要显式处理代理注入。
- 沙箱有硬门槛：Windows 需 Win11 24H2 + 2026-08 更新；Windows 10 无沙箱也无 auto 模式，`--sandbox` **静默失效**。
- WSL 原生支持仍在路线图（2026-08 状态）；社区 Remote-WSL 路径会导致全局指令/MCP 要重新配置。
- 闭源、不可自托管、无 BYOK。

**可直接吸取**：core/cli 分层 + 明确的事件联合类型，是「让社区/第三方能做前端」的关键；策略优先级要显式建模。反面教材：**安全开关静默失效**比没有开关更糟——你项目里 `fallback_local` 会打 Warn、不静默降级，这个设计是对的，保持。

### 2.4 DeepSeek Harness (dsh) —— 插件化与「执行世界」抽象

**架构**：核心是 **Cordis**，模型适配器、工具注册表、会话日志、沙箱乃至 agent 循环本身都是插件；通过「接口定义包 + 实现包」的 seam 解耦。**把 fs/subprocess 提供者指向远程沙箱，Bash / PTY / LSP 会一起搬走**——这是「本地/远程执行切换」最干净的设计思路。

**Web 的真相**：`npx @deepseek-ai/dsh web` 在 `127.0.0.1:3080` 提供的是**本机 dsh 运行时提供的浏览器应用**，不是云端服务。桌面版 Electron 以 Node 模式启动私有 Desktop Host（默认 19387），窗口加载打包 Web 资源，**Node IPC 只传启动注入、就绪、致命错误和退出**——业务逻辑不放在 Electron 里。

**会话模型**：仅追加事件日志；`assistant/chunk` 等事件既保证 UI 保真，又能重建模型历史（「模型可见即已记录」的运行时不变量）。

**官方自己声明的风险**：开发者预览、**会有破坏性兼容变更**、**未经过安全审计**、插件供应链风险，建议最小权限 + 一次性 VM/容器运行。大量名为「DeepSeek Harness Desktop」的仓库是社区项目，不是官方。

**可直接吸取**：
1. **桌面壳只做壳**：IPC 传生命周期信号，不传业务数据；所有能力走同一套 host API。
2. **执行世界抽象**（fs / subprocess / pty 作为一个可替换的 provider）——非常契合你「CLI 在 WSL、未来可能上云」的路线。
3. 事件日志即事实源 + 投影渲染，和你的 `events.jsonl` / `messages.jsonl` 思路一致。
4. 反面：协议从第一天就要版本化，否则「破坏性变更」会让早期客户端全部失效。

### 2.5 WorkBuddy —— 产品化与 IM 远程控制的坑

**架构**：桌面客户端 + Claw 远程控制 + Skills + MCP。桌面端本地读写授权目录、执行命令；Claw 通过 WebSocket 长连接 / Webhook 接入微信、企微、飞书、钉钉、QQ；云端沙箱独立、临时、**看不到本地磁盘**。

**安全体系**：授权目录外默认不可写，8 类敏感路径保护，106 条预设规则，高危命令执行前询问，关闭客户端时回收后台进程。

**值得抄**：模式设计 `Ask`（只聊）/ `Plan`（先规划）/ `Craft`（直接执行）——比单一 bool 的「auto 模式」表达力强。

**坑**：
- 新用户最容易踩的是**默认 Craft 模式**。
- FAQ 承认桌面清理会**生成并执行 PowerShell `.ps1` 脚本**，「部分文件可能丢失」。
- 切到全权限后，定时任务无人值守写文件/执行命令/调外部接口。
- IM 远程控制：**任何拿到 Bot Token 的人都能向你电脑发任务**，且无文档化的按发送者用户 ID 白名单——把 bot 拉进群聊等于把本机 Agent 对群成员开放。
- 文档自相矛盾：Windows 安装包标「ARM64 compatible」而 FAQ 称不支持 Win11 ARM64。
- 本机模式要求电脑开机、联网、不休眠、两端同账号；云模式看不到本地磁盘。

**可直接吸取**：三档模式 + 明确的模式展示；远程入口必须有**发送者身份白名单**，不能只靠 token；绝不在后台生成并静默执行 `.ps1`；文档与安装包行为要一致（尤其是系统要求）。

---

## 3. 隐藏坑清单（按你最可能踩的顺序）

### 3.1 WSL / Windows 边界（最高优先级）

| 坑 | 表现 | 对策 |
| --- | --- | --- |
| **`/mnt/d` 跨 9P 边界** | 文件读写、git、rg、测试慢 5–15 倍；`claude doctor` 仍报 Search OK，但**搜索结果静默变少** | 项目放 WSL ext4（`~/code/...`）；Windows 侧用 `\\wsl$\...` 或 VS Code Remote-WSL 查看。若必须留在 D 盘，考虑原生 Windows 跑 harness |
| **Windows PATH 泄漏进 WSL** | 默认导入约 20 个 `/mnt/c` 目录；实测 300 次失败命令查找 6.38s vs 去掉后 0.215s（约 30 倍） | `/etc/wsl.conf` 设 `appendWindowsPath=false`，再手动加回 System32；用 `WSLENV` 传变量而不是每次起 PowerShell |
| **路径格式与大小写** | `D:\x` vs `/mnt/d/x` vs `\\wsl$\...`；hardcode `/mnt/c` 会在改 `[automount] root` 后失效；符号链接过 9P 解析失败 | 协议层**只用 WSL Linux 绝对路径**；UI 边缘用 `wslpath` 转换；不要相信 `/mnt/c` 是固定的 |
| **CRLF / 权限位** | 脚本报 `$'\r': command not found`；git 出现整片 filemode / CRLF 假 diff | 仓库 `.gitattributes` 钉 LF；`core.autocrlf=input`，`core.eol=lf`，`core.fileMode=true`（你项目已有 `.gitattributes`，继续保持） |
| **WSL2 localhost 网络** | Windows 客户端连不上 WSL 里的 daemon；WSL 重启后 IP 变化 | Win11 开 `networkingMode=mirrored` + `autoProxy=true`；或用 `wsl.exe` 起一个 stdio 中继而不是 TCP 连 localhost |
| **WSL1** | `exec format error`；多个产品已明确不支持 | 检测并拒绝 WSL1，`wsl --set-version 2` |
| **浏览器 OAuth 回调** | 浏览器在 Windows 打开，回调进不了 WSL 网络命名空间，登录永远转圈 | 支持设备码流程 / 复制 URL 手动打开 / 粘贴 code；不要假设 localhost 回调可用（Codex 用 `localhost:1455`，Claude 文档已承认此坑） |
| **凭据跨系统不互通** | `~/.codex`、`~/.ai_agent` 在 WSL 与 Windows 是两份 | 明确「WSL 是唯一真源」，Windows 客户端不持有 api_key |

### 3.2 协议 / 流式 / 重连

| 坑 | 表现 | 对策（来源） |
| --- | --- | --- |
| **SSE 单向** | 取消、steer、审批都要另开 HTTP 端点，状态协调复杂；MCP 已弃用 HTTP+SSE 改用 Streamable HTTP | 主通道用 WebSocket 或双向 JSON-RPC；若用 SSE，必须配一个明确的 command 端点 + 幂等键（websocket.org、MCP） |
| **每开一个 thread 一条 SSE** | 浏览器每 host 仅 6 条 HTTP/1.1 连接，几条就把连接池占满，后续请求永久排队 | **单条多路复用流**，用 `event: thread:<id>` 前缀区分（fibo 项目的实战教训） |
| **断线 ≠ 取消** | 浏览器断线就把任务取消了，用户回来发现工作丢了 | 断线存检查点，任务置 `queued_resume`；只有显式取消才是 `cancelled` |
| **重连丢状态** | 重连后不知道「收到哪了」，重复渲染 final、漏掉期间的审批请求 | 事件带全局 `seq`；SSE `id:` + `Last-Event-ID`；重连补拉历史；**同时重放未决审批请求**（Codex rejoin 机制） |
| **空闲连接被代理掐断** | 长任务跑一半流断了 | 每 15s 心跳注释行 |
| **同一 thread 并发写** | Web 和 Windows 客户端同时操作，文件写两遍 | 按 thread/path 做**序列化作用域**（Codex `ClientRequestSerializationScope`）；执行前拿带时限的 lease 并续租 |
| **审批可重放** | 同一个 allow 被重放多次 | 一次性、短期、签名票据；票据只走请求体/头，不进 URL 和日志；校验 owner，用完即废 |
| **客户端与 daemon 版本漂移** | 老客户端连新 server，缺字段导致渲染崩 | `initialize` 协商版本 + capabilities；主版本不兼容直接拒绝；参考 Codex「钉测试版本但允许指向更新 server」 |
| **事件映射暴露内部 churn** | core 每个内部事件都推给前端，协议永远不稳定 | 加一层映射，只暴露稳定的 UI-ready 通知类型（Codex `event_mapping`） |

### 3.3 权限 / 安全

- **审批必须是内核发出的反向请求**，绑定 thread/turn/item；不能由前端自己决定「这个可以跑」。你的 `Authorizer` + `y/s/a` 已经很好，只需把它接到协议上。
- **`-auto` 不能等同于 Web 端默认开**：WorkBuddy 默认 Craft、Claude 的 `--dangerously-skip-permissions`、Gemini 的 `--yolo` 都是高频事故源。Web 端要有独立的、显式的授权开关。
- **Web 端绝不能拿到 api_key**：Claude Remote Control 明确不支持 API key；你的 Web 客户端只应拿到短期、绑定 daemon 的会话 token。
- **远程入口必须有发送者白名单**：WorkBuddy 的 Bot Token 教训——token 持有者 = 本机 Agent 控制者。
- **不要在后台生成并执行脚本**：WorkBuddy 的 `.ps1` 清理导致文件丢失。你的 `exec` 工具已有白名单 + 元字符拦截，别在客户端层绕过它。
- **沙箱能力按平台差异要显式提示**：Gemini `--yolo` 不开沙箱、Antigravity Win10 静默失效都是反面案例。你的 `fallback_local` 打 Warn 的做法正确；Web/桌面 UI 要把 `backend=local (fallback: ...)` 直接显示出来。

### 3.4 发布 / 运维

- **签名和自动更新是 release-blocking**：Electron 在 macOS 必须签名才能自更新；Tauri 强制验证更新签名，私钥丢失 = 老用户永远收不到更新。灰度 1% → 10% → 100% + 回滚路径要提前建。
- **Electron vs Tauri**：Electron 生态成熟、渲染一致，但包 80–200MB、空闲内存 120–200MB，需自己做 hardening；Tauri 包 3–15MB、空闲 30–80MB、capability 作用域默认更严，但要写 Rust，且 WebView 因系统而异。你们是 Go 团队，还可评估 **Wails**（Go 后端 + WebView），但生态与更新链路成熟度低于前两者。**桌面壳选型是次要决策，协议边界才是主要决策**——先把壳做薄。
- **远程内容不得进入特权窗口**：任何 WebView/Electron 窗口加载远端 URL 都要按无 IPC 沙箱视图处理。
- **资源占用是特性**：聊天应用空闲 800MB 就是 bug。
- **离线是一等状态**：本地优先数据 + 明确同步状态，好过白屏转圈。

---

## 4. 可借鉴的设计点（优先级排序）

1. **App Server / sidecar 模式**（Codex、Claude 社区拓扑）：常驻服务进程持有会话状态，所有前端只是客户端。
2. **`Thread / Turn / Item` 三原语 + 生命周期事件**（Codex）：`started → delta → completed`，UI 可增量渲染，断线可续。
3. **审批 = 带 id 的反向请求 + 重连重放**（Codex）：把人在回路做成协议一等公民。
4. **`initialize` 握手 + 版本协商**（Codex）：解决多客户端与 daemon 的版本漂移。
5. **core/cli 分层 + 稳定事件联合类型**（Gemini CLI）：让前端（甚至是第三方前端）能独立演进。
6. **桌面壳只做壳，IPC 只传生命周期**（dsh）：业务逻辑不进 Electron/Tauri 主进程。
7. **执行世界抽象**（dsh Cordis）：fs/subprocess/pty 作为可替换 provider，本地与远程沙箱一键切换。
8. **事件日志即事实源 + 读时投影**（dsh、你项目现状）：模型可见即已记录，UI 从日志投影。
9. **单条多路复用事件流 + 游标重连**（fibo、Codex Web）：避开 HTTP/1.1 连接池和重复 final。
10. **三档模式 Ask / Plan / Craft + 显式展示**（WorkBuddy）：比单一 auto bool 更可控。
11. **WSL 会话一等支持**（Claude Desktop）：信任按发行版 + 目录授予，路径用 Linux 原生。
12. **策略优先级显式建模**（Gemini CLI 五级 TOML）：allow/deny/ask_user 不要靠代码里的 if。

---

## 5. 对本项目（ai_agent）的落地建议

### 5.1 现状基线（好消息）

你的项目已经比大多数从零起步的情况更接近目标：

- `internal/event` 有 JSONL 落盘 + `seq` 连续递增 + `Replay` 校验 → **天然可作 app server 的事件总线**。
- `internal/policy` 有结构化 `Request/Decision`、三态风险判定、`y/s/a` 授权、持久 grant → **审批协议只需把它暴露出去**，不用重做。
- `internal/tools` 有路径作用域（Scopes）→ 服务端可独立校验路径，不信任客户端传来的路径。
- `internal/sandbox` 有 local / namespaces / microVM 三档 + 显式 fallback 告警 → 安全能力分层已就位。
- `internal/memory` 有 MD 真源 + 派生索引 + append-only 折叠 → 会话持久化思路正确。
- 三条输出通道（stdout / stderr / 文件）分得清 → 加 daemon 时不会污染 stdout 协议流。

**需要补的**：Thread 概念（现在只有 run）、daemon 进程、协议层、客户端鉴权、路径规范层、Windows 侧连接桥。

### 5.2 推荐架构

```mermaid
flowchart TB
    subgraph Win["Windows 10/11"]
        UI["Windows 客户端<br/>Electron/Tauri/Wails<br/>只做 UI，不含 agent 逻辑"]
        Relay["wsl.exe stdio 中继<br/>(或 mirrored localhost)"]
    end
    subgraph Browser["任意浏览器"]
        Web["Web UI<br/>短会话 token"]
    end
    subgraph WSL["WSL2 (ext4)"]
        GW["本地 Gateway<br/>WebSocket + HTTP<br/>鉴权 / 多路复用"]
        Daemon["harnessd (Go 常驻)<br/>ThreadStore + EventBus + ApprovalBridge"]
        Core["internal/loop + tools + policy<br/>sandbox + memory + skills + MCP"]
        EV[("events.jsonl<br/>seq 事实源")]
    end

    UI -->|JSON-RPC over stdio| Relay --> Daemon
    Web -->|WSS| GW --> Daemon
    Daemon --> Core
    Core --> EV
    Daemon -.重连补拉.-> EV
```

**要点**：

- **Windows 客户端不直接 `wsl.exe harness -task ...` 然后解析 stderr**。而是在 WSL 里跑一个 `harnessd`，Windows 侧通过 `wsl.exe` 起一个极小的 stdio 中继连到它。这样断线、重连、审批、多端共享全部可控。
- **Web 端先做「本机遥控」**：Gateway 只在 `127.0.0.1` 监听，Web UI 由 daemon 静态托管（类似 Antigravity LS 内嵌页 / dsh web）。远端访问作为后续可选的出站中继。
- **桌面壳保持薄**：只负责会话列表、事件时间线、diff 视图、审批卡片、文件树；所有动作发 JSON-RPC。
- **项目目录迁到 ext4**：`~/code/ai_agent`，Windows 侧用 `\\wsl$\Ubuntu\home\<you>\code\...` 访问。这条不做，后面所有性能优化都是徒劳。

### 5.3 协议草案（建议直接写进 `docs/protocol-v1.md`）

```
initialize(clientInfo, protocolVersion) -> { serverVersion, capabilities }
thread.create / thread.resume / thread.fork / thread.list
turn.start(threadId, input, policySnapshot?) -> { turnId }   # 只表示 accepted
turn.steer(turnId, instruction) / turn.cancel(turnId)
item 事件推送（notification）：
  item/started | item/*/delta | item/completed
  turn/started | turn/completed
  server.request approval { id, threadId, turnId, itemId, risk, preview, ticket, expiresAt }
  client -> server.request/response { id, decision: once|session|always|deny, ticket }
event.subscribe(threadId, afterSeq) -> 历史补拉 + 实时流
```

必须写进 v1 的约束：

- 所有 `id` 用不透明字符串；审批 `ticket` 一次性、短期、不进 URL/日志。
- `client_message_id` 做幂等键，同 thread 内重复提交返回同一结果。
- 路径字段**一律是 WSL Linux 绝对路径**，服务端用现有 Scopes 再校验一次。
- 重连时先补历史事件，再重放未决 `server.request`，最后订阅实时流——顺序不能乱（Codex rejoin 的顺序就是必须的）。
- protocolVersion 不兼容时 fail fast，不要静默降级。

### 5.4 关键决策点（建议按此顺序拍板）

1. **项目放哪**：ext4 还是 `/mnt/d`。→ 强烈建议 ext4。
2. **Web 是哪一种**：本机遥控 / 云执行。→ 先本机遥控。
3. **桌面壳**：Electron（生态）vs Tauri（体积/权限）vs Wails（Go 亲和）。→ 建议先做 Tauri 或 Wails 的薄壳原型，用同一套协议验证；壳可替换是关键。
4. **WSL↔Windows 通道**：mirrored localhost TCP vs `wsl.exe` stdio 中继。→ 建议 stdio 中继为默认，TCP 为可选（Win10 无 mirrored 时兜底）。
5. **凭据位置**：`config.local.json` 里的明文 key 不能进 Windows 客户端/Web。→ daemon 侧移到 WSL keyring / 600 权限 env 文件；客户端只拿会话 token。

---

## 6. 落地路线图

| 阶段 | 交付物 | 验收点 |
| --- | --- | --- |
| **P0：协议先行** | `docs/protocol-v1.md`；`cmd/harnessd` 骨架；`initialize` + ThreadStore + 事件补拉 | 用 Go 测试客户端能跑完一个 fake run；无 UI |
| **P1：桌面薄壳** | Windows 客户端：会话列表 + 事件时间线 + 审批卡片 + 文件树；stdio 中继 | 在 Win10/11 上能审批一个 `delete`，断线重连后审批卡片还在 |
| **P2：Web 遥控** | 本地 Gateway + Web UI；单条多路复用流 + `Last-Event-ID` 游标 | 多标签页同时看一个 thread 不重复 final；关标签页任务继续 |
| **P3：安全与发布** | 会话 token、发送者白名单、签名 + 自动更新、灰度 | 模拟 token 泄露不能驱动 agent；升级失败能回滚 |
| **P4：可选** | 出站中继远程访问；执行世界 provider 抽象（远程沙箱）；云模式 | 断网时 daemon 仍能跑本地任务 |

---

## 7. 待验证 / 风险

- **WorkBuddy 客户端框架与流式协议细节**官方未披露，报告中 Electron/Tauri 属推测，勿当作事实。
- **DeepSeek Harness 的 WSL 专项支持**未找到官方文档；只确认「执行世界可整体指向远程沙箱」的机制描述。
- 各产品的版本号、套餐、平台门槛（尤其 Antigravity 的 Win11 24H2 + 2026-08 更新、Codex WSL1 弃用）变化快，落地前需复核官方文档。
- 第三方逆向资料（Claude Desktop 技术栈、Antigravity LS 结构、cc-haha 拓扑）只用于理解设计思路，**不要当作稳定接口依赖**。
- 你的 `-record` 评测录像会把 assistant/tool 原文写进事件文件；做 Web 展示时要注意**脱敏**（TODO #16 的 P0 项）。

---

## 附录：主要来源

**官方 / 一手**

- OpenAI, *Unlocking the Codex harness: how we built the App Server* — https://openai.com/index/unlocking-the-codex-harness
- Anthropic, *Platforms and integrations* — https://code.claude.com/docs/zh-CN/platforms
- Anthropic, *Claude Code Desktop 在 WSL 中* — https://code.claude.com/docs/zh-CN/desktop-wsl
- Anthropic, *在云端开始使用 Claude Code* — https://code.claude.com/docs/zh-TW/web-quickstart
- Microsoft, *WSL 互操作* — https://learn.microsoft.com/zh-cn/windows/dev-environment/wsl-interop
- WebSocket.org, *WebSockets and AI: Why LLMs Are Moving Beyond SSE* / *AI Token Streaming: From SSE to Durable Sessions*

**社区 / 逆向（仅作实现参考）**

- *Claude Code Handbook — Remote Connection* — https://joeyyu23.github.io/claude-code-handbook/en/book3-architect/08-remote-connection
- cc-haha 架构总览 — https://github.com/woshizhangxiaohao/cc-haha/blob/main/docs/internals/index.md
- *Antigravity 官方客户端逆向指南* — https://github.com/Mag1cFall/Antigravity2API/blob/main/docs/reverse-engineering.md
- *Codex App-Server Contract* — https://www.wineandchord.com/books/codex-from-source/chapter-14.html
- fibo `docs/internals/threads.md`（单流多路复用实战）— https://github.com/zack-o-zack/fibo/blob/main/docs/internals/threads.md
- *Claude Code in WSL: the problems and their fixes* — https://continuumcode.ai/guides/claude-code-wsl/
- *30 tips and tricks with Claude Code CLI on WSL*（Windows PATH 实测数据）— https://rizz.dev/blog/claude-code-cli-wsl-tips
- Electron / Tauri 安全与自动更新对比 — https://www.safeguard.sh/resources/blog/electron-vs-tauri-security-tradeoffs , https://dawloom.com/blog/desktop-auto-update-strategies
