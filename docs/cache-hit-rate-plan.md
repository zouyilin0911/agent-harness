# 缓存命中率提升方案（v0.2）

> 承接 `docs/research/08-cache-hit-rate.md`（调研）与 `docs/token-budget.md`（成本诊断）。
> 状态：**P0 / P1 / P2.1 / P2.3 / P4 已落地并通过测试**；P2.2（append-only 投影）与 P3（spill）待排期。
> 效果验证（命中率是否真的上去了）仍需用真实 API 跑基线，见第 4 节。

## 0. 已落地：D0 观测

没有度量就没有优化。这一步先让"命中率"从不可见变成每步一行。

| 文件 | 改动 |
| --- | --- |
| `internal/schema/schema.go` | `Usage` 新增 `CachedTokens` / `CacheWriteTokens`；新增 `CacheHitRate()`（分母用输入总量，脏数据按 [0,1] 截断）与 `UncachedPromptTokens()`；`Add()` 累加缓存字段，使累计命中率可算 |
| `internal/llm/openai.go` | 新增 `cachedTokensFromResponse()`，把三家字段归一：OpenAI `prompt_tokens_details.cached_tokens` → Anthropic `cache_read_input_tokens` → DeepSeek `prompt_cache_hit_tokens` → 用 `prompt - prompt_cache_miss_tokens` 反推 |
| `internal/loop/loop.go` | `llm.response` 事件增加 `cached_tokens` / `cache_hit_percent` / `cumulative_cache_percent`；run 结束统一打一行 `cache_hit 已命中/输入 = xx.x%`；跨过 1024 token 门槛仍零命中时告警一次 |
| `internal/event/calllog.go` | 调用日志派生 `cache_hit_percent` 字段，便于直接 grep 曲线 |
| `internal/schema/schema_test.go` | 命中率边界（脏数据、超量、零输入）与累加语义 |
| `internal/llm/openai_test.go` | 四条解析路径 + 截断保护 |

验证：

```bash
wsl -e bash -lc 'export PATH=$PATH:/usr/local/go/bin && cd /mnt/d/.../agent-harness && go test ./...'
grep -o '"cache_hit_percent":[0-9.]*' runlog/ai-agent/var/runs/<run>/calls.jsonl
bash scripts/cache-report.sh <run-id>
```

口径说明：`PromptTokens` 是**输入总量**，`CachedTokens` 是其走缓存价的部分。DeepSeek 与 OpenAI 都是这个语义；Anthropic 的 `input_tokens` 不含缓存部分，将来接 Anthropic 时需在适配层换算，否则命中率会被低估。

### 0.1 第二批：前缀稳定化 + 压缩止血 + 断裂告警（已落地）

| 文件 | 改动 | 对应方案 |
| --- | --- | --- |
| `cmd/harness/main.go` | system prompt 去掉 cwd，改为「身份/规则 → 记忆快照 → 技能与 MCP 目录」三段顺序；新增 `envNotice`（cwd/platform/date） | P1.1 |
| `internal/loop/loop.go` | `Options.EnvNotice`：只在会话第一条 user 消息注入一次；后续 run 不重复注入 | P1.1 |
| `internal/memory/compact.go` | **删除 `trimInPlace`**：压缩只做「移除 + 摘要」，绝不就地改写旧消息；条数不够切窗口时把窗口压到 `minKeepRecent=2` | P2.1 |
| `internal/loop/loop.go` | 压缩改为单次执行（原来最多压两轮，等于两次全价重写） | P2.1 |
| `internal/loop/loop.go` / `internal/config` / `config.*.json` | 水位默认改成窗口的 70%（84K/120K），并加「窗口 − 输出预留 − 10%」的上限夹取 | P2.3 |
| `internal/loop/loop.go` | cache break 检测：命中数跌幅 >5% 且 >2000 token 时告警，并写入 `cache_break` 事件字段 | P4 |
| `scripts/cache-report.sh` | 从 `calls.jsonl` 出每步命中率曲线 + 断裂点 | P4 |
| `internal/tools/spec_order_test.go` | 工具声明指纹测试：两次构造逐字节一致、且不随 workDir 变化 | P1.3 |
| `internal/loop/loop_test.go` | EnvNotice 只注入一次、system prompt 保持会话无关 | P1.1 |

