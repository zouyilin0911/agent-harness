# Agent 上下文缓存命中率：DeepSeek / Claude / Codex 三家拆解

> 调研日期：2026-11-24 ｜ 结论状态：**待定（附 72h 验证计划与决断阈值）**
> 定位：`docs/token-budget.md` 的续篇。那篇讲"为什么平方级烧钱"，这篇讲"同样的历史重发，怎么让它只花 1/10 的钱"。

## 一句话判断

Agent 长会话的成本曲线不是靠"更强的压缩"压下去的，而是靠**前缀复用**把每轮计算从 O(历史) 降到 O(新增)。三家头部 harness（Claude Code、Codex CLI、DeepSeek Harness）无一例外把"保护前缀字节一致"当成架构第一约束——Claude Code 甚至为此专门设计了 plan mode 的形态。**真正值得做的动作是在 3 天内把自己 harness 的命中率测出来，而不是先改压缩策略。**

---

## 一、机制差异：三家不是同一个东西

| 维度 | DeepSeek 硬盘上下文缓存 | Anthropic Prompt Caching | OpenAI（Codex/Responses） |
| --- | --- | --- | --- |
| 开启方式 | 默认开启，无需改代码 | 显式 `cache_control` 断点（或顶层自动缓存） | 自动，≥1024 token 生效 |
| 匹配规则 | 前缀匹配，从第 0 token 起；**Sliding Window Attention 下每段缓存前缀是独立完整单元，必须完整匹配** | 前缀匹配到断点，字节级 | 前缀精确匹配 |
| 断点数量 | 无（系统自动切块） | 最多 4 个 | 无 |
| 最小粒度 | 64 token 起才缓存 | 1024 / 2048 / 4096 token（视模型） | 1024 token |
| TTL | 不用即清，几小时到几天（尽力而为） | 5 分钟（读一次刷新一次），可选 1 小时 | 视实现，通常分钟级 |
| 写入成本 | 无额外费用 | **1.25×（1h 缓存 2×）** | 无额外费用 |
| 读取价格 | 约为未命中的 1/10（随模型与时段变化） | 约为 10% | 约 50% 折扣 |
| 可观测字段 | `prompt_cache_hit_tokens` / `prompt_cache_miss_tokens` | `cache_read_input_tokens` / `cache_creation_input_tokens` / `input_tokens` | `prompt_tokens_details.cached_tokens` |

**关键差异**：Anthropic 把 tools 排在 prompt 最前面（`tools → system → messages`），所以**加一个工具就会废掉整段缓存**；DeepSeek Harness 里 tool schema 是独立 wire 字段，改工具不一定破前缀，真正破前缀的是"运行时上下文快照"。同一套优化思路，落地细节按 provider 反转。

---

## 二、共性：四个不可谈判的约束

1. **缓存是前缀树，不是哈希表**。改动点之后全部失效，之前的部分仍有效。优化目标只有一个：让分叉点尽量靠后。
2. **append-only**。任何状态变化用"追加一条消息"表达，绝不回头改历史消息。
3. **静态在前、动态在后**，并在层与层之间下断点。
4. **压缩必须保护前缀**。要么 fork 复用父前缀，要么"折叠"而不重写。

---

## 三、Claude Code：把"缓存"当产品约束来设计功能

来源：Anthropic 工程博客《Lessons from building Claude Code: Prompt caching is everything》（2026-04-30）

**1）四层金字塔**
```
静态 system prompt + 工具定义   ← 全局缓存（跨项目、跨会话）
CLAUDE.md                      ← 项目内缓存
session context                ← 会话内缓存
对话消息                        ← 逐轮增长
```

**2）变化用 message 传，不改 system prompt**
时间、文件被用户改动这类"过期信息"，用下一条 user message 或 tool result 里的 `<system-reminder>` 标签带进去。

