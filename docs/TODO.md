# TODO / 待办清单

> 最后更新 2026-11-24。P0 是"阻塞使用"或"高价值"，P1 是 A 档剩余项（另有「P1 缓存治理」一节
> 记录缓存命中率的剩余步骤），P2 是代码审查 backlog。
> 状态：`[ ]` 未开始 · `[~]` 进行中 · `[x]` 完成。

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
- [x] **#8 删除权限（先做最小版）**：`delete_file` 锁在 `-dir` 内、拒 symlink / 递归，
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
  - `tools/builtin.go` 的 `write_file` / `rename_file` → workdir，**这是 agent 的任务产出，应当如此** ✓
  - 唯一残留：`skills.defaultArgvRunner()` 的兜底 `policy.WorkDir = "."`（仅当调用方没注入 runner 时生效），
    此时 smoke test 的 cwd 是进程 cwd。生产路径已由 `main` 注入带 workdir 的 runner，风险低；
    建议后续把兜底改成 `os.MkdirTemp` 的临时目录。

### [~] 5. 交互模式退出前确认
- 敲 `/exit` / `/quit` 时提示 `exit? [y/N]`，输入 `y` 才退出；直接回车 / 其它输入继续会话。**（已完成）**
- `Ctrl+C` 第一次只中断当前 turn（不退出），第二次才提示退出。**（未做：当前 `signal.NotifyContext` 会直接取消整个进程 ctx）**
- 落地要点：把 `signal.NotifyContext` 换成自管 channel；turn 用派生 ctx，第一次 Ctrl+C 只 cancel 子 ctx。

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

### [~] 8. 权限系统（危险操作需权限 + 人工确认）
- 已做最小版：`delete_file` 走 `tools.Approver` 人工确认（交互模式 y/N，非交互默认拒绝），
  且锁在 `-dir` 内、拒 symlink / 递归删除。
- 已做（2026-11-23 追加）：
  - 删除被用户拒绝后，**整个会话内**再次请求直接挡掉、不再弹确认；普通聊天不解除，
    只有用户明确再次提到该路径才通过 `GrantDeletions` 恢复询问（避免每轮重复打扰）。
  - 本轮经 `write_file` 写出的程序若被 `exec` 命令引用（`go run wxcheck/main.go`、
    `go run ./wxcheck` 等），执行前必须人工确认；非交互默认拒绝，拒绝后同轮不重试。
  - system prompt 明确服务端工具名（`deepseek_web_search` / `deepseek_read_url`）并要求优先使用，
    避免模型误判"无联网工具"而写临时 Go 程序抓网页。
- 未做：`tools.Tool.Annotations()` 权限标签与 allow/deny/ask 策略层；覆盖写、网络出站尚未纳入确认。
  下一步拆成 #11（风险校验）与 #12（授权抽离），两件事做完才谈得上自动授权。

### [ ] 9. 凭据处理：脚本不要 source 整个 profile（安全）
- **根因**：`init-config.sh` / `env-check.sh` / `llm-smoke.sh` / `run-task.sh` 里都写了 `source ~/.zsh_profile`，它会**重新执行** profile 里的 `export HUGGINGFACE_TOKEN=...` 和 `export TOKEN_HUB_APIKEY=...`，于是这两个明文凭据被导入了 shell 环境，进而被安全扫描标记进会话记录。
- **正解**：harness 二进制其实已经用 `config.ParseEnvFile` **只解析不执行**（正确）；要改的是这些辅助脚本——别 `source`，改用只读单个 key 的方式（或直接交给 harness 的 dotenv 解析）。
- **额外建议**：把密钥从 `~/.zsh_profile` 挪到 `~/.config/ai-agent/env`（权限 600），profile 里不再放明文；两个 token 建议轮换。

### [x] 10. 调用日志：tool 调用与 llm 调用单独记录
- 已新增 `internal/event/calllog.go`：`var/logs/calls.jsonl`，一行一条，
  记录 `llm.request / llm.response / tool.call / tool.result / memory.compacted`。
- 字段：`step`、`messages`、`estimated_tokens`、`usage`（prompt/completion/total/server_tool_use）、
  `tool`、`is_error`、`clipped`、`output_bytes`、`dropped`/`tokens_before`/`tokens_after`（压缩）。
- 与 #2 联动仍待做：交互模式下用彩色在终端实时展示这两类调用（工具=青色、LLM=蓝）。