**P1.2 撤销**：原计划「memory 快照去掉时间戳」不成立。核查 `facts.go` 的 `Snapshot()` 后发现它只渲染 subject + body，不含 `updated` 字段；body 里出现的 RFC3339 时间戳来自 `memory_note` 的真实写入时刻，属于内容变更而非噪声。这一条是审计时的误判，删掉。

---

## 1. 开源机制 → 我们的动作

调研的三家做法，逐条映射到本仓库。**"现状"列是对着代码核过的，不是猜的。**

| # | 机制（出处） | 我们的现状 | 动作 | 成本 | 优先级 |
| --- | --- | --- | --- | --- | --- |
| 1 | 静态在前、动态在后，层间下断点（Claude Code 四层） | system 消息在最前，历史追加在后——结构基本对；但 cwd 和含日期的 memory 快照混在静态段里 | 拆段：静态规则 → 工具指引 → 项目段 → 会话段（后者作为 user 消息注入） | 0.5 天 | P1 |
| 2 | 变化用消息传，不改 system prompt（Claude Code `<system-reminder>` / Codex 追加 `role=developer`） | cwd 直接拼进 system prompt（`main.go:335`） | cwd、时间改由首条 user 消息携带 | 0.5 天 | P1 |
| 3 | 工具集会话内冻结，不增删（Claude Code plan mode / Codex） | 会话内注册一次，已满足；learn 模式新增工具发生在会话前，可接受 | 无需改，但要加"会话中禁止改工具集"的断言测试 | 0.5 天 | P1 |
| 4 | 工具枚举顺序确定性（Codex PR #2611 事故） | `Registry.Specs()` 按注册序（`tools.go:114`）；learned skills 走 `os.ReadDir`，本身有序 | 加 golden 测试：spec JSON 的 sha256 固定 | 0.5 天 | P1 |
| 5 | 不中途换模型（Claude Code：切小模型反而更贵） | 单模型，无此问题；DAG 子任务另起 agent | 保持；若将来接多模型，只在会话边界切 | — | 约束 |
| 6 | 压缩保护前缀（Claude Code cache-safe fork / DSH surfaceOp:replace） | `Compact()` 用 `Replace` 重写整段历史，`trimInPlace` 直接改旧 tool 结果（`compact.go:138/152`） | **最关键**：旧消息永不修改，见 P2 | 1–2 天 | P0→P2 |
| 7 | 大结果 spill 而非不可逆截断（DSH spill / inline 双操作） | `ClipToolResult` 就地截断，不可逆（`tool_result_chars=6000`） | 写到 blob，窗口里留 head+tail+指针 | 1 天 | P3 |
| 8 | 命中率当 uptime 监控（Claude Code：掉几个点即事故） | 已打点，无告警 | 相对基线降 >5pp 且输入 >2000 时告警 | 0.5 天 | P4 |

---

## 2. 分阶段方案

### P1 前缀稳定化（✅ 已落地）

**P1.1 拆 system prompt（`cmd/harness/main.go`）**

原来把 cwd 拼在身份句里：

```
you are a minimal ai agent harness running in <绝对路径>. use the provided tools ...
```

只要工作目录不同，两套会话的缓存就完全无法互认——DeepSeek 的「公共前缀检测」也帮不上忙。现在：

```text
[静态段] 身份 + 行为约束 + 联网说明        ← 常量，跨会话逐字节一致
[项目段] memory 快照                       ← 同项目内一致
[易变段] 技能清单 + MCP 目录               ← 装/卸载技能时才变，压在最末
──────── 以下由消息携带，不进 system ────────
[会话段] cwd / platform / date             ← 首条 user 消息的 <environment>
```

