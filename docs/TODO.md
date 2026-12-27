# TODO / 待办清单

> 最后更新 2026-12-24。P0 是"阻塞使用"或"高价值"，P1 是 A 档剩余项（另有「P1 缓存治理」一节
> 记录缓存命中率的剩余步骤），P2 是代码审查 backlog。
> 状态：`[ ]` 未开始 · `[~]` 进行中 · `[x]` 完成。

## P0（web search 差分，2026-12-22）

> 差分与设计详见 [web-search-gap.md](web-search-gap.md)。

- [x] **流式路径补回服务端工具上下文（2026-12-24）**：`streamDelta` 解析并累积
  `server_tool_calls` / `annotations`，`response()` 写入 `schema.Message` 供下一轮原样回传；
  流式 400 直接降级重试并置位 `serverToolsOff`。单测 `TestOpenAIChatStreamPreservesServerToolContext`
  / `TestOpenAIChatStreamServerTools400Fallback`。
- [ ] **daemon 接入 web search**：`assembly.go` 目前 serverTools 恒为空、prompt 写死"No web search"，
  把 `llm.DeepSeekWebSearch()` 按配置注入 RealRunner/loop，Web 对话与 CLI 同口径。
- [ ] **config.set web_search 运行时生效**：现在只改脱敏视图与 `config.local.json`，provider/prompt
  在 daemon 启动时构造完不再变；改为每次 Chat 前按当前配置视图构造 ServerTools（或 provider 热更新）。
- [ ] **显式 `web_search` / `web_fetch` 工具 + 兜底 provider**：默认仍走免费的服务端工具；网关不支持时
  用可配置 provider（DuckDuckGo 免 key / SearXNG 自托管）完成搜索；fetch 带 SSRF 校验/超时/截断。
  支持 `count/country/language/freshness/domain_filter` 参数与工具授权链。
- [ ] **结果缓存**：按 provider + query + filters 做 15 分钟 TTL 缓存，落 `data-dir/web/cache/`，
  命中写 `calls.jsonl`。
- [ ] **引用可见**：`annotations` 解析成 citations → item payload → 前端来源链接；审计记录
  query / provider / 结果数 / 缓存命中。
- [ ] **P1**：provider 自动检测与回退（Brave/Tavily/Perplexity/Exa…）、`signature` 外置 blob、
  `-web-test` 诊断命令、`x_search`、Browser 兜底。（流式 400 直接重试已于 2026-12-24 完成）

## P0（功能差分：定时任务 + 消息通道，2026-12-21）

> 差分与设计详见 [feature-gap-vs-openclaw.md](feature-gap-vs-openclaw.md)。

**地基**
- [x] **daemon 生命周期 pin（2026-12-24）**：`Server.Pin/Unpin/Pinned` + `IdleWatcher.Hold/Unhold`，
  任意 pin 存在时彻底暂停空闲倒计时；`-pin` flag 可启动常驻；`monitor.snapshot` 的 `system.pins` 可见。
  单测 `TestSystemPinPreventsIdleExit`。
- [x] **协议存根清理（2026-12-24）**：`turn.edit`、`file.read/diff/action`、`skill.list` 真实实现；
  `background.list` / `scope/grant.list` 保持兼容空列表并在协议文档标注；能力位打开
  `workspaces/files`（`background` 无真实系统仍为 false）。单测见 `stub_cleanup_test.go`。

**定时任务（Automations，对标 OpenClaw `src/cron/`）**
- [ ] 任务模型 + 追加式存储（`data-dir/automations/jobs.jsonl`、`runs.jsonl`，revision CAS）
- [ ] 调度器（`harnessd` 内 ticker，`at` / `every` / `cron` + 时区，`(job_id, slot)` 去重）
- [ ] 负载：`agent_turn`（隔离会话 `cron:<jobId>`）与 `command`（沙箱执行、超时、输出截断）
- [ ] 无人值守审批契约（默认 fail-closed，低风险可逆按自动档）
- [ ] 可靠性：错过的运行策略、失败退避、连续失败告警、运行历史
- [ ] 投递：渠道 / webhook / 静默（依赖消息通道）
- [ ] 协议 `automation.*` + CLI `harness automations add|list|show|edit|enable|disable|run|runs|remove`
- [ ] `cron` 工具（模型创建提醒，需审批）+ 审计/监控页接入

