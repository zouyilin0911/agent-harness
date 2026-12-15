# 大模型调用「自动切换」方案文档（v1.0）

> 关联文档：
> - 调研报告：`docs/research/model-switching-research.md`
> - 探索方案（含假设与验证门槛）：`docs/research/model-switching-proposal.md`
>
> 本文档是**正式方案**：把探索版收敛为可执行、带验收标准与故障注入矩阵的落地依据。

---

## 1. 背景与目标

### 1.1 背景

当前 agent harness 只有一个 OpenAI 兼容后端（TokenHub 网关 + `deepseek-v4.1-flash`），模型静态绑定在 `config.LLM.Model`。当网关限流（429）、宕机（5xx）、超时或配额耗尽时，agent 任务**直接失败**，没有第二个后端可切。

### 1.2 目标

构建一个 **model 管理模块**，支持**配置多个模型、并为每个模型设置优先级**；大模型调用在遇到可恢复故障时，按优先级顺序**自动切换到下一个模型**，使 agent 任务不因单后端故障而中断。

### 1.3 非目标（明确排除）

- 不做「按难度/成本选模型」的路由（RouteLLM / FrugalGPT 一类）。
- 不引入 LiteLLM / OpenRouter 等外部聚合网关。
- 不做跨价格档「best available」兜底。
- 不做流式切换（当前非流式）。
- 不重构现有 `Provider` 接口。
- 不做跨协议「参数转换 / adapter」层（本期候选池限定 OpenAI 兼容协议，见 §2.1 协议边界）。

---

## 2. 范围界定

「自动切换」实为三个不同能力，本方案只做第一个：

| 能力 | 是否在本方案 | 说明 |
| --- | --- | --- |
| **故障转移（Fallback）** | ✅ 本期 | 按 priority 顺序，高优先级模型故障时切到下一优先级 |
| 降级（Degradation） | ⚠️ 顺带覆盖 | 通过「优先级列表」天然实现 |
| 路由（Routing） | ❌ 不做 | 按成本/难度选模型，后续再评估 |

### 2.1 协议边界（已知限制）

**当前候选池只支持 OpenAI 兼容协议的后端**（deepseek / qwen / glm / openrouter 等均走 OpenAI 兼容的 `/chat/completions`），`ModelRouter` 里装的都是 `*OpenAI`，切换发生在同一套 wire format 上，因此 `max_tokens` / `temperature` / `tools` / `system prompt` 等字段名与语义天然一致，**不需要做请求参数转换**。

**选型原则（D0 定候选池的硬约束）：优先调用同接口的模型。** 主流模型基本都支持 OpenAI 兼容接口（或提供兼容端点），所以只要候选池都走同一协议，切换就是「换 base_url + model + key」，不触发参数转换。只有确需接 Anthropic / Gemini 原生协议时，才需要引入 adapter 层——**那属于独立一期，本期不做**。

**已知边界：接入 Anthropic / Gemini 原生协议时，以下差异必须由 adapter 层处理，本期不做：**

| 差异点 | OpenAI 兼容 | Anthropic `/v1/messages` | Gemini `generateContent` |
| --- | --- | --- | --- |
| 输出 token 字段 | `max_tokens` | 必填 `max_tokens`，语义不同 | `max_output_tokens` |
| temperature 取值域 | 0–2 | 0–1（超界 400） | 0–2 |
| system prompt 位置 | `messages[0]` role=system | 顶层 `system` 字段 | 顶层 `system_instruction` |
| 工具 schema | OpenAI 形态 | `input_schema` 嵌套 | `function_declarations` |
| tool_choice 默认 | auto | 默认**总是调用**（行为相反） | auto |

> 结论：本期通过「限定 OpenAI 兼容协议」**规避**参数转换问题，而非实现它。若要接非 OpenAI 原生协议，走「内部统一表示 + 每 provider 一个 adapter + 能力表（capability registry）」的路径，属于**独立的一期**，不在本方案范围。

### 2.2 上下文窗口边界（已纳入本期）

另一个与切换直接相关的隐患是**上下文窗口**：不同模型的窗口大小和 tokenizer 切分差异很大（同样的文本，Anthropic 常比 OpenAI 切出更多 token）。切到窗口更小 / 更费 token 的模型时，沿用主模型的全局 `context_limit` 会「塞不下」报 400/413。

