# 缓存命中率提升方案（v0.1）

> 承接 `docs/research/08-cache-hit-rate.md`（调研）与 `docs/token-budget.md`（成本诊断）。
> 状态：**P0 已落地并验证**；P1–P4 待执行，阈值与决断日见第 4 节。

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
wsl -e bash -lc 'export PATH=$PATH:/usr/local/go/bin && cd /mnt/d/.../ai_agent && go test ./...'
grep -o '"cache_hit_percent":[0-9.]*' runlog/ai-agent/var/runs/<run>/calls.jsonl
```

口径说明：`PromptTokens` 是**输入总量**，`CachedTokens` 是其走缓存价的部分。DeepSeek 与 OpenAI 都是这个语义；Anthropic 的 `input_tokens` 不含缓存部分，将来接 Anthropic 时需在适配层换算，否则命中率会被低估。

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

### P1 前缀稳定化（0.5–1 天，改动小、无风险）

**P1.1 拆 system prompt（`cmd/harness/main.go:335`）**

现状把 cwd 拼在身份句里：

```
you are a minimal ai agent harness running in <绝对路径>. use the provided tools ...
```

只要工作目录不同，两套会话的缓存就完全无法互认——DeepSeek 的"公共前缀检测"也帮不上忙。改成：

```text
[静态段] 身份 + 行为约束 + 工具使用规则        ← 常量，跨会话逐字节一致
[项目段] memory 快照 + 技能清单                ← 同项目内一致
──────── 以下由消息携带，不进 system ────────
[会话段] cwd / 当前时间 / 环境                 ← 首条 user 消息的 <system-reminder>
```

**P1.2 memory 快照去掉时间戳**

`internal/memory/facts.go:141` 用 `time.Now().Format("2006-01-02")` 生成 `updated` 字段。会话内快照只取一次，不影响单次运行；但跨天长跑（第二天接着做）会因日期变化让整段项目前缀失效。快照里只保留事实内容，时间戳交给会话段。

**P1.3 工具 spec 加 golden 断言**

`Registry.Specs()` 顺序取决于注册序，任何一次重构调整注册顺序都会静默毁掉跨会话缓存。加一个测试：把 spec 序列化后算 sha256 与固定值比对，改顺序就让 CI 红。

> 注意：P1 会让 system prompt 变长一点（cwd/时间挪到消息里仍然要付 token），但换来的是命中率，不亏。

### P2 压缩不再重写前缀（1–2 天，收益最大）

**这是当前最大的漏点。** `Compact()` 做三件破坏性的事：删掉 head、在开头插入 digest、`trimInPlace` 直接改旧 tool 结果的 `Content`。任何一件都让压缩点之后的前缀全废，且第三件是**永久性**的——旧消息被改写后再也回不到原样，之后每轮都从改动处重算。

**P2.1 止血（先做，半天）**

`trimInPlace` 只允许裁剪"最近 N 条"之外的**当前 turn** 内容；更早的历史一律走摘要，不再原地改。改动局限在 `internal/memory/compact.go:152`，可单测覆盖。

**P2.2 目标态：append-only + 读时投影**

对齐 DSH 的 `surfaceOp: replace` 与"日志是唯一真源"：

```
持久化层：原始消息只追加，永不修改
压缩时：  写一条 memory.compacted 事件（含 digest 文本 + 被折叠的 seq 范围）
读历史：  Messages() 做投影 = [digest] + [未被折叠的消息]
```

好处：前缀只在"发生压缩那一次"失效一次，之后新前缀保持稳定；原文仍可回溯（排查"为什么模型忘了需求"时能翻旧账）。代价：memory 接口要加投影逻辑，影响面比 P2.1 大——所以先用 P2.1 止血，再排 P2.2。

**P2.3 水位从 33% 提到 70%**

现状 `compact_at_tokens=40000` / `context_limit=120000`，只有 33%。压缩这么频繁等于每隔几轮就自废一次前缀。Codex 的经验是 `auto_compact_limit` 设太低反而更贵（压缩即失效），设太高会撞窗口。

建议 `84000`（70%），并预留输出与摘要 buffer。改配置即可，先用 D0 的数据验证再调。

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

### P4 监控与告警（0.5 天）

- 每步 `cache_hit_percent` 已写入 `calls.jsonl`（P0 完成）
- run 结束汇总行已输出（P0 完成）
- 新增 cache break 检测：与本次 run 前 3 步的均值比较，**下降 >5pp 且输入 >2000 token** 时 warn，并附上"可能原因"（刚压缩过 / 工具数变了 / 模型变了）
- `scripts/cache-report.sh`：从 calllog 出每步命中率曲线，定位"第几步断的"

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

| # | 假设 | 指标 | 阈值 | 决断日 |
| --- | --- | --- | --- | --- |
| H1 | 当前命中率远低于 80% | 用 D0 打点跑 5 个 20+ 步会话 | 中位数 <50% 即成立 | D+1 |
| H2 | 主因是压缩重写历史，而非 system prompt 不稳 | 压缩前 5 步 vs 压缩后 3 步的命中率差 | 差 >20pp 即成立 | D+2 |
| H3 | P1+P2.1 能把稳态命中率提到 85%+ | 平均命中率、单会话成本 | ≥85% 且成本降 ≥40% | D+4 |
| H4 | 水位提到 70% 不会撞窗口 | 压缩次数、上下文峰值 | 峰值 <110k 且压缩次数减半 | D+4 |

**回滚**：P0/P1/P2.1 都是独立提交，`git revert` 即可；无数据迁移，无外部依赖。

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
| 压缩后仍接受一次全额 miss | P2.1 只止血，不改存储 | 每次压缩一轮全价（30 步会话约 1 次） | 2026-12-15 前评估 P2.2 |
| 命中率只到 run 粒度，未按 agent 拆 | 子 agent 浪费被主 agent 平均掉 | 子 agent 命中率天然低（独立前缀），看不出来 | 引入第二个 agent 角色时 |
| `CacheWriteTokens` 只存不展示 | 当前 provider 无写入费 | 接 Anthropic 时 1.25× 写入成本会漏算 | 接 Anthropic 时 |
| token 估算用 4 字符/token 粗启发式 | 与 DSH 同款取舍 | 中文低估 → 压缩触发偏晚 | 引入真实 tokenizer 时 |