**消息模块（Channels，对标 OpenClaw `src/channels/` + Feishu 插件）**
- [ ] `internal/channel` 抽象（入站归一化、出站、路由绑定、去重、健康状态）
- [ ] 飞书适配器：App ID/Secret 鉴权 + 长连接事件订阅（`im.message.receive_v1`）+ 文本收发
- [ ] 会话路由：`sessionKey` → thread 绑定（chat / thread / DM），群聊共享或按人隔离
- [ ] 访问控制：DM pairing/白名单、群白名单、@ 触发、忽略机器人消息
- [ ] 入站可靠性：按 `event_id`/`message_id` 去重、3 秒 ack、异步处理、重启恢复
- [ ] 回复投递：回复原消息/话题、长文本分片、流式卡片更新（节流）、失败降级
- [ ] 审批桥接：`server.request/approval` → 聊天审批（卡片或 `y/s/a`）→ `approval.resolve`
- [ ] 媒体收发（图片/文件入 blob、出站上传）+ 控制命令（`/status /model /reset /followup`）
- [ ] 协议 `channel.*` / CLI `harness channels` / `monitor.snapshot` 通道状态
- [ ] 第二通道 Telegram（验证通道抽象）

**P1 通用补齐**
- [ ] HTTP Webhook 入口（`POST /hooks/wake`、`POST /hooks/agent` + token 鉴权）
- [ ] Heartbeat（用内置周期 automation 实现）
- [ ] 真实后台任务（作业注册表、输出流、cancel、`background.*` 事件）
- [ ] daemon 装配差集：`spawn_agent`、microVM/jail、`policy.json`、服务端 web_search

## P0（网页端体验反馈，2026-12-20）

- [x] **流式输出支持（2026-12-20）**：token 级 SSE 全链路打通——`llm.StreamingProvider`
  可选接口 + `OpenAI.ChatStream`（SSE 分片解析、tool_calls 分片拼接、usage 归一）→ loop
  检测接口逐片 emit `KindLLMDelta` → daemon 转 `item/delta` → 前端累积显示。网关不支持时
  自动降级同步 `Chat`。实测真模型 85 个 delta 分片在 0.53s–0.96s 陆续到达，文本完整。
  单测 `TestOpenAIChatStream`（SSE 解析 + 非 SSE 拒绝）、`TestSessionStoreStreamingDeltaNoDuplicate`。
- [x] **发送消息后消息内原样展示（2026-12-20）**：用户消息链路本就原样（daemon 直接存
  `{"text": input}`，WS 实测多行/制表符/HTML 标签/引号/反斜杠/emoji 一字不差；前端 `esc()`
  + `white-space:pre-wrap` 原样显示且防 XSS）。回归测试 `TestM5UserMessagePreservedVerbatim`。
  **附带修复**：流式开始时先渲染空虚线框再填字很奇怪——改为首个 delta 才建 item（文本直接
  出现），in_progress 从虚线框+光标块改为文本末尾小「运行中」标。
- [x] **审计消息根据对话分组（2026-12-20）**：`CallLogSink` 加 `threadID`（daemon 侧
  `NewCallLogSinkWithThread(path, threadID)` 写进每条 calls.jsonl 记录）→ `insight.Call/AuditEntry`
  加 `ThreadID` 并透传 → 前端 `AuditEntry` 加 `thread_id`，审计页按对话分组（无 thread 的 CLI
  历史归"其他"组）。单测 `TestCallLogSinkWithThreadWritesThreadID`；WS 实测 audit.list 条目
  带 `thread_id`，按对话聚合正确。

## 本轮完成（2026-11-30）

- [x] **沙箱隔离（namespace 档，11-29）**：`-sandbox namespaces`，unshare 起 user/mount/pid/net
  命名空间，空 netns 断网 + 敏感路径 tmpfs 遮罩；默认仍是 `local`（行为不变）。
- [x] **microVM 档（microsandbox，11-29 接好 / 11-30 真机验证）**：`-sandbox microsandbox` + `-tags microvm`；
  只挂工作区、`DefaultEgress=deny`、Close 里 Stop/Remove。真机实测：独立内核 6.12.118、
  冷启动 41s / 热启动 <1s、工作区双向挂载、出网被拦。
- [x] **绕开 GitHub/Docker Hub**：镜像走 registry 镜像前缀，runtime 走 release 镜像站
  （`scripts/msb-runtime.sh`）+ `-sandbox-msb/-sandbox-libkrunfw` 预置路径。
- [x] **（11-29）** 脚本行尾统一 LF（`.gitattributes` 钉 `*.sh/*.py/*.go/*.md/*.json`），修掉
  `bash` 读 CRLF 报 `$'\r': command not found`；顺带修 `read_secret` 的空格路径与
  `migrate-secrets.sh` 的残留提示。

## 本轮完成（2026-11-28）

- [x] **#5 Ctrl+C 两次退出**：交互模式第一次只取消当前轮（会话保留），第二次退出；
  空闲时 Ctrl+C 立即退出（REPL 读 stdin 改到 goroutine，不再卡在 `Scan()`）。
- [x] **#8 权限系统收口**：网络出站纳入授权链（`category=network` / high），
  静态策略从代码内 API 变成 `policy.json`（`-policy` 可指定）。