本期已纳入：`ModelConfig` 增加 `context_limit` 字段，`ModelRouter` 暴露候选池最小窗口，接入层把它与全局 `Harness.ContextLimit` 取 min 收紧（见 §4.4）。**动态按 tokenizer 逐请求重算尚未做**（仍用 `len/4` 估算），列为技术债。

---

## 3. 现状盘点

| 项 | 现状 | 位置 |
| --- | --- | --- |
| Provider 抽象 | 极简接口 `Name()` + `Chat()` | `internal/llm/llm.go` |
| 实现 | 单一 OpenAI 兼容实现 | `internal/llm/openai.go` |
| 模型来源 | 静态配置 `LLMConfig.Model` | `internal/config/config.go` |
| 现有重试 | 单 provider 内 429/5xx/网络错误，2 次指数退避 | `openai.go:Chat()` |
| 现有降级 | 服务端工具被 400 拒绝时降级重试一次 | `openai.go:153-163` |
| 调用打点 | `CallLogSink`，已有 `Model` 字段 | `internal/event/calllog.go` |

**结论**：抽象层已足够干净，方案是**在 `Provider` 之上叠一层 `FallbackRouter`**，纯增量、不重构。

---

## 4. 方案设计

### 4.1 总体架构

```mermaid
flowchart LR
    subgraph 现状[现状：单后端]
        A[buildProvider] --> B[OpenAI Provider] --> G[TokenHub 网关]
    end

    subgraph 目标[目标：薄路由层]
        C[sub.Run / loop.Engine] --> D[FallbackRouter]
        D --> H{错误分类}
        H -->|可重试| P1[主: OpenAI A]
        H -->|主失败/熔断| P2[备: OpenAI B]
        H -->|再失败| P3[备: OpenAI C]
        D -->|selected_model / fallback_reason / attempts| L[CallLog]
    end
```

### 4.2 核心组件

#### (1) `ModelRouter`（`internal/llm/router.go`，新增）

实现 `Provider` 接口，对上层完全透明。职责：按优先级维护模型候选池、错误分类、熔断、按序切换、打点。

```go
// ModelRouter 按优先级在多个模型间做故障转移。
type ModelRouter struct {
    models   []*OpenAI                  // 已按 priority 升序排序，[0] 为最高优先级
    breaker  map[string]*breakerState   // 每模型一个熔断器
    maxRatio float64                    // 切换价格倍率上限，默认 1.5
}

func (r *ModelRouter) Name() string { return "router" }
func (r *ModelRouter) Chat(ctx context.Context, req Request) (*Response, error)
```

#### (2) 错误分类（`internal/llm/errors.go`，新增）

| 错误类别 | 判定 | 动作 |
| --- | --- | --- |
| `classQuota` | 429 + `insufficient_quota` | 熔断该模型 + 告警，**不重试不切换** |
| `classRetryable` | 429 / 5xx / 网络超时 | 退避 + **切到下一优先级模型** |
| `classBadRequest` | 400 / 404（base_url 错） | 改请求，不切模型 |
| `classAuth` | 401 / 403 | 告警，不切模型 |
| `classContextTooLong` | context_length 超限 | 第一版直接失败 |

#### (3) 熔断器（`breakerState`）

- 触发：滑动窗口内失败率 > 50%（60s 窗口），或最小样本数满足后连续失败。
- 冷却：阶梯式 10s → 30s → 60s → 120s → 300s。
- 恢复：半开态放少量探测流量，连续 2 次成功转关闭。
- 计数器**进程内**（单实例足够，多实例化前不引入外部存储）。

#### (4) 配置扩展（`internal/config/config.go`）

用**统一的 `models` 列表**替代原来的单一 `model` + `fallbacks` 分离结构；每个模型带 `priority`，运行时按 `priority` 升序依次尝试：

```go
type LLMConfig struct {
    // Models 是模型配置列表，按 priority 升序依次尝试。
    // 兼容旧配置：若为空，则回退到 BaseURL/Model/APIKey 三字段（单模型模式）。
    Models []ModelConfig `json:"models"`

    // 以下为旧单模型字段，保留用于向后兼容。
    BaseURL        string  `json:"base_url"`
    Model          string  `json:"model"`
    APIKey         string  `json:"api_key"`
    APIKeyEnv      string  `json:"api_key_env"`
    Temperature    float64 `json:"temperature"`
    TimeoutSeconds int     `json:"timeout_seconds"`
    WebSearch      string  `json:"web_search"`
}

type ModelConfig struct {
    Name         string  `json:"name"`         // 唯一标识，用于日志/打点
    BaseURL      string  `json:"base_url"`
    APIKey       string  `json:"api_key"`
    APIKeyEnv    string  `json:"api_key_env"`  // 优先于 APIKey，缺省时读环境变量
    Model        string  `json:"model"`        // 上游模型名
    Priority     int     `json:"priority"`     // 越小越优先，[0] 为默认主模型
    PriceRatio   float64 `json:"price_ratio"`  // 相对基准价格倍率，> 1.5 会被拒绝切换
    ContextLimit int     `json:"context_limit"` // 该模型上下文窗口上限（token），0 = 回退全局
}
```