顺序调整的理由：技能与 MCP 目录会随环境变化，放在 memory 快照**之后**，改动时少波及前面更稳定的段（`promptExtras` 原本排在 memory 之前，已后移）。

注入由 `loop.Options.EnvNotice` 完成：只在 `len(history)==0` 时拼到第一条 user 消息前，后续 run 不重复注入。

**P1.2 撤销**：原计划「memory 快照去掉时间戳」不成立。核查 `facts.go` 的 `Snapshot()` 后发现它只渲染 subject + body，不含 `updated` 字段；正文里的 RFC3339 时间戳来自 `memory_note` 的真实写入时刻，是内容变更而非噪声。审计时误判，已删。

**P1.3 工具 spec 确定性断言（`internal/tools/spec_order_test.go`）**

两条断言：同一注册顺序两次构造的 spec JSON 必须 sha256 相同；换一个 workDir 后哈希也必须相同（防止 cwd 之类的会话变量泄漏进工具声明）。

> 注：P1 让 system prompt 短了一点（cwd 挪走了），但会话消息多了一段环境块，token 总量基本不变，换来的是跨会话可复用的前缀。

### P2 压缩不再重写前缀（P2.1 / P2.3 已落地）

**这是当前最大的漏点。** 旧 `Compact()` 做三件破坏性的事：删掉 head、在开头插入 digest、`trimInPlace` 直接改旧 tool 结果的 `Content`。前两件让压缩点之后的前缀一次性失效（无法避免），第三件是**永久性**的——旧消息被改写后再也回不到原样，之后每轮都从改动处重算。

**P2.1 已落地：只移除，不改写**

- 删除 `trimInPlace` 整个函数：`Compact()` 现在只做「移除 head + 生成 digest」，对保留的消息逐字节不动。
- 条数不够切窗口时（`keep >= len(msgs)`），把窗口压到 `minKeepRecent = 2`（一个完整的 `assistant(tool_calls)` + `tool` 对，或一次 user+assistant 往返），其余折进摘要——而不是像以前那样就地裁剪。
- `loop.prepareMessages` 的压缩从「最多两轮」改为**单次**：连压两轮等于付两次全价重写。
- 现在这次改写是唯一一次前缀失效，属于「已知且可预算」的成本。

**P2.2 已落地（2026-11-28）：append-only + 读时投影**

对齐 DSH 的 `surfaceOp: replace` 与"日志是唯一真源"：

```
持久化层：messages.jsonl 只追加，永不修改；折叠记录单独写 messages.jsonl.folds
压缩时：  Folder.Fold(digest, folded) —— 只写一条 {after, digest}，不动原始消息
读历史：  Messages() 做投影 = [digest] + [raw[after:]]
```

实现要点：

- `memory.Folder` 是新的扩展接口；`MemStore` / `JSONLStore` 都实现它。
  `Folder` 优先，`Rewriter` 作为外部实现的兜底（`CompactStats.Mode` 记录走了哪条）。
- 二次压缩时 `after` 按"可见条数 − 1（旧摘要不占原始下标）"累加，
  新摘要由 `buildDigest` 承接旧摘要内容，语义与 P2.1 等价。
- 投影后 `Len()` / `EstimateTokens()` 都按可见消息算，loop 的预算判断不变。
- `Replace` 会清掉 folds 记录，避免旧的 after 把新内容裁掉。

好处：原文可回溯（`messages.jsonl` 永远是完整流水，排查"为什么模型忘了需求"能翻旧账），
也为将来"按需展开旧区间"留了口子。代价：压缩那一次仍会换掉前缀（摘要顶到最前），
这一点与 P2.1 相同，无法避免。

**P2.3 已落地：水位从 33% 提到 70%**