**3）绝不中途换模型**
100k token 会话里切到 Haiku 反而更贵——要重建 Haiku 的整段缓存。要换模型就开 subagent，让 Opus 写一份 hand-off message 交给小模型（Claude Code 的 Explore agent 就是这么用 Haiku 的）。

**4）绝不中途增删工具**
他们踩过的坑：往静态 system prompt 里塞详细时间戳、工具顺序非确定性打乱、改 Agent 工具的参数（可调用哪些子 agent）。

**5）Plan Mode 用工具建模，而不是换工具集**
直觉做法是进 plan mode 就只给只读工具——那会破缓存。实际做法：工具集恒定为全集，`EnterPlanMode` / `ExitPlanMode` 本身就是工具，切换时只追加一条 system message 说明当前在 plan mode。副作用是模型能自己判断难题并主动进 plan mode。

**6）`defer_loading`：不删工具，只发 stub**
几十个 MCP 工具全量塞进去太贵，删掉又破缓存。解法是发轻量 stub（只有名字 + `defer_loading: true`），模型需要时用 tool search 拉全量 schema。stub 顺序恒定，前缀就稳定。

**7）压缩 = cache-safe fork**
最反直觉的一条。压缩要"把整段对话发给模型写摘要"，天真做法是另起一个"summarize this"、不带工具的调用——**前缀从第一个 token 就分叉，整段对话按全价计费**，而且对话越长这一下越贵。
实际做法：用**完全相同的** system prompt、user context、system context、工具定义，前置父对话消息，把压缩指令作为新的 user message 追加在末尾。从 API 看这次请求和父对话最后一次请求几乎一样，只多了压缩指令那几个 token。代价是必须预留 "compaction buffer"。

**8）把命中率当 uptime 监控**
对命中率告警，低了就开 SEV。Console 提供 cache diagnostics，能指出两次请求的前缀从哪里开始分叉。

**补充（另一篇 platform 博客）**：别中途改 effort/thinking 设置（它们渲染在内容之前，属于前缀）；`max_tokens: 0` + 显式断点可以预热缓存；子 agent/分叉只有"前缀字节一致 + 同模型 + 同 effort"才共享父缓存；**同步工具调用或子 agent 超过 5 分钟 TTL，父缓存会先过期，下一轮按 1.25×（1h 缓存 2×）重写**——这是长任务里最隐蔽的成本泄漏。

---

## 四、Codex CLI：把"无状态"和"缓存"同时做到

来源：OpenAI《Unrolling the Codex agent loop》（2026-01-23）

**1）payload 三件套**
`instructions`（系统/开发者消息）、`tools`、`input`（输入项列表）。服务端按 `system → tools → instructions → input` 组装。input 内部的顺序也是精心排的：沙箱说明（developer）→ 自定义 instructions（developer）→ 用户指令聚合（AGENTS.md 等，默认上限 32 KiB）→ `<environment_context>`（cwd、shell）→ 真实用户消息。

**2）代价模型**
不缓存时，采样成本对会话长度是**二次方**（每轮重发累积 JSON）；命中缓存后变**线性**。他们明确说：`the cost of sampling the model dominates the cost of network traffic`，所以工程重心全放在命中率上。

**3）三类 cache miss**
- 中途改 `tools` 列表
- 换 `model`（模型专属指令在第 3 项，换模型即变前缀）
- 改 sandbox 配置、审批模式、当前工作目录

真实事故：MCP 工具支持早期**枚举顺序不一致**，导致每轮都 miss（PR #2611 修复）。MCP 更麻烦的是服务端可以随时 `notifications/tools/list_changed`——在长对话中途响应它，就是一次昂贵的 miss。

**4）配置变更 = 追加消息**
沙箱/审批模式变了 → 插一条新的 `role=developer` 消息，格式与原 `<permissions instructions>` 一致；cwd 变了 → 插一条新的 `role=user` 消息，格式与原 `<environment_context>` 一致。绝不改前面那条。