- [x] **#12 授权抽离收尾**：网络出站 + `policy.json` 两项补齐；子 agent 仍共享同一授权链。
- [x] **文件工具能力**：`read` 支持 `offset` / `limit` 按行分页；新增 `search`（正则 + glob，
  跳过 `.git` / 二进制 / >1 MiB）；`edit` 走 overwrite 判定（11-26 完成）。
- [x] 工具改名 `read`/`write`/`edit`/`list`/`search`/`move`/`delete`；终端只打工具前后两行。

## 本轮完成（2026-11-25）

- [x] **#11 风险校验**：三态判定（safe / needs-approval / denied）+ `Risk` 结构化；
  delete / write / rename / exec 全部改为"先校验再授权"。
- [x] **#12 授权抽离（a/b/c）**：`Authorizer` + 结构化 `Request/Decision`；决策链
  策略 → 已授权 → `-auto` → 人工；交互 `y/s/a` 三档；持久授权 `~/.ai_agent/approvals.json`
  与 `-approvals-list` / `-approvals-revoke`；每次决策写 `calls.jsonl`。

## 本轮完成（2026-11-24）

- [x] **skills 安装到软件目录**：默认 `~/.ai_agent/skills`（`-skills-home` / `skills_home` / `AI_AGENT_HOME`）；
  源支持目录 / zip / tar.gz / http(s) / git；文件夹导入一次装多个，坏的只跳过自己。
- [x] **装了要能读到**：清单缺 `status` 时人工安装按 `validated` 兜底；system prompt 增加技能索引；
  新增 `read_skill` 读 `SKILL.md`（文件工具虽放行技能目录，但按名字定位更稳）。
- [x] **文件工具多范围**：工作区读写；技能 / 记忆目录读写但敏感（覆盖、移动、删除要 Approver）；
  日志数据目录只读。相对路径仍只在工作区解析，绝对路径须落在放行目录内。
- [x] **MCP 客户端**：`server.json` 配置 + stdio JSON-RPC（initialize / tools/list / tools/call），
  工具注册成 `mcp_<server>_<tool>`；`-mcp-add / -mcp-install / -mcp-list / -mcp-test / -mcp-remove`。
  远程 HTTP/SSE 未做，见 [mcp.md](mcp.md)。
- [x] **缓存命中率治理**：见 [cache-hit-rate-plan.md](cache-hit-rate-plan.md)（调研见
  [research/08-cache-hit-rate.md](research/08-cache-hit-rate.md)）。打点（`cached_tokens` / 命中率）、
  system prompt 去掉 cwd、压缩不再就地改写历史、水位 33% → 70%、cache break 告警 + `scripts/cache-report.sh`。
  剩余项见 #13–#17。

## 本轮完成（2026-11-23）

- [x] **#1 记忆压缩**：见 [token-budget.md](token-budget.md)。实测 30 步会话累计 875,519 token，
  其中 95% 是重复发送的历史。已落地：窗口切分 + 确定性摘要 + 工具结果裁剪 + 预算三拆。
- [x] **#7 web_search**：改为 provider 级**服务端联网工具**（`deepseek_web_search` /
  `deepseek_read_url`），不再走 skill + 独立搜索接口。
  原因：DeepSeek 自 2026-11-18 12:00 起，模型自己触发的服务端搜索/抓取**不计费**，只按 token 计费；
  而直连 `/v1/tools/search` 仍按每千次成功请求收费。免费方案只能在 provider 层实现（skill 走的是收费接口）。
  网关不支持时自动降级为不带服务端工具重试，不会把 run 拖死。
- [x] **#10 调用日志**：新增 `var/logs/calls.jsonl`，`llm.request/response`、`tool.call/result`、
  `memory.compacted` 各一行，含 step / 消息数 / 估算 token / 实际 usage / 是否裁剪。
- [x] **#3 记忆分层**：MD 真源（user/project/session）+ 仓库内 `runlog/ai-agent/` 默认根 + 派生索引（倒排/向量）+ `memory_note` / `memory_recall` 工具。原 F:/ai-agent/ 已迁移。
- [x] **#2 终端彩色输出**：`internal/termio`（TTY + NO_COLOR 检测），日志 `[Info]/[Warn]/[Error]` 标记、
  verbose 事件流、交互错误与上下文行均着色；只染 stderr/stdout，`app.log` 保持纯文本。新增 `-color`。
- [x] **#8 删除权限（先做最小版）**：`delete` 锁在 `-dir` 内、拒 symlink / 递归，
  经 `tools.WithApprover` 人工确认；交互模式复用 REPL scanner 弹 `y/N`，非交互默认拒绝。
- [x] **运行结束打印上下文用量**：`Result.ContextTokens/ContextLimit`，run.finished 事件与
  交互每轮都回显 `context=used/limit (pct)`，与累计 `total_tokens` 分开。

---

## P0（本次新增，来自实际使用反馈）