### [ ] 11. 沙箱风险校验：把"能不能做"和"要不要问"分开
- **现状**：硬拒绝散在三个地方——`tools.Scopes.Resolve`（出允许目录 / symlink 逃逸）、
  `delete_file`（拒 symlink、拒非空目录）、`write_file`（拒写穿 symlink、拒写只读 scope）；
  "要不要问"则由各工具自己拼提示语调 `tools.Confirm`。两件事混在工具逻辑里。
- **问题**：新增一个工具就得重抄一遍路径校验；策略想按"风险档"决策时拿不到结构化信息；
  同一个动作在不同工具里叫法不同（删除/移动/覆盖/执行），无法统一审计。
- **目标**：一次 `Check(ctx, action) (Risk, error)`，三态输出——
  `denied`（硬拒绝，直接报错）/ `needs-approval`（有副作用，交由 #12 决策）/ `safe`（只读或无副作用，直接执行）。
  `Risk` 至少包含：`Level`（low / medium / high）、`Category`（delete / overwrite / move / exec /
  write-outside-workspace / network / mcp-call）、`Targets`、`Scope`（workspace / skills / memory / data）、
  `Reversible`（能否回滚）。
- **校验项**：出允许目录、symlink、递归删除、写只读 scope（以上 denied）；
  覆盖既有文件、移动、执行本轮写出的程序、写软件运行目录、MCP 工具调用（以上 needs-approval）。
  `exec` 目前只有白名单 + 元字符 + 超时，需补一层"命令涉及的路径"粗粒度 scope 校验。
- **验收**：每个工具一张决策表单测（safe / needs-approval / denied 三态），新增工具必须经过同一个 `Check`。

### [ ] 12. 申请授权：抽离 Authorizer，为自动授权铺路
- **现状**：`internal/tools/approval.go` 只有一个 `Approver func(prompt string) bool` + `Confirm`（无回调即拒绝，
  fail closed）。调用点：`delete_file` 全部删除、`write_file` 覆盖敏感目录既有文件、
  `rename_file` 敏感目录移动、`exec` 执行本轮写出程序。交互模式由 `confirmApproval` 弹 y/N，非交互一律拒绝。
- **为什么现在做不了自动授权**（三个耦合点）：
  1. 决策写在工具里：想加"工作区内可回滚的删除自动放行"，得逐个工具改；
  2. 请求只有一句字符串：没法按 tool / path / risk 做规则匹配，也无法审计"谁批的、批了什么"；
  3. 决策只有 bool：缺少 `once / session / always` 的授权粒度，也没有持久化授权。
- **目标**：三层拆开，工具只依赖中间的授权接口。
  1. **风险校验层**（#11）：产出 `Risk`；
  2. **授权层**：`Authorizer interface { Authorize(ctx, Request) (Decision, error) }`，
     `Request{ID, Tool, Risk, Summary, Details, Targets, Preview}`（`Preview` 用于覆盖前展示前几行 / diff），
     `Decision{Kind: allow|deny, Grant: once|session|always, Reason, DecidedBy}`；
     实现：`InteractiveAuthorizer`（现有 y/N，行为不变）、`DenyAllAuthorizer`（非交互默认）、后续 `RuleAuthorizer` / `AutoAuthorizer`；
  3. **策略层**：`Matcher{Tool, MCP, PathPattern, RiskLevel, Category}` → `allow / deny / ask`，按 tier 定优先级，
     子 agent 的策略只能更严（与 `docs/architecture-v0.2.md` 的 policy 分层对齐）。
- **落地顺序**：
  - a. 抽离：`Confirm` 调用点全部改走 `Authorize`，默认行为保持"交互 y/N、非交互拒绝"，补决策矩阵单测；
  - b. 统一展示 + 审计：请求渲染统一带目标路径 / 影响面 / 是否可回滚；每次决策写 `calls.jsonl`
    （`kind: approval.request / approval.decision`），可按 run 复盘；
  - c. 自动授权：`-auto` 档只放行"可回滚 + 工作区内"的 `needs-approval`，
    出工作区 / 删除 / 执行 / MCP 调用仍问人或拒绝；持久授权存 `~/.ai_agent/approvals.json`
    （key = tool + 目标模板 + 风险档，带过期时间），配 `-approvals list|revoke`；
  - d. 覆盖面：MCP 工具调用（`mcp_*`）与网络出站纳入同一条链路，`exec` 的自写程序确认并入。
- **验收**：默认不传 `-auto` 时行为与现在完全一致（回归）；`-auto` 的白名单/拒绝路径各有单测；
  授权决策可在 `calls.jsonl` 查到；撤销持久授权后立即回到询问状态。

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