**5）刻意不用 `previous_response_id`**
为了请求完全无状态 + 支持 Zero Data Retention（ZDR）。代价是网络流量二次方增长，靠缓存把**计算**拉回线性。ZDR 客户仍能跨轮使用专有 reasoning，因为 `encrypted_content` 可在服务端解密（OpenAI 存解密密钥、不存数据）。

**6）compaction 走专门端点**
`/responses/compact` 返回可直接替换 input 的 items，含 `type=compaction` 项和保留"模型潜在理解"的 `encrypted_content`；超过 `auto_compact_limit` 自动触发。注意：**compaction 重写历史，本身就是一次缓存失效**，所以阈值不能设太低。

---

## 五、DeepSeek Harness：注册表 + 事件溯源，工程味最重

来源：DeepSeek Harness 官方文档《上下文系统》（审计基线 0.1.5-alpha.1）

**1）系统提示词是注册表，按 order 排序**
```text
-1000  harness identity（固定一句话）
    0  deployment persona 前缀
  500  plan 策略段 / 600 team 策略段
1000–2900  各工具指引
 9900  structured output
10200  deployment persona 后缀
```
段按 `order` 升序拼接，逐字节稳定。文档里直接写明动机：**"系统提示词逐字节一致是 KV cache 复用的前提"**。

**2）严格插值、fail-loud**
`{{variable}}` 未注册、已注册但无值、残缺 `{{…}}` 组 → 直接抛错。宁可请求失败也不发畸形 prompt，就是为了不让一次脏渲染污染前缀。

**3）`includeRuntimeContext: false` 是保命开关**
默认会注入动态运行时上下文快照（沙箱/审批/委派策略），前缀每轮都变。关掉它，前缀才真正稳定。社区实测：2701 token 固定前缀 → 逐 token 命中 99.5%；由于 DeepSeek 按 128 token 块计费、尾部取模部分永远算 miss，稳态命中率落在 93.8%–98%。（这是第三方仓库自测，非官方基准，仅作量级参考。）

**4）会话日志是事件溯源，压缩是"折叠"而非"截断"**
历史 append-only 落盘，模型看到的只是"表面"（surface）。压缩用 `surfaceOp: replace` 把一段历史**阴影化**（换成摘要），完整原文仍在日志里可回溯。`request/header` 里还有个很妙的语义：`reason: series` = 头没变但显式开了新系列，**不失效 prefix-cache**。

**5）压缩调用复用当前请求头**
文档明确："压缩摘要调用复用会话当前请求头（对齐 KV cache）"——和 Claude Code 的 cache-safe fork 是同一个结论，两种实现。

**6）工具结果先剪枝再摘要（model-free）**
`tool-result-pruner`：`thresholdChars: 8192` → 保留 `headChars: 4096` + 省略标记 + `tailChars: 1024`。先减料、再重测、降到安全线就跳过摘要。整个过程可重放，不花模型调用。

**7）token-meter 故意用粗启发式**
固定"4 字符 ≈ 1 token"，**没有任何配置项**，任何配置 key 直接拒绝。文档还自嘲：CJK 文本和 JSON schema 会被严重低估。这是明确的设计取舍——计量器不负责精确计费，只负责"该不该压"。

**8）配套设计哲学（Super-agent 设计探索）**
把上下文窗口当 cache 管：`Inline`（马上要用的塞窗口）/ `Spill`（超预算的落盘，只留预览和指针），配合局部性和稳定 ID 组成 `Chain of Recall`。对我们最直接的启发是 **spill 而不是截断**：完整数据留在磁盘，窗口里只留"去哪儿找"。

---

## 六、实测数据：缓存值多少钱

论文《Don't Break the Cache》（Lumer et al., arXiv:2601.06007, 2026-01），OpenAI/Anthropic/Google 三家、4 个模型、500+ agent 会话、10k token 系统提示词、DeepResearchBench：