### [x] 1. 记忆压缩（token 超限）
- **现象**：交互多轮后 `token budget exceeded: used 532785, limit 500000`。
- **实际取证**：`var/runs/20261122-115112-015590` 共 30 次 LLM 调用，
  prompt 830,945 / completion 44,574，单次上下文最大 46,930 —— 累计是上下文的 18.7 倍。
- **根因**：① 只有一个 `max_tokens` 闸，判的是**累计**用量，却被当成上下文预算；
  ② 历史只增不减，每步全量重发；③ 工具结果原样入库（单条最大 13.5KB）；
  ④ 交互会话跨轮不整理，第 2 轮起步就是 30K。
- **已落地**：
  - `memory.Compact`（窗口切分 + 确定性摘要 + UTF-8 安全裁剪）+ `Store.Replace`；
  - `loop` 每步估算，超 `compact_at_tokens`（默认 40K，成本闸）即压缩，最多两轮递进收紧；
  - 预算拆成 `compact_at_tokens`（压缩水位）、`context_limit`（单次请求硬上限，默认 120K）
    与 `max_tokens`（累计成本，默认 200 万）；
  - 工具结果入库前按 `tool_result_chars`（默认 6000）裁剪。
- **详见**：[docs/token-budget.md](token-budget.md)

### [x] 2. 终端彩色输出（交互模式）
- 已落地 `internal/termio`：TTY + NO_COLOR 检测，`-color=auto|always|never`。
  工具调用青 / LLM 蓝 / 错误红 / reasoning 灰 / 次要信息暗；logx 的 `[Info]/[Warn]/[Error]` 标记着色，
  但只染 stderr，`app.log` 与 `calls.jsonl` 仍为纯文本。
- 未完成：Ctrl+C 第一次只中断当前 turn、第二次才退出（当前仍是 `signal.NotifyContext` 直接取消）。

### [x] 3. 记忆按类型分文件
- 默认根在**仓库内**：`runlog/ai-agent/memory`（真源）+ `runlog/ai-agent/var`（派生/日志），
  相对路径在 Windows 与 WSL 下通用；原 `F:/ai-agent/` 已迁移。WSL 用 `bash scripts/run-wsl.sh`。
- 四层已落地：
  - **用户记忆**：`memory/user/` — MD 真源，一个事实一个文件（subject → 安全文件名）；
  - **工作记忆**：`memory/project/` — 本仓库约定/架构决策；
  - **会话记忆**：`var/runs/<runID>/messages.jsonl` — 本次会话消息流（原 JSONLStore）；
  - **长期索引**：`var/index/` — 倒排 + 64 维哈希向量，派生、stat+sha256 增量、可删除重建。
- 纪律：agent 只能通过 `memory_note` 写 `session/<runID>/candidates.md`；
  `memory_recall` 只读索引；长期层由人/蒸馏器审阅后写入。
- 注入：启动时把 user + project 拼成 Markdown，用 `<UNTRUSTED_CONTENT>` 包裹，
  按整行保尾截断到 `-memory-budget`（默认 6000 字符）。
- 拒绝写入疑似凭据（防止 MD 进 git 造成永久泄露）。
- 注意：FTS5/sqlite-vec 因 go.mod 零依赖、无 CGO 未采用；纯 Go 实现覆盖同等召回需求，接口可替换。

### [x] 4. harness 内部状态一律写 data-dir，绝不写 workdir
- **审计结果（2026-11-23，全量 grep `os.Create|os.WriteFile|os.MkdirAll|CreateTemp`）**：
  - `event/`、`memory/`、`logx/`、`event/calllog.go` → 全部落在 `data_dir`（`var/runs/...`、`var/logs/...`）✓
  - `skills/`（`create_tool` 写 tool.json / main.py / SKILL.md）→ 落在 `skills_dir`（绝对路径，与 workdir 无关）✓
  - `tools/builtin.go` 的 `write` / `move` → workdir，**这是 agent 的任务产出，应当如此** ✓
  - 唯一残留：`skills.defaultArgvRunner()` 的兜底 `policy.WorkDir = "."`（仅当调用方没注入 runner 时生效），
    此时 smoke test 的 cwd 是进程 cwd。生产路径已由 `main` 注入带 workdir 的 runner，风险低；
    建议后续把兜底改成 `os.MkdirTemp` 的临时目录。

### [x] 5. 交互模式退出前确认
- 敲 `/exit` / `/quit` 时提示 `exit? [y/N]`，输入 `y` 才退出；直接回车 / 其它输入继续会话。
- `Ctrl+C`：第一次只取消当前 turn（`interrupts.ArmTurn` 登记派生 ctx），会话继续；
  第二次退出整个 run，并把信号交还默认处理（第三次可立刻结束进程）。
- 空闲时 Ctrl+C 立即退出：REPL 的 `scanLine` 把 `Scan()` 放进 goroutine，`select` 监听 ctx。