### [ ] 14. 压缩改成 append-only + 读时投影（P2.2）

- **现状**：`Compact()` 用 `Rewriter.Replace` 重写消息数组，压缩那一次前缀必然失效
  （已保证只失效一次、不就地改旧消息）。
- **目标**：原始消息只追加；压缩时写一条 `memory.compacted` 事件（digest 文本 + 被折叠的 seq 范围），
  `Messages()` 读时投影成 `[digest] + [未折叠消息]`。对齐 DeepSeek Harness 的 `surfaceOp: replace`
  ——**日志是唯一真源，模型看到的是投影**。
- **收益**：压缩后原文仍可回溯（排查"为什么模型忘了需求"），且未来可做"按需展开旧区间"。
- **成本**：memory 接口要加投影层，`JSONLStore` / `MemStore` / recall 索引都要跟着改；影响面最大。
- **验收**：同一 run 压缩后 `Messages()` 与旧行为等价（条数/内容），但 `messages.jsonl` 里原始条数不减；
  `memory_recall` 仍能召回被折叠区间的原文。

### [ ] 15. 大工具结果 spill + `read_blob`（P3）

- **现状**：`ClipToolResult` 在写入 memory 前就地截断（`tool_result_chars=6000`），不可逆；
  服务端联网工具的 `signature`（内含整页正文）也不再逐步剪枝，窗口里最多 10 条带正文。
- **目标**：超阈值结果落 `var/runs/<run>/blobs/<sha256>.txt`，窗口里只放
  `head 4096 + 省略标记 + tail 1024 + 指针`，新增 `read_blob` 工具按 id 回读。
- **关键约束**：替换必须发生在「内容首次进入上下文时」，不能事后回改（否则又是一次前缀破坏）；
  `read_blob` 必须在会话开始就注册好，中途加工具会毁掉整段缓存。
- **顺带解决**：signature 外置后，窗口 token 回落，不再依赖"剪枝"这种破坏前缀的手段。
- **验收**：一次 read 1 MiB 文件后，窗口占用 < 2K token，模型能用 `read_blob` 读回任意区间；
  工具声明哈希不变（P1 的确定性测试仍绿）。

### [ ] 16. 真实基线：验证 H1–H4

- **要回答的四个问题**（阈值见方案文档第 4 节）：
  H1 改造前命中率是否 <50% ｜ H2 主因是否是压缩 ｜ H3 改后能否 ≥85% 且成本降 ≥40% ｜ H4 水位 70% 是否撞窗口。
- **做法**：指向真实 provider 跑同一条 20+ 步任务 → `bash scripts/cache-report.sh` 看曲线。
  H1 需要**改造前**的对照，得 `git stash` 回到 P1 之前跑一次（或 checkout 旧 tag）。
- **注意**：fake provider 恒为 0%，只能验流程不能验效果。

### [ ] 17. 子 agent 的 prompt 去掉 workDir

- **现状**：`cmd/harness/dag.go` 的 `childPrompt` 仍 `fmt.Sprintf` 了 `workDir`，
  没走主 agent 的 `EnvNotice` 机制。
- **影响**：子 agent 是独立前缀、生命周期短，比主 agent 轻；但跨会话无法复用，
  且与主 agent 的约定不一致（后人容易照抄错的）。
- **做法**：`sub.Config` 增 `EnvNotice`，childPrompt 只留身份与任务，cwd 走首条 user 消息。
- **验收**：DAG 跑通；两次不同 cwd 的子 agent 请求，工具声明 + 身份段前缀字节一致。

---

## P1（A 档剩余）

- [ ] 沙箱真隔离：microsandbox（Go SDK，microVM，无 daemon）
- [ ] Langfuse 自托管部署（镜像通道已卡，需先解决 registry）+ OTLP 接入
- [ ] 断点恢复：事件回放 + 幂等重放（事件溯源已有，缺 checkpoint）
- [ ] 评测集：replay 驱动的回归集（改 prompt/循环可量化对比）

---

## P2（代码审查 backlog，见 code-review-*.md）

- [ ] sched/super 的 `emit` 事件写失败上抛（对齐 loop 的 H2 修法）
- [ ] orchestrator 对"绕过 parsePlan 的自定义 planner"也提前校验 blocked_by
- [ ] JoinAny 的 winner-only `in` 单独测试
- [ ] `board.Predecessors` 已加（已修）；剩余 low：`positiveInt` 上界、`summarize` 转义、`sub` 零值 footgun
