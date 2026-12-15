# 大模型调用「自动切换」探索方案（v0.1 · 结论待定）

> 配套调研：`docs/research/model-switching-research.md`
> 角色：激进架构师 · 结论待定，先验证再投入
> 目标：model 管理模块 + 大模型调用自动切换（以「故障转移」为第一优先级，不做难度路由）

---

## 一句话判断

现在最优动作不是定完整架构，而是用 **3 天 Demo** 验证「同价带故障转移能救多少故障、值不值得引入路由层」。方案落成**一个 `FallbackRouter`**（实现现有 `Provider` 接口，几十到一两百行，纯增量接入），而不是一套大而全的多模型路由系统。

---

## 我们要验证的假设

| # | 假设 H | 度量指标 | 阈值 T（采纳线） | 决断日 |
| --- | --- | --- | --- | --- |
| H1 | 主后端故障/限流时，「同价带第二后端」故障转移能把任务成功率提到可接受水平 | 故障注入下任务成功率、P99 延迟 | 成功率 ≥ 主通道正常时 95%，P99 增量 ≤ 20% | Demo 第 3 天 |
| H2 | 切换不显著打穿前缀缓存、不导致成本失控 | cached_tokens 命中率、单任务成本 | 命中率降幅 ≤ 30%，成本增幅 ≤ 2× | Demo 第 3 天 |
| H3 | fallback 模型能通过现有评测（工具调用等价） | golden set 通过率 | 备用 ≥ 主模型 90% | Demo 第 3 天 |

> 任一条不达标 → 说明「自动切换」对当前规模是负收益，停在「现有单 provider 重试 + 人工切配置」，**不引入路由层**。

---

## 推荐方案（乐观上限，待验证）

### 架构草图

```mermaid
flowchart LR
    subgraph 现有[现状：单后端]
        A[buildProvider] --> B[OpenAI Provider]
        B --> G[TokenHub 网关<br/>deepseek-v4.1-flash]
    end

    subgraph 目标[目标：薄路由层]
        C[sub.Run / loop.Engine] --> D[FallbackRouter<br/>实现 Provider 接口]
        D --> H{错误分类}
        H -->|可重试| P1[主: OpenAI A]
        H -->|主熔断/失败| P2[备: OpenAI B]
        H -->|再失败| P3[备: OpenAI C]
        D -->|selected_model / fallback_reason / attempts| L[CallLog / 监控]
    end
```

### 核心设计决策

1. **`FallbackRouter` 自己实现 `Provider` 接口**（`Name()` + `Chat()`）。它只是一个「包装另一个 Provider 的 Provider」，无侵入接入 `sub.Run` / `loop.Engine`，不改 `loop` / `sub` / `schema` / `tools`。

2. **候选池 = 按 `priority` 排序的模型列表**。每个模型带优先级，切换时按 `priority` 升序依次尝试（主备只是「优先级列表」的自然结果）。**硬约束：禁止向上跨档兜底**。价格天花板常量 `MaxFallbackPriceRatio = 1.5`。

3. **错误分类 → 单层重试 → 熔断 → fallback**。把重试归属**收口到路由层一处**，避免与 `openai.go` 内部重试乘法放大（详见「坑」）。

4. **打点复用现有 `CallLog`**。`callLogRecord` 已有 `Model` 字段，且 `KindLLMRequest/KindLLMResponse` 已在记录。切换动作补 `fallback_reason` / `attempts` 两个字段即可，不需要新建埋点管道。

5. **副作用隔离**：fallback 只用于「读路径」；涉及写文件/执行命令/动钱的关键步骤不自动降级（第一版用「是否携带副作用工具」粗判，够用）。

---

## 接口与数据模型

### 新增 `FallbackRouter`（`internal/llm/router.go`）