---

## P1（本次新增：能力与安全）

### [x] 6. web_fetch 内置工具
- **决策变更**：不再单独写 Go 版 `web_fetch`。DeepSeek 服务端 `deepseek_read_url`
  已经覆盖「读一个 URL 并转成正文」，且**工具调用不计费**；自己实现还要背 SSRF 防护。
- 需要抓取内部/任意外部页面时，先用 `deepseek_read_url`；确实需要绕过模型、由代码控制
  SSRF 白名单时再补 Go 实现（`net/http` + 解析目标 IP + 禁内网/环回/链路本地 + 15s 超时 + 512KB 截断）。

### [x] 7. web_search 接入 DeepSeek 服务端工具（免工具费）
- **结论修正**：原计划「用 skill 包 SearXNG / 自建搜索」改为 **provider 级服务端工具**。
  理由（2026-11 官方计费口径）：模型自己触发的服务端搜索/抓取**不计工具费**，只按 token 计费；
  代码直连 `/v1/tools/search` 仍按每千次成功请求计费。**免费的那条路只能在 provider 层实现**，
  skill 走的是收费接口，天然做不到免费。
- 实现：
  - `llm.Request.ServerTools` → 序列化为 `tools:[{"type":"deepseek_web_search","name":...}]`；
  - 多轮把 `server_tool_calls` / `annotations` / `reasoning_content` **原样回传**
    （否则之前读过的网页不再进上下文）；
  - 解析 `usage.server_tool_use`（tool_search / tool_fetch / tool_image_search）做观测；
  - 网关返回 400 时自动去掉服务端工具重试一次，并永久关闭该 provider 的该能力。
- 配置：`llm.web_search = "deepseek" | "off"`，命令行 `-web-search`。
- 保留：未来要换 Bing/Serper/SearXNG，再加 skill 通道即可（接口不变）。

### [x] 8. 权限系统（危险操作需权限 + 人工确认）
- 已做最小版：`delete` 走 `tools.Approver` 人工确认（交互模式 y/N，非交互默认拒绝），
  且锁在 `-dir` 内、拒 symlink / 递归删除。
- 已做（2026-11-23 追加）：
  - 删除被用户拒绝后，**整个会话内**再次请求直接挡掉、不再弹确认；普通聊天不解除，
    只有用户明确再次提到该路径才通过 `GrantDeletions` 恢复询问（避免每轮重复打扰）。
  - 本轮经 `write` 写出的程序若被 `exec` 命令引用（`go run wxcheck/main.go`、
    `go run ./wxcheck` 等），执行前必须人工确认；非交互默认拒绝，拒绝后同轮不重试。
  - system prompt 明确服务端工具名（`deepseek_web_search` / `deepseek_read_url`）并要求优先使用，
    避免模型误判"无联网工具"而写临时 Go 程序抓网页。
- 已由 #11 / #12 收口：风险三态校验、授权链、`policy.json`（allow/deny/ask）、网络出站确认。
  遗留的"工具权限标签（Annotations）"并入 #12 的后续项，不再单独跟踪。

### [x] 9. 凭据处理：脚本不要 source 整个 profile（安全）
- **根因**：`init-config.sh` / `env-check.sh` / `llm-smoke.sh` / `run-task.sh` 里都写了 `source ~/.zsh_profile`，它会**重新执行** profile 里的 `export HUGGINGFACE_TOKEN=...` 和 `export TOKEN_HUB_APIKEY=...`，于是这两个明文凭据被导入了 shell 环境，进而被安全扫描标记进会话记录。
- **正解**：harness 二进制其实已经用 `config.ParseEnvFile` **只解析不执行**（正确）；要改的是这些辅助脚本——别 `source`，改用只读单个 key 的方式（或直接交给 harness 的 dotenv 解析）。
- **已落地（2026-11-28）**：脚本改用 `scripts/lib-key.sh` 的 `read_secret` / `secret_source`，
  查找顺序与 harness 的 `config.DefaultEnvFiles` 一致（`~/.config/ai-agent/env` → `~/.zsh_profile` → `~/.profile`），
  只解析不执行；新增 `scripts/migrate-secrets.sh` 把 key 迁到 600 的 env 文件（不打印值、不改 profile）。
- **仍需人工**：删除 `~/.zsh_profile` 里的明文行并轮换两个 token（脚本会在末尾提示）。

### [x] 10. 调用日志：tool 调用与 llm 调用单独记录
- 已新增 `internal/event/calllog.go`：`var/logs/calls.jsonl`，一行一条，
  记录 `llm.request / llm.response / tool.call / tool.result / memory.compacted`。
- 字段：`step`、`messages`、`estimated_tokens`、`usage`（prompt/completion/total/server_tool_use）、
  `tool`、`is_error`、`clipped`、`output_bytes`、`dropped`/`tokens_before`/`tokens_after`（压缩）。