配置示例（多模型 + 优先级 + 上下文窗口）：

```json
{
  "llm": {
    "models": [
      { "name": "primary",    "base_url": "https://cn-api.tokenhub.com/v1", "model": "deepseek-v4.1-flash", "priority": 0, "price_ratio": 1.0, "context_limit": 128000 },
      { "name": "backup-ds",  "base_url": "https://api.deepseek.com/v1",     "model": "deepseek-chat",        "priority": 1, "price_ratio": 1.2, "context_limit": 64000 },
      { "name": "backup-qwen", "base_url": "https://dashscope.aliyuncs.com/compatible-mode/v1", "model": "qwen-plus", "priority": 2, "price_ratio": 0.9, "context_limit": 131072 }
    ]
  }
}
```

### 4.3 切换决策流

```
models := r.sortedByPriority()                // priority 升序
for _, m := range r.healthyModels(models):    // 熔断器先过滤
    resp, err := m.Chat(ctx, req)             // 复用 OpenAI 内部重试
    if err == nil:
        record(m.Name(), "primary", attempts)
        return resp, nil
    cls := classifyError(err)
    if cls != classRetryable:                 // 配额/鉴权/参数错/上下文超长
        record(m.Name(), cls, attempts)
        return nil, err                       // 不切换，直接失败
    r.breaker[m.Name()].onFailure()           // 熔断计数
    record(m.Name(), "fallback", attempts)    // 记录降级到下一优先级
return nil, errAllExhausted
```

**关键约束**：
1. 重试**收口到路由层**，避免与 `openai.go` 内部重试乘法放大。
2. **同价带横向容灾**，禁止向上跨档（`PriceRatio ≤ 1.5`）。
3. 打点每次记录 `selected_model` / `fallback_reason` / `attempts`。

### 4.4 上下文窗口按模型收紧

切换模型时，压缩水位与硬边界必须按「目标模型」的窗口重新判定，否则切到窗口更小的模型会「塞不下」。本期用**最保守、低风险**的兜底：

```go
// buildProvider 之后、loop.New 之前
if router, ok := provider.(*llm.ModelRouter); ok {
    if minLimit := router.ContextLimit(); minLimit > 0 && (s.contextLimit == 0 || minLimit < s.contextLimit) {
        s.contextLimit = minLimit   // 取候选池最小窗口，保证切到谁都塞得下
    }
}
```

- `ModelRouter.ContextLimit()` 返回候选池里**最小的已声明窗口**（跳过 0 值）；全未声明返回 0，调用方回退全局配置。
- 语义是「**取 min(全局, 最小候选窗口)**」，只在多模型路由时收紧，单模型模式不受影响。
- 尚未做「按 tokenizer 逐请求重算」（仍用 `len/4` 估算），见技术债表。

---

## 5. 实施计划

### 5.1 改造清单

| 文件 | 改动 | 性质 |
| --- | --- | --- |
| `internal/llm/router.go` | 新增 `ModelRouter` + 熔断器 | 纯增量 |
| `internal/llm/errors.go` | 新增错误分类 | 纯增量 |
| `internal/llm/openai.go` | 暴露结构化错误（供分类） | 小改，向后兼容 |
| `internal/config/config.go` | `LLMConfig` 加 `Models []ModelConfig`（带 priority + context_limit） | 增量，兼容旧字段 |
| `cmd/harness/helpers.go` | `buildProvider` 单点改造：有 `models` 时返回 `ModelRouter`，否则回退单模型 | 单点 |
| `cmd/harness/wiring.go` | `buildProvider` 后取 `ModelRouter.ContextLimit()` 与全局取 min 收紧 `s.contextLimit` | 单点，纯增量 |
| `internal/event/calllog.go` | 加 `fallback_reason` / `attempts` | 增量，可选 |

### 5.2 阶段安排（3 天 Demo → 决断）