| 结论 | 数字 |
| --- | --- |
| 成本降幅（全模式） | **41%–80%** |
| TTFT 改善 | **13%–31%** |
| GPT-5.2 / Claude Sonnet 4.5 | 成本降 78%–81% |
| GPT-4o | 46%–48% |
| Gemini 2.5 Pro | 28%–41% |
| **反直觉发现** | 全上下文缓存让 GPT-4o 的 TTFT **恶化 8.8%**；只缓存 system prompt 反而改善 **30.9%** |

**结论**：不是"打开缓存就省钱"。**缓存边界放在哪，比开不开更重要**；而且最优边界**按 provider、按 agent 角色分别配置**，一套参数套全栈必然有 agent 变慢。

工业界的经验值：命中率 **>80% 优秀**，50–80% 尚可，<20% 说明 prompt 结构有问题（社区分析工具的口径）。Claude Code 的口径更严——掉几个百分点就按事故处理。

---

## 七、对照我们自己的代码（审计结论）

`internal/llm/openai.go` + `internal/loop/loop.go` + `internal/memory/compact.go`，三个具体问题：

| # | 问题 | 后果 | 优先级 |
| --- | --- | --- | --- |
| 1 | `openai.go` 只解析 `prompt_tokens / completion_tokens / total_tokens`，**没取 `prompt_tokens_details.cached_tokens`** | 命中率完全不可见。等于在瞎改——`docs/token-budget.md` 里 18.7 倍放大只能归因到"历史重发"，无法区分"重发但命中"和"重发且全价" | **P0** |
| 2 | `memory.Compact()` 用 `rewriter.Replace(ctx, out)` **重写整段历史**：删 head、插 digest、`trimInPlace` 直接改旧 tool 结果内容 | 每次压缩都把压缩点之后的前缀全部作废；`trimInPlace` 改的是**旧消息**，等于永久破坏前缀，之后每轮都要从改动处重算 | **P0** |
| 3 | `main.go` 里 systemPrompt 拼了 `resolvedWorkDir`（cwd 直接进静态前缀） | cwd 不同 → 前缀从身份句第一行就分叉，跨目录/跨会话永远无法共享缓存；DeepSeek 的「公共前缀检测」也救不回来 | P1（已修） |

> 更正：初版审计写的是「memory 快照含日期」，核查 `facts.go` 的 `Snapshot()` 后确认不成立——它只渲染 subject + body，`updated` 字段没有注入；正文里的时间戳是 `memory_note` 的真实写入时刻，属于内容变更。这一条已撤销。

**已经做对的**：system prompt 作为第一条 system message、后接 append-only 历史（`prepareMessages` 结构本身是对的）；压缩按完整 turn 切、不拆散 assistant(tool_calls)/tool 配对（避免了 400）。

---

## 八、假设与 72 小时验证计划

### 假设

| # | 假设 | 度量指标 | 阈值 | 决断日 |
| --- | --- | --- | --- | --- |
| H1 | 只要把 `cached_tokens` 打点出来，就能确认当前命中率远低于 80% | 每步 `cached_tokens / prompt_tokens`，按 run 聚合 | 基线 <50% 即成立 | D1 |
| H2 | 命中率低的主因是压缩重写历史，而非 system prompt 不稳 | 压缩前/后各 5 轮的命中率均值差 | 压缩后掉 >20pp 即成立 | D2 |
| H3 | 把"就地在旧 tool 结果上裁剪"改成"只在最新 turn 内裁剪 + 追加 summary"，可把稳态命中率提到 85%+ | 30 步会话的平均命中率、总成本 | 命中率 ≥85% 且成本降 ≥40% | D3 |
| H4 | 1h TTL 在我们的长工具调用场景下净收益为正 | 单会话成本，5min vs 1h | 成本低 ≥15% 才采纳 1h | D3 |

### D0–D3 动作