- 与 #2 联动仍待做：交互模式下用彩色在终端实时展示这两类调用（工具=青色、LLM=蓝）。

### [x] 11. 沙箱风险校验：把"能不能做"和"要不要问"分开
- **已落地**（2026-11-25，`internal/tools/risk.go`）：
  - `assessFileAction` 统一产出 `Risk`（level / category / scope / targets / reversible）与三态
    `VerdictSafe / VerdictNeedsApproval / VerdictDenied`；`assessExec` 覆盖自写程序执行。
  - 工作区：写/移动 = safe，删除 = needs-approval（medium，不可回滚）；
    技能/记忆目录 = needs-approval（high，覆盖/移动归一成 `write-software`）；日志数据目录 = denied。
  - `delete` / `write` / `move` / `exec` 都已改为「先校验、再授权」，
    多路径 / rename 两端用 `combineAssessments` 取更严的判定。
- **未做**：`exec` 命令涉及的路径粗粒度 scope 校验（现在只判"是否执行本轮写出的程序"）。
- **补充（2026-11-25）**：MCP 调用已归入同一套判定——`policy.AssessMCPCall`
  在 `require_approval: true` 的服务器上产出 `CategoryMCPCall / high`，见 #12。

### [x] 12. 申请授权：抽离 Authorizer，为自动授权铺路
- **已落地**（2026-11-25，`internal/policy/auth.go` + `grants.go`；M1 已从 tools 抽出）：
  - `Authorizer{Authorize(ctx, Request) (Decision, error)}`；`Request` 结构化（tool / category / level /
    scope / targets / reversible / summary / details / preview），`Decision` 带 `once / session / always`。
  - `Engine` 决策链：策略 `Rule{Tool,Category,Scope,Effect}` → 已授权（`GrantStore`）→
    `-auto` 自动授权 → 人工确认；无通道 fail closed。
  - `GrantStore`：session 只在内存，always 写 `~/.ai_agent/approvals.json`（0600，30 天过期，
    key = tool + category + scope + 排序后的 targets），支持 `-approvals-list` / `-approvals-revoke`。
  - 交互确认支持 `y / s / a` 三档；每次决策写 `calls.jsonl`（`approval.decision`）与 `app.log`。
  - `-auto` 边界：低风险全放行；中风险仅"工作区内 + 可回滚"；删除/执行/软件目录仍问人或拒绝
    （有 `TestAutoDoesNotApproveDelete` / `...SoftwareOverwrite` 兜底）。
- **已补（2026-11-25）**：d 的前半——MCP 工具调用纳入授权链（`server.json` 的
  `require_approval: true` 逐次确认，粒度 server+tool，`-auto` 不放行 high）。
- **已补（2026-11-28）**：网络出站纳入授权链（`exec` 识别 `git clone/fetch/pull/push`、
  `go get`、`go mod download` 与 curl/wget 等，`CategoryNetwork` / high）；
  静态策略支持 `policy.json`（`-policy` 覆盖路径，启动即校验，非法 effect 直接失败）。
- **未做**：子 agent 的"只能更严"仍靠共享 Registry + 同一 Authorizer 继承，没有显式降级；
  `exec` 命令涉及的路径仍未做粗粒度 scope 校验（见 #11）。

---

## P1（缓存治理剩余，2026-11-24）

> 方案与取舍见 [cache-hit-rate-plan.md](cache-hit-rate-plan.md)。P0/P1/P2.1/P2.3/P4 已完成，
> 下面是从「已止血」走到「真省」的四步。**共同前提：先拿到真实基线（#16）再动手**，
> 否则改完也不知道有没有用。

### [x] 13. 缓存观测与断裂告警

- [x] `schema.Usage` 增 `CachedTokens` / `CacheWriteTokens` / `CacheHitRate()`，`Add()` 累加；
      `openai.go` 四路归一（OpenAI details → Anthropic cache_read → DeepSeek hit → `prompt - miss` 反推）。
- [x] 单步/累计命中率写 `llm.response` 事件与 `calls.jsonl`；run 结束打汇总行；CLI 汇总加 `cache:` 行。
- [x] cache break 检测（跌幅 >5% 且 >2000 token）→ warn + `cache_break` 事件字段。
- [x] `scripts/cache-report.sh`：每步命中率曲线 + 累计 + 断裂点。

### [x] 14. 压缩改成 append-only + 读时投影（P2.2）

- **现状**：`Compact()` 用 `Rewriter.Replace` 重写消息数组，压缩那一次前缀必然失效
  （已保证只失效一次、不就地改旧消息）。
- **目标**：原始消息只追加；压缩时写一条 `memory.compacted` 事件（digest 文本 + 被折叠的 seq 范围），
  `Messages()` 读时投影成 `[digest] + [未折叠消息]`。对齐 DeepSeek Harness 的 `surfaceOp: replace`
  ——**日志是唯一真源，模型看到的是投影**。