```go
// FallbackRouter 在多个 OpenAI 兼容后端之间做故障转移。
// 它本身实现 Provider，因此对上层（sub.Run / loop.Engine）完全透明。
type FallbackRouter struct {
    candidates []*OpenAI  // 已按优先级排序，[0] 是主
    breaker    map[string]*breakerState // 每候选一个熔断器
    maxRatio   float64    // fallback 价格倍率上限（默认 1.5）
}

func (r *FallbackRouter) Name() string { return "router" }

func (r *FallbackRouter) Chat(ctx context.Context, req Request) (*Response, error)
```

`Chat` 流程（伪代码，逻辑即方案）：

```
for _, c := range r.healthyCandidates() {        // 熔断器先过滤
    resp, err := c.Chat(ctx, req)                 // 复用 OpenAI 内部重试
    if err == nil {
        record(c.Name(), "primary", attempts)     // 打点 selected_model
        return resp, nil
    }
    if !isRetryable(err) {                        // 400/401/403/quota/上下文超长
        record(c.Name(), classify(err), attempts) // 记录 fallback_reason
        return nil, err                           // 不切后端，直接失败
    }
    r.breaker[c.Name()].onFailure()               // 熔断计数
    record(c.Name(), "fallback", attempts)        // 记录降级动作
    // 继续下一个候选
}
return nil, errAllExhausted                        // 全部失败
```

### 错误分类（`internal/llm/errors.go`，新增）

```go
// classifyError 把 OpenAI 返回的错误分成「可重试」「不可重试」「须告警」三类。
func classifyError(err error) errorClass {
    // 429 + insufficient_quota  → classQuota（熔断该通道 + 告警，不重试）
    // 429 / 5xx / 网络超时       → classRetryable（退避 + 可切后端）
    // 400 / 404（base_url 错）   → classBadRequest（改请求，不切后端）
    // 401 / 403                 → classAuth（告警，不切后端）
    // 上下文超长（context_length）→ classContextTooLong（走切大窗口专用链，第一版直接失败）
}
```

### 配置扩展（`internal/config/config.go`）

用**统一的 `models` 列表 + `priority`** 替代「主模型 + fallbacks」分离结构；运行时按 `priority` 升序依次尝试：

```go
type LLMConfig struct {
    // Models 是模型配置列表，按 priority 升序依次尝试。
    // 兼容旧配置：若为空，回退到 BaseURL/Model/APIKey 三字段（单模型模式）。
    Models []ModelConfig `json:"models"`

    // 旧单模型字段保留，向后兼容。
    BaseURL        string  `json:"base_url"`
    Model          string  `json:"model"`
    // ...
}

type ModelConfig struct {
    Name       string  `json:"name"`
    BaseURL    string  `json:"base_url"`
    APIKey     string  `json:"api_key"`
    APIKeyEnv  string  `json:"api_key_env"`
    Model      string  `json:"model"`
    Priority   int     `json:"priority"`     // 越小越优先，[0] 为默认主模型
    PriceRatio float64 `json:"price_ratio"`  // > 1.5 会被拒绝切换
}
```

`config.example.json` 同步加多模型示例，`config.json` 默认不启用（`models` 为空 = 现行为，完全兼容）。

---

## 与现有代码的接缝（精确到文件）

| 文件 | 改动 | 性质 |
| --- | --- | --- |
| `internal/llm/router.go` | **新增** `FallbackRouter` + 熔断器 | 纯增量 |
| `internal/llm/errors.go` | **新增** 错误分类 helper | 纯增量 |
| `internal/llm/llm.go` | 不动 `Provider` 接口 | 无改动 |
| `internal/llm/openai.go` | 加一个「返回 error 是否可重试」的导出 helper，或让 `Chat` 返回结构化错误 | 小改，向后兼容 |
| `internal/config/config.go` | `LLMConfig` 加 `Fallbacks` 字段 | 增量 |
| `cmd/harness/helpers.go` | `buildProvider` 改为：有 fallbacks 时返回 `FallbackRouter`，否则返回原 `OpenAI` | 单点改造 |
| `internal/event/calllog.go` | `callLogRecord` 加 `fallback_reason` / `attempts` 字段 | 增量，可选 |
| `loop` / `sub` / `schema` / `tools` | 不动 | 无改动 |