| 天 | 动作 | 产出 |
| --- | --- | --- |
| D0 | `openai.go` 补 `prompt_tokens_details.cached_tokens`（DeepSeek 走 `prompt_cache_hit_tokens`），`schema.Usage` 加 `CachedTokens` / `CacheHitRate()`；在 runlog 每步打一行 | 命中率可见 |
| D1 | 拿 `var/runs/20261122-115112-015590` 这类历史样本的等价任务重跑，建立基线：命中率曲线 + 压缩点标记 | 基线数字 |
| D2 | 只做一件事：把 `trimInPlace` 的"改旧消息"改成"追加一条裁剪说明 + 只裁剪最近 turn"。**不同时改压缩算法** | A/B 对比 |
| D3 | 试 `systemPrompt` 去掉 cwd/日期（改为首条 user message 注入），量一次 | 结论 + go/no-go |

**时间盒**：3 天。超时停下复盘，不追加。

### 失败封顶

- **最坏损失**：3 人日 + 少量 API 费用（跑 10 个 30 步会话，量级几十元）。
- **影响面**：全部改动在本地 harness，不进生产链路，无数据迁移。
- **撤回**：`git revert` 单次提交，分钟级。
- **不做的事**：不重构 memory 存储、不引入向量召回、不换 provider。

---

## 九、如果验证通过：生产化要补的 5 件事

1. **命中率进看板 + 告警**：按 run / 按 agent 角色分布，掉 >5pp 就查。学 Claude Code 的 cache break log——记录"这次为什么断"（模型变了？工具变了？压缩了？TTL 过期？）。
2. **工具枚举顺序确定性**：注册表序列化时排序，并在 CI 里对工具 schema 做字节哈希断言（Codex PR #2611 那类 bug 只能靠测试兜住）。
3. **压缩改成 cache-safe fork**：用同一份 system prompt + 工具 + 历史，把压缩指令作为末尾 user message 追加；预留 compaction buffer。
4. **子 agent 的缓存审计**：子 agent 是独立前缀，命中率天然低。要么让它继承父前缀（字节一致 + 同模型），要么明确接受"子 agent 全价"并路由到便宜模型。
5. **大工具结果 spill 而不是 clip**：超阈值落盘 + 只注入首尾预览 + 可按需按 ID 回读（DeepSeek Harness 的 inline/spill）。clip 不可逆，spill 可回溯。

---

## 十、技术债登记

| 债 | 原因 | 利息 | 到期日 |
| --- | --- | --- | --- |
| 压缩后接受一次全额 miss | 简化实现，只求先止血 | 每次压缩多付一次全价，30 步会话约 1 次 | 2026-12-15 前评估 fork 方案 |
| 命中率只看 run 聚合，未按 agent 拆分 | 观测粒度不足 | 子 agent 的浪费被主 agent 的好数据掩盖 | 有第二个 agent 角色时 |
| token 估算用 4 字符/token 粗启发式 | 与 DeepSeek Harness 同款取舍 | 中文场景低估，压缩阈值偏晚 | 引入真实 tokenizer 时 |

---

## 参考

- DeepSeek：`api-docs.deepseek.com/guides/kv_cache`；`deepseek.com/news/context-caching`
- DeepSeek Harness 文档：`deepseekdocs.com/docs/learn/core/context`；《Super-agent 设计探索》
- Anthropic：`claude.dev/blog/lessons-from-building-claude-code-prompt-caching-is-everything`；`claude.com/blog/reducing-cost-and-improving-performance-with-claude-platform`；`platform.claude.com/docs/en/build-with-claude/prompt-caching`
- OpenAI：`openai.com/index/unrolling-the-codex-agent-loop`；`developers.openai.ac.cn/cookbook/examples/prompt_caching_201`
- 论文：Lumer et al., *Don't Break the Cache: An Evaluation of Prompt Caching for Long-Horizon Agentic Tasks*, arXiv:2601.06007
- 社区实测（非官方）：dsh-harmonyos-pc `docs/CACHE-OPTIMIZATION.en.md`