- **收益**：压缩后原文仍可回溯（排查"为什么模型忘了需求"），且未来可做"按需展开旧区间"。
- **成本**：memory 接口要加投影层，`JSONLStore` / `MemStore` / recall 索引都要跟着改；影响面最大。
- **已落地（2026-11-28）**：新增 `memory.Folder`（`Fold(ctx, digest, folded)`）；
  `MemStore` / `JSONLStore` 都实现，`Messages()/Len()/EstimateTokens()` 返回投影；
  折叠记录落 `messages.jsonl.folds`（`{after, digest}`，后写覆盖先写），`messages.jsonl` 保持纯追加。
  `Compact()` 优先 Folder、`Rewriter` 兜底（`CompactStats.Mode` 记录），loop 的压缩能力检查同步放宽。
- **验收**：同一 run 压缩后 `Messages()` 与旧行为等价（条数/内容），`messages.jsonl` 原始条数不减，
  重开进程投影一致，二次折叠承接旧摘要。`memory_recall` 检索的是 facts 目录，压缩从不触碰，因此不受影响。

### [x] 15. 大工具结果 spill + `read_blob`（P3）

- **现状**：`ClipToolResult` 在写入 memory 前就地截断（`tool_result_chars=6000`），不可逆；
  服务端联网工具的 `signature`（内含整页正文）也不再逐步剪枝，窗口里最多 10 条带正文。
- **目标**：超阈值结果落 `var/runs/<run>/blobs/<sha256>.txt`，窗口里只放
  `head 4096 + 省略标记 + tail 1024 + 指针`，新增 `read_blob` 工具按 id 回读。
- **关键约束**：替换必须发生在「内容首次进入上下文时」，不能事后回改（否则又是一次前缀破坏）；
  `read_blob` 必须在会话开始就注册好，中途加工具会毁掉整段缓存。
- **顺带解决**：signature 外置后，窗口 token 回落，不再依赖"剪枝"这种破坏前缀的手段。
- **已落地（2026-11-28）**：`internal/blob` 按 sha256 落 `runs/<runID>/blobs/<id>.txt`（同内容去重）；
  `memory.Spill` 在**首次进上下文时**把超阈值结果换成 `head 4K + 指针 + tail 1K`，落盘失败退回截断；
  `read_blob` 支持按行分页（与 `read` 同语义）；工具在会话开始时注册，声明哈希不变。
- **仍未做**：服务端联网工具的 `signature`（内含整页正文）还没有外置，窗口里仍可能被大段正文占满；
  需要 provider 层在构造请求时把 signature 也换成 blob 指针。

### [ ] 16. 真实基线：验证 H1–H4

- **要回答的四个问题**（阈值见方案文档第 4 节）：
  H1 改造前命中率是否 <50% ｜ H2 主因是否是压缩 ｜ H3 改后能否 ≥85% 且成本降 ≥40% ｜ H4 水位 70% 是否撞窗口。
- **做法**：指向真实 provider 跑同一条 20+ 步任务 → `bash scripts/cache-report.sh` 看曲线。
  H1 需要**改造前**的对照：基线是 `c1e813f`（缓存改动 `3aedf71` 的父提交），
  用 `git worktree add /tmp/base c1e813f` 拉一份旧代码跑同一条任务，别在主工作区 `stash`。
- **前置已就绪（2026-11-30 核对）**：`config.local.json` 的 model/base_url 已配，
  `TOKEN_HUB_APIKEY` 在 `~/.config/ai-agent/env`（不在 profile 里了）。
- **成本**：真实 run 每一步都重发全量历史，20+ 步 + 两次对照（改造前/后）是实打实的 token 支出，
  跑之前先确认预算。
- **注意**：fake provider 恒为 0%，只能验流程不能验效果。

### [x] 17. 子 agent 的 prompt 去掉 workDir

- **现状**：`cmd/harness/dag.go` 的 `childPrompt` 仍 `fmt.Sprintf` 了 `workDir`，
  没走主 agent 的 `EnvNotice` 机制。
- **影响**：子 agent 是独立前缀、生命周期短，比主 agent 轻；但跨会话无法复用，
  且与主 agent 的约定不一致（后人容易照抄错的）。
- **做法**：`sub.Config` 增 `EnvNotice`，childPrompt 只留身份与任务，cwd 走首条 user 消息。
- **已落地（2026-11-28）**：`sub.Config` 增 `EnvNotice`，`loop.Options` 原样透传；
  新增 `cmd/harness/childprompt.go` 集中两个子 agent 前缀（`dagChildPrompt` / `spawnChildPrompt`），
  两者都不接受 workDir 参数；cwd 统一由 `envNotice(workDir)` 注入首条 user 消息，
  与主 agent 共用同一个 helper。