**关键性质**：全部改造是**增量式**，`buildProvider` 是唯一需要改「行为」的地方；删掉 `fallbacks` 配置即回到原样，**可撤回（分钟级）**。

---

## 72 小时 Demo 计划

| 天 | 动作 | 产出 |
| --- | --- | --- |
| D0 | 定候选池（选第二个同价带后端），写死度量脚本；加 `fallbacks` 配置段 | 假设清单 + 候选池配置 + 度量脚本 |
| D1 | 实现 `FallbackRouter`（错误分类 + 熔断 + fallback + 打点），接进 `buildProvider` | 可运行路由层 + 单测 |
| D2 | 故障注入（mock 强制 429/503/超时/流中断），跑真实 agent 任务 + golden set | 度量结果（成功率/P99/缓存命中/成本/质量） |
| D3 | 对照 H1/H2/H3 阈值，出 go/no-go | 结论 + 债与风险登记 |

**故障注入**用「可控 mock 后端」：一个包装 `OpenAI` 的 `faultyProvider`，按脚本在指定步注入 429/503/超时，用于 D2 压测，不依赖真实网关故障。

---

## 失败与退出

- **失败信号**：H1 / H2 / H3 任一不达标。
- **止损条件**：Demo 超 3 天未出结论，或发现 fallback 引入的成本/复杂度 > 收益。
- **回滚方式**：`FallbackRouter` 纯增量，删 `fallbacks` 配置即回单 provider，**分钟级撤回**。
- **影响面隔离**：只改 `buildProvider` 一处行为，不动核心 loop；`FallbackRouter` 无状态（熔断计数进程内），不引入新存储。
- **红线**：不可回滚 + 影响核心资金/用户数据 = 不激进（本方案 fallback 默认不覆盖「动钱/写」步骤，天然规避）。

---

## 技术债登记（验证通过才需记账）

| 债 | 原因 | 利息 | 到期日 |
| --- | --- | --- | --- |
| 价格倍率硬编码 `1.5` | 早期不建通用定价层 | 换模型/调价时手动改常量 | 接第三个后端前 |
| 熔断计数器进程内 | 单实例够用 | 多实例部署计数器漂移 | 上多实例前 |
| fallback 未覆盖流式中断 | 当前 `Stream:false` 非流式 | 上流式时补 | 上流式时 |
| 副作用判断用「是否携带写工具」粗判 | 早期不做细粒度权限 | 可能漏判/误判高危步骤 | 生产化前 |

---

## 如果验证通过：生产化要补的 5 件事

1. **备用通道余量审计**：确认备用 key/模型/账号吞吐 ≥ 主通道（否则它不是兜底，是另一个雷）。
2. **game day 演练**：季度强制注入主通道故障，防配置漂移（「备用 key 没开」只在第一次真实故障暴露）。
3. **降级档禁「动钱」**：路由层标记「高危步骤」，fallback 不自动降级。
4. **监控面板**：fallback 率、重试率、每模型每路由 P99、备用质量、缓存命中率。
5. **一键回滚开关**：路由表/模型别名进配置中心，一键切回单模型。

---

## 什么时候该改用稳健方案（降级触发）

1. 未来接资金/交易/支付核心链路且无法隔离验证 → 交 `architect-conservative`。
2. 团队无人愿意当 `FallbackRouter` 的 owner。
3. 候选池里根本没有第二个「同价带」后端可切（问题不成立，别做）。
4. 时间窗内只能完成「验证」无法完成「生产化」。

---

## 本方案明确「不做」的事（控制范围）

- ❌ 不做难度/成本路由（RouteLLM / FrugalGPT 那套，现在用不上）。
- ❌ 不引入 LiteLLM / OpenRouter 外部网关（新增单点 + Python/PG 依赖，与 Go 单体冲突）。
- ❌ 不做跨档「best available」兜底（账单暴涨 20× 的坑）。
- ❌ 不做流式切换（当前非流式）。
- ❌ 不重构 `Provider` 接口（已经够干净）。