| 天 | 动作 | 产出 |
| --- | --- | --- |
| D0 | 定候选池（第二个同价带后端），写度量脚本，加 `fallbacks` 配置段 | 候选池 + 度量脚本 |
| D1 | 实现 `FallbackRouter`（分类+熔断+fallback+打点），接 `buildProvider` | 可运行 + 单测 |
| D2 | 故障注入，跑真实 agent 任务 + golden set | 度量结果 |
| D3 | 对照阈值出 go/no-go | 结论 + 债登记 |

---

## 6. 验收标准

| # | 假设 | 度量指标 | 采纳阈值 |
| --- | --- | --- | --- |
| H1 | 故障转移能救活任务 | 故障注入下任务成功率、P99 | 成功率 ≥ 正常时 95%，P99 增量 ≤ 20% |
| H2 | 切换不打穿缓存 | cached_tokens 命中率、单任务成本 | 命中率降幅 ≤ 30%，成本增幅 ≤ 2× |
| H3 | fallback 模型可替代 | golden set 通过率 | 备用 ≥ 主模型 90% |

**任一不达标 → no-go**，停在「现有重试 + 人工切配置」。

### 6.1 故障注入矩阵（D2 用）

| 故障类型 | 注入方式 | 期望行为 |
| --- | --- | --- |
| 429 临时限流 | mock 返回 429 + Retry-After | 退避后重试或切后端 |
| 429 配额耗尽 | mock 返回 429 + insufficient_quota | 熔断 + 告警，不切换 |
| 503 服务不可用 | mock 返回 503 | 退避后切后端 |
| 网络超时 | mock 挂起超时 | 超时后切后端 |
| 400 参数错 | mock 返回 400 | 不切换，直接失败 |
| 401 鉴权失败 | mock 返回 401 | 告警，不切换 |

> 复用现有 `httptest.NewServer` 模式（见 `openai_test.go`）实现 mock 后端，不依赖真实网关故障。

---

## 7. 风险与回滚

- **失败信号**：H1/H2/H3 任一不达标。
- **止损**：Demo 超 3 天无结论，或 fallback 成本/复杂度 > 收益。
- **回滚**：`models` 列表只留一个模型（或清空回退到单模型字段）即回到原行为，**分钟级**。
- **影响面隔离**：只改 `buildProvider` 一处行为，不动 loop/sub/schema/tools。
- **红线**：不覆盖「动钱/写」步骤（副作用隔离），规避不可回滚风险。

---

## 8. 技术债登记

| 债 | 原因 | 利息 | 到期日 |
| --- | --- | --- | --- |
| 价格倍率硬编码 1.5 | 早期不建定价层 | 换模型手动改常量 | 接第三个后端前 |
| 熔断计数进程内 | 单实例够用 | 多实例计数漂移 | 上多实例前 |
| 不覆盖流式中断 | 当前非流式 | 上流式时补 | 上流式时 |
| 副作用「粗判」 | 早期不做细粒度权限 | 可能漏判高危步骤 | 生产化前 |
| token 估算用 `len/4`（与模型无关） | 不同模型 tokenizer 切分差异大 | 切模型后窗口判断不准 | 接非 OpenAI 或窗口差异大的模型前 |

---

## 9. 生产化前置清单（验证通过后）

1. 备用通道余量审计（吞吐 ≥ 主通道）。
2. game day 季度演练（防配置漂移）。
3. 降级档禁「动钱」。
4. 监控面板（fallback 率 / 重试率 / 每模型 P99 / 缓存命中率）。
5. 一键回滚开关（路由表进配置中心）。

---

## 10. 待决策项（阻塞 D0）

**优先级列表里，除了主模型外还要配哪些模型？** 这是 D0 必须定的事，决定切换链是否完整：

- 选项 A：同模型 `deepseek-v4.1-flash` 的另一网关/区域（最稳，缓存可复用）。
- 选项 B：同价带的另一家模型（如 qwen / glm 同档位）。
- 选项 C：暂不定，先做纯故障注入 mock 验证「按 priority 切换」逻辑本身。

> 硬约束：候选池**优先选支持 OpenAI 兼容接口（`/chat/completions`）的模型**，主流模型基本都支持，这样切换只是「换 base_url + model + key」，不触发参数转换。确需接 Anthropic / Gemini 原生协议时才评估 adapter 层（独立一期）。
>
> 建议：Demo 阶段先走 C（用 mock 验证优先级切换逻辑），同时并行确认 A/B 的采购与 key 配额。