原配置 `compact_at_tokens=40000` / `context_limit=120000` 只有 33%，压缩太频繁等于每隔几轮就自废一次前缀。Codex 的经验是 `auto_compact_limit` 设太低反而更贵（压缩即失效），设太高会撞窗口。

现在：

- 默认值改成 `DefaultCompactThreshold = 0.7`（未显式配置时取窗口 70%），绝对下限仍是 40000
- 加了一道上限夹取：`窗口 − 输出预留(8192) − 10% 缓冲`，防止压到水位后没地方生成回复
- `config.example.json` / `config.local.json` / `internal/config` 默认值同步为 84000

**P2.4 若将来引入模型摘要，必须 cache-safe fork**

Claude Code 的教训：另起一个 "summarize this" + 无工具的调用，前缀从第 1 个 token 就分叉，整段对话按全价重算，对话越长这一下越贵。正确做法是复用完全相同的 system prompt、工具定义、父历史，把摘要指令作为末尾 user message 追加。

我们当前 `buildDigest()` 是本地字符串拼接、不调模型——**这反而更便宜**，先保留。只有在摘要质量不够时才升级到模型摘要，届时按 fork 方式做。

### P3 大工具结果 spill（1 天）

`ClipToolResult` 现在是"头部 + 省略标记 + 尾部"的就地截断，不可逆。DSH 的做法是 `Spill`：完整内容落盘，窗口里只留预览和指针。

```text
命中阈值（8000 字符）：写入 var/runs/<run>/blobs/<sha256>.txt
窗口内呈现：[head 4096 字符] … [省略 N 字符，完整内容用 read_blob("sha256:abc123") 读取] … [tail 1024 字符]
```

**关键约束**：替换必须发生在"内容首次进入上下文时"，不能事后回改——否则又是一次前缀破坏。因此需要新增 `read_blob` 工具，且**在会话开始时注册好**，中途加工具会毁掉整段缓存。

### P4 监控与告警（✅ 已落地）

- 每步 `cache_hit_percent` 写入 `calls.jsonl`（P0）
- run 结束汇总行输出命中率（P0）
- **cache break 检测**（`loop.go`）：对话是 append-only，前缀只会变长，命中数理应单调增长。命中数**跌幅 >5% 且绝对量 >2000 token** 时 warn，并写 `cache_break: true` 到 `llm.response` 事件。口径对齐 Claude Code 的 cache break detection——阈值太松会被小请求的抖动淹没。
- `scripts/cache-report.sh`：从 calllog 出每步命中率曲线（带条形图）、累计命中率、以及疑似断裂点，直接回答"第几步断的"。

---

## 3. 收益测算

按 DeepSeek 缓存读价约为输入价 1/10 计，相对输入成本 = `1 - 0.9 × 命中率`：

| 命中率 | 相对输入成本 | 节省 |
| --- | --- | --- |
| 0% | 1.00 | — |
| 50% | 0.55 | 45% |
| 70% | 0.37 | 63% |
| 90% | 0.19 | 81% |
| 97%（DSH 社区实测稳态） | 0.127 | 87% |

代入 `docs/token-budget.md` 那次会话（输入 830,945 token，输出 44,574）：

- 现状若命中率 0：输入成本为基准 1.0
- P1+P2 后若做到 90%：等效输入成本降到 0.19，**整轮省掉约 67% 的总花费**（输入占比 ~95%）

注意这只是"同一份历史少付钱"，**不减少发送的 token 数量**。真正减少 token 要靠压缩与 spill（P2.3 / P3），两者叠加才是完整的成本治理。

---

## 4. 验证与决断

代码侧已就绪（打点 + 告警 + 报告脚本），下面四条是**跑真实 API 才能回答**的：