- **验收**：DAG 冒烟通过；测试断言同一任务的前缀在不同 cwd 下逐字节相同，且不含 cwd 字符串。

---

## P1（A 档剩余）

- [x] **沙箱隔离（namespace 档，2026-11-29）**：`sandbox.backend=namespaces` 走
  `unshare --user --map-root-user --mount --pid --fork --mount-proc --kill-child --net`：
  空 netns（断网）、PID 隔离、敏感路径用空 tmpfs 遮罩；`local` 仍是默认（行为不变）。
  `fallback_local` 在 user ns 不可用时回退并 Warn，不静默降级。
- [x] **microVM 档（microsandbox，2026-11-29）**：`-sandbox microsandbox` + `-tags microvm` 构建。
  kvm 组已加（`usermod -aG kvm`，`/dev/kvm` 可读写）；后端实现 `sandbox.MicroVMRunner`
  （懒/构造即起 VM、只挂工作区、`DefaultEgress=deny`、stdin 走 exec stream、Close 里 Stop+Remove），
  默认构建不引 cgo（SDK 依赖被 `//go:build linux && cgo && microvm` 隔离）。
- [x] **microVM 真机 e2e（2026-11-30）**：`registry-1.docker.io`/GitHub 直连不通，
  但可绕开——镜像走 registry 镜像前缀（`docker.m.daocloud.io/library/alpine:3.19`），
  runtime 走 release 镜像站（`gh-proxy.com` 下 `msb` + `libkrunfw`，`sha256sum -c` 校验）
  再用 `-sandbox-msb/-sandbox-libkrunfw` 指过去。实测冷启动 41s、热启动 <1s，
  VM 内独立内核 6.12.118、工作区双向挂载、出网被 deny。`TestMicroVMRealVM` 固化，
  默认跳过，`AI_AGENT_MICROVM_E2E=1` 才跑。
- [ ] Langfuse 自托管部署 + OTLP 接入
  （2026-11-30 复核：本机 Docker daemon 仍未启动，`docker version` 连不上 named pipe；
  另外镜像拉取仍需 registry 镜像源）
- [ ] 断点恢复：`event.Replay` 已能做事件回放与 seq 连续性校验，缺的是「checkpoint + 幂等重放」：
  在 `tool.call` 前后落 checkpoint（已完成的工具调用及其结果），恢复时跳过已执行步骤
- [x] **评测集（2026-12-01，MVP）**：`internal/eval` + `harness -eval ./cases`。
  录制侧 `loop.Options.RecordAssistant`（`-record`）把 assistant 原文写进 `llm.response`；
  回放侧 `RecordedTurns` / `ReplayProvider` 按序喂回，`Case.Run` 在临时工作区重跑，
  `Compare` 比对步数/工具序列与参数/token/缓存命中/错误/结束原因/压缩，容差可配。
  已固化 `cases/fake-smoke`（fake 录制，验链路；fake 恒 0% 缓存，不验效果）。
- [ ] **评测集后续**（方案见 [eval-plan.md](eval-plan.md) 第 10 节）：
  **P0** ①录制内容脱敏（`assistant`/`tool.result` 是原文，可能把密钥带进仓库）；
  ②`ERROR` 与 `FAIL` 分离（环境问题不该算代码退化）。
  **P1** ③子 agent 录制（`sub.Config` 透传 `RecordAssistant`）；④产物断言
  （`case.json.expect.files` 的 sha256/contains）；⑤真实用例铺到 5 条（现在只有 1 条 fake smoke）。
  **P2** ⑥失败步最小化；⑦金标准漂移趋势；⑧与 #16 基线联动。

---

## P2（代码审查 backlog，见 code-review-*.md）

- [x] sched/super 的 `emit` 事件写失败上抛（对齐 loop 的 H2 修法）——`emitErr` + `emitFailure()`，
  在 settled / did-not-settle 两个返回点优先上报；不再 `_ =` 丢弃。
- [x] orchestrator 对"绕过 parsePlan 的自定义 planner"也提前校验 blocked_by——建板后统一校验一次，
  报错带 step.id（`step "B" blocked_by unknown step "ghost"`），自依赖单独报 `depends on itself`。
- [x] JoinAny 的 winner-only `in` 单独测试——`TestJoinAnyJoinNodeGetsOnlyWinnerInput`：
  汇聚节点的 input 只含赢家，被取消的输家不得出现。
- [x] `board.Predecessors` 已加（已修）；剩余 low：`positiveInt` 上界（已加 `maxPositiveInt`）、
  `summarize` 转义（改为按内容长度自适应围栏，``` 与 HTML 都无法破坏外层 markdown）、
  `sub` 零值 footgun（loop 现已按 0=不限处理，`sub.Config` 注释写清 MaxSteps/MaxTokens 语义）。