| # | 假设 | 指标 | 阈值 | 状态 |
| --- | --- | --- | --- | --- |
| H1 | 改造前命中率远低于 80% | 5 个 20+ 步会话的命中率中位数 | <50% 即成立 | 待测（需要一次改造前基线） |
| H2 | 主因是压缩重写历史 | 压缩前 5 步 vs 压缩后 3 步的命中率差 | 差 >20pp 即成立 | 待测（`cache_break` 事件已在压缩那步标记） |
| H3 | P1+P2.1 能把稳态命中率提到 85%+ | `scripts/cache-report.sh` 的累计命中率、单会话成本 | ≥85% 且成本降 ≥40% | 待测 |
| H4 | 水位 70% 不会撞窗口 | 压缩次数、上下文峰值 | 峰值 <110k 且压缩次数减半 | 待测 |

**跑基线的操作**：改配置里的 `llm` 指向真实 provider → 跑同一条 20+ 步任务 → `bash scripts/cache-report.sh`。注意 H1 需要改造前的对照，若代码已改完，可用 `git stash`/`git revert` 到 P1 之前跑一次。

**回滚**：P0/P1/P2.1/P2.3/P4 都是独立提交，`git revert` 即可；无数据迁移，无外部依赖。唯一有行为变化的是压缩策略——回滚后旧行为会恢复「就地裁剪」。

**不做的事**：不动 memory 存储格式（P2.2 单独排期）、不接新 provider、不做跨会话缓存池。


---

## 5. 反模式清单（已踩过或明确不做）

| 反模式 | 为什么错 |
| --- | --- |
| 滑动窗口 `messages[-N:]` | 删掉最老一条，整段前缀位移，命中率归零；还会把 `assistant(tool_calls)` 和 `tool` 切散，触发 400 |
| 在 system prompt 放时间戳 / 随机 ID / 会话计数 | 一次改动废掉后面全部前缀；放 metadata 或消息里 |
| 中途增删工具集 | 工具在前缀最前面（Anthropic 系），删一个工具 = 废整段 |
| 中途换模型"省点钱" | 要重建整段缓存，长会话里比不换更贵 |
| 以为"打开了缓存"就是优化 | 论文实测：全上下文缓存让 GPT-4o TTFT 恶化 8.8%，只缓 system prompt 反而改善 30.9% |
| 为了省 token 把工具结果截断到影响任务质量 | 先 spill 再截断，别让模型瞎猜 |

---

## 6. 技术债登记

| 债 | 原因 | 利息 | 到期日 |
| --- | --- | --- | --- |
| 压缩后仍接受一次全额 miss | P2.1 只止血，不改存储（P2.2 未排期） | 每次压缩一轮全价：水位提到 70% 后，30 步会话通常只压 0–1 次 | 2026-12-15 前评估 P2.2 |
| 子 agent 的 prompt 仍写死 workDir | `dag.go` 的 childPrompt 直接 `fmt.Sprintf` 了 cwd，未走 EnvNotice | 子 agent 是独立前缀、生命周期短，影响小于主 agent；但跨会话无法复用 | 下次改 DAG 时 |
| 服务端联网工具的 `signature` 不再逐步剪枝 | 删除 `trimInPlace` 后，窗口内的 `server_tool_calls`/`annotations` 不再按「只留最近两步」裁剪 | 窗口里最多 10 条消息带整页正文，token 偏高；换来的是一次压缩只失效一次前缀 | 做 P3 spill 时一并处理（外置 + 指针） |
| 命中率只到 run 粒度，未按 agent 拆 | 子 agent 浪费被主 agent 平均掉 | 子 agent 命中率天然低（独立前缀），看不出来 | 引入第二个 agent 角色时 |
| `CacheWriteTokens` 只存不展示 | 当前 provider 无写入费 | 接 Anthropic 时 1.25× 写入成本会漏算 | 接 Anthropic 时 |
| token 估算用 4 字符/token 粗启发式 | 与 DSH 同款取舍 | 中文低估 → 压缩触发偏晚 | 引入真实 tokenizer 时 |
