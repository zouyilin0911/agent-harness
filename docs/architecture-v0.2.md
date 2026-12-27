# AI Agent Harness 架构方案 v0.2（评审稿）

> 状态：**待评审，仍未写实现代码**。
> 依据：`docs/research/01~06`（OpenHands / Gemini CLI / OpenManus / LangGraph+Temporal / Agent 编排框架 / 记忆 / 沙箱）。
> 变更：v0.1 是"要不要做、做什么"；v0.2 是"具体怎么搭"。**9 条决策全部拍板（D1–D9）**，无待定项；下一步是 M1 契约评审，仍不写实现代码。
>
> **⚖️ 评审结论（2026-11-22）**：`docs/review/boss-review-v0.2.md`——**缩小范围（C 档）+ 有条件 Go**，批 10 人日只做"内核 + 3 工具 + 沙箱 + 事件回放 + zlog"；DAG 并行、记忆索引、Langfuse 推后。本文件保留为 B 档（25 人日）的完整蓝图。

---

## 0. 一句话

以 **OpenManus 的四层 Agent 骨架**为参照（语言换成 Go），把它的**串行 PlanningFlow 换成"就绪集 DAG + JoinMode 汇聚"的并行任务板**，记忆用 **本地 Markdown 做真源**（索引派生、mem0 可选补充），沙箱用 **microsandbox 为主、Docker 为同构备选**，记录层用**追加式事件日志 + 幂等重放**支撑恢复与评测——**代码、运行时数据、调试产物三者物理隔离**。

---

## 1. 边界

### 1.1 做什么

- 单机可跑的多 agent harness：主 agent 拆任务 → 任务板 → 并行子 agent → 汇聚 → 汇总。
- 代码执行能力（读写文件、跑命令、跑测试），带真隔离沙箱。
- 全过程可回放、可评测、可人工介入。
- 记忆可人手改（Markdown），不是黑盒向量库。

### 1.2 不做什么（明确划线）

- 不做分布式工作流引擎（不实现 Temporal 的 server / task queue / 确定性重放）。
- 不做多租户 SaaS（单机单用户；多租户留到 v2）。
- 不做 Web UI（先 CLI + 结构化事件流；UI 后置）。
- 不做通用 RAG 知识库（记忆只服务 agent 自身连续性）。
- 不做模型训练/微调。

---

## 2. 五条已定决策

| # | 决策 | 结论 | 主要依据 | 何时翻案 |
| --- | --- | --- | --- | --- |
| D1 | 骨架 | 照 OpenManus 四层（Base→ReAct→ToolCall→Manus）重构为 Go **接口组合**，不用继承 | 四层各 ≤300 行、一张纸能画完；Go 无继承，用接口 + 组合更自然 | 若循环里出现第三种"步"语义 |
| D2 | 调度 | **就绪集 DAG 为主 + fan-in 局部屏障**，不用全局 superstep | Agent 节点时长方差是数量级，BSP 实测多花 61%；且运行期要加节点 | 若任务变成"整批一起回滚/重试" |
| D3 | 记忆 | **Markdown 真源 + 派生索引（FTS5+sqlite-vec）+ mem0 可选 enricher** | 可手改、可 diff、可 Obsidian；mem0 v3 是 ADD-only，做不了冲突消解，只能补充 | 若召回质量成为瓶颈且愿意上 Postgres |
| D4 | 沙箱 | **microsandbox 为主**（无 daemon、microVM、官方 Go SDK），Docker(24.0.7) 为同构实现，LocalProcess 为逃生舱 | WSL 里 Docker 需宿主开着；microsandbox `go get` 即用 | 若 microsandbox beta 不稳 |
| D5 | 记录 | **追加事件日志 + 快照 + 幂等重放**，不做全量确定性重放 | LLM 输出不确定，重放必分歧；要的是"可恢复/可回放"不是"可重演" | 不可翻案（这是地基） |
| D6 | 汇总 | fan-in **默认确定性模板渲染**，LLM 综述作为可选开关 | 可复现、可测试、不额外烧 token；跨分支推理是少数场景 | 当"跨分支综合"成为高频需求 |
| D7 | 主 agent 位置 | **主 agent 不跑沙箱，只做编排**；策略层禁止它调用命令类工具 | 主 agent 只发 spawn/plan/join，响应快；执行安全由子 agent 的沙箱承担 | 若主 agent 需要直接读大文件做判断 |
| D8 | 记忆蒸馏 | **会话结束 + 手动命令**触发；压缩时只写 `session/` 候选 | 频繁蒸馏会把中间错误固化成"长期事实"，且干扰长任务 | 若候选堆积到影响召回 |
| D9 | 可观测 | **zlog(人读) + 事件日志(事实) + Langfuse(LLM trace) 三分离**；Langfuse 本地 Docker，OTLP 上报，默认关闭 | 三类记录混在一个 logger 里，必然互相污染；Langfuse 是 OTel backend，用官方 OTel Go SDK 而非 45★ 社区 SDK | 若上多后端，加 Collector |

### 2.1 D1 展开：为什么是 OpenManus 而不是 OpenHands

| | OpenManus | OpenHands SDK |
| --- | --- | --- |
| 内核代码量 | 四个文件、各 ≤300 行 | `local_conversation.py` 单文件 181KB |
| 可读性 | 一张纸画完控制流 | 需要跨 4 个仓追溯 |
| 并发 | 无（正好我们需要自己设计） | 默认 1，注释自承 race |
| 移植成本 | 低（结构清晰，改语言不改编排直觉） | 高（Pydantic + 大量插件机制） |

**保留它的结构**：`run() → step() → think()/act()`、`terminate` 哨兵、`max_steps/max_observe` 防御、`ToolCollection` + `to_param()` 单一协议出口、计划即工具。
**换掉它的实现**：串行 `for command in tool_calls` → 并行；全局单例（LLM/SANDBOX/plans）→ 每 run 独立实例；`Memory` 硬砍 100 条 → token 预算 + 分层；无事件日志 → 事件溯源。

---

## 3. 目录与文件布局（强隔离，不可混）

这是本方案的硬约束：**代码 / 记忆 / 运行时 / 调试 四类文件物理分开**，任何一类都不允许写进另一类的目录。

```
agent-harness/                  ← 仓库根（git 管理，只放"人写的东西"）
├─ cmd/                          ← 代码
├─ internal/                     ← 代码
├─ scripts/                      ← 脚本（clone-refs.sh 等）
├─ docs/                         ← 文档（research/ 调研，architecture 本方案）
├─ memory/                       ← 【记忆真源】人可改、可 git diff、可 Obsidian 打开
│   ├─ index.md                  ←   索引（人工可读目录，注入优先读它）
│   ├─ user/                     ←   用户级长期事实（一个事实一个文件）
│   ├─ project/                  ←   项目级长期事实
│   └─ session/<runID>/          ←   本次会话的候选记忆（未蒸馏，不注入）
├─ var/                          ← 【运行时数据】机器产生，.gitignore，可整体删
│   ├─ runs/<runID>/
│   │   ├─ meta.json             ←   run 元信息（任务、模型、预算、状态）
│   │   ├─ events.jsonl          ←   追加式事件日志（唯一事实源）
│   │   ├─ messages.jsonl        ←   LLM 消息快照（便于人读，非事实源）
│   │   └─ artifacts/<taskID>/   ←   子 agent 产出的大文件
│   ├─ sandboxes/<runID>/        ←   沙箱挂载的工作目录（agent 只能碰这里）
│   ├─ index/memory.db           ←   派生索引（FTS5 + sqlite-vec），可 rm -rf 重建
│   └─ logs/
│       ├─ app.log               ←   zlog 人读日志（100MB × 7 轮转）
│       ├─ app.jsonl             ←   logx 结构化镜像（便于 jq/grep）
│       └─ audit.log             ←   审计：只追加、不轮转、不可关闭
└─ tmp/                          ← 【调试产物】.gitignore，随时可删
    ├─ traces/                   ←   单次调试的 LLM 原文请求响应
    └─ scratch/                  ←   实验脚本、临时脚本
```

三条落地规则：

1. **运行时目录可由 `-data-dir` 覆盖**（默认 `./var`），但**永远不允许指到 `internal/` 或 `memory/` 内部**——启动时校验并拒绝。
2. **agent 的工作目录 = `var/sandboxes/<runID>/`**，绝不把仓库根当工作区。要改代码时，把目标仓库**挂载**进沙箱（只读或读写按任务声明），而不是让 agent 在 harness 源码树上乱跑。
3. **`.gitignore` 必须包含** `var/ tmp/` 与 `references/`（上游源码副本 175MB，不提交）；`memory/` **要提交**——它是可审阅的资产，不是缓存。

---

## 4. 分层与 Go 包结构

```mermaid
graph TB
    CMD[cmd/harness 命令行] --> SUPER[super 编排]
    SUPER --> LOOP[loop 内核]
    LOOP --> GW[llm 模型网关]
    LOOP --> TOOLS[tools 工具]
    LOOP --> CTX[context 上下文]
    LOOP --> MEM[memory 记忆]
    TOOLS --> SBX[sandbox 沙箱]
    TOOLS --> POL[policy 策略]
    LOOP --> EV[event 事件]
    SUPER --> EV
    EV --> STORE[var/runs 落盘]
    MEM --> MD[memory 目录]
    MEM --> IDX[var/index 索引]
```

```
cmd/harness/            入口：flag、装配、单任务与交互模式
internal/
  schema/               L0 契约：Event / Message / ToolCall / Task / Artifact
  llm/                  网关：Provider 接口、重试、计费、fake
  loop/                 L1：Turn（一次流式调用）+ Engine（ReAct 循环）
  super/                L2：board（DAG）/ sched（就绪集）/ journal（事件）/ hitl（人审）
  context/              L3：Builder（静态段+动态段）、Compressor、Budget
  tools/                L4：Registry、内置工具、MCP
  policy/               L5：Matcher、allow/deny/ask
  sandbox/              L5：Spec/Handle/三实现（microsandbox/docker/localproc）
  memory/               L6：MarkdownStore、Index、Mem0Enricher、Snapshot
  event/                L7：Bus、JSONLSink、Replay
  telemetry/            L7：trace、日志、成本归因
  eval/                 L8：回放驱动的回归集（后置）
```

依赖铁律：**只能向下依赖**，`schema` 与 `event` 被全层依赖但不反向依赖。禁止出现 OpenHands 那种"一个文件知道所有事"的中心化对象。

### 4.1 现状偏差与占位（2026-11-25 评审）

评审结论见 [architecture-review-2026-11-25.md](architecture-review-2026-11-25.md)。与本节的差异：

| 本节规划 | 现状 | 处理 |
| --- | --- | --- |
| `policy/` | **已落地**：`internal/policy`（Risk / Engine / GrantStore） | ✅ 2026-11-25 完成（M1） |
| `context/` | 未实现 | 建议改名 `contextbuild/`（避免与标准库同名） |
| `telemetry/` `eval/` | 未实现 | 已建占位包 `doc.go` |
| `super/` 含 `board`/`sched` | `board`/`sched` 为顶层平级包 | 暂不动（收拢收益低于改动成本） |
| `tools/` 含 MCP | MCP 是独立 `internal/mcp` | **保持独立**：`tools` 是被调用的契约，`skills`/`mcp` 是能力提供方，子包塞进父包会让依赖方向含混 |
| 记忆工具的位置 | 从 `tools/memory.go` 迁到 `internal/memory/tools.go` | ✅ 2026-11-25（M2），依赖方向改为 memory → tools |
| 能力提供方没有统一契约 | 新增 `internal/capability`（`Provider`），skills / mcp 各实现一份 | ✅ 2026-11-25（M3），加第三种能力不改组合根 |

另外两条比"层级编号"更重要的规则，后续评审按这个判：

1. **实现依赖契约**：`memory` / `skills` / `mcp` 可以 import `tools`，`tools` 不许 import 它们；
2. `policy` 不 import 任何业务包，只接受标注字符串，保证任何工具都能复用。

---

## 5. 核心数据模型（设计草案，非最终代码）

### 5.1 事件（唯一事实源）

```go
type Event struct {
    Seq       int64           `json:"seq"`        // 写入方单调分配
    RunID     string          `json:"run_id"`
    AgentID   string          `json:"agent_id"`
    ParentID  string          `json:"parent_id,omitempty"` // 事件树
    TaskID    string          `json:"task_id,omitempty"`
    Kind      EventKind       `json:"kind"`
    Time      time.Time       `json:"time"`
    Payload   json.RawMessage `json:"payload"`
}

type EventKind string
const (
    RunStarted   EventKind = "run.started"
    TurnStarted  EventKind = "turn.started"
    LLMRequest   EventKind = "llm.request"
    LLMResponse  EventKind = "llm.response"
    ToolCall     EventKind = "tool.call"
    ToolResult   EventKind = "tool.result"
    TaskSpawned  EventKind = "task.spawned"
    TaskDone     EventKind = "task.done"
    JoinMerged   EventKind = "join.merged"
    Condensed    EventKind = "context.condensed"
    AskHuman     EventKind = "hitl.ask"
    HumanAnswer  EventKind = "hitl.answer"
    RunFinished  EventKind = "run.finished"
    RunFailed    EventKind = "run.failed"
)
```

关键点：**压缩不是删除事件，而是追加 `Condensed` 事件**（抄 OpenHands 墓碑），读取时由投影层应用。

### 5.2 任务与图（super agent 核心）

```go
type TaskID string

type Task struct {
    ID         TaskID            `json:"id"`
    Subject    string            `json:"subject"`
    Prompt     string            `json:"prompt"`      // 子 agent 的任务描述
    Role       string            `json:"role"`        // general / coder / reviewer ...
    BlockedBy  []TaskID          `json:"blocked_by"`
    WriteScope []string          `json:"write_scope"` // glob 前缀，冲突检测用
    Budget     Budget            `json:"budget"`      // token / steps / duration
    Retry      *RetryPolicy      `json:"retry,omitempty"`
    Status     TaskStatus        `json:"status"`
    Attempt    int               `json:"attempt"`
}

type TaskStatus uint8
const (
    Pending TaskStatus = iota
    Running
    Waiting       // 等人审
    Completed
    Failed
    Cancelled
    Blocked       // 依赖永远无法满足（环/上游失败）
)

type Edge struct {
    From, To TaskID
    When     func(a Artifact) bool // 条件边，nil = 无条件
    Join     JoinMode              // 汇聚语义
}

type JoinMode uint8
const (
    JoinAll JoinMode = iota // 所有前驱完成（默认）
    JoinAny                 // 先到先得，取消其余
)
```

### 5.3 fan-in 的输入契约

```go
type Artifact struct {
    TaskID  TaskID          `json:"task_id"`
    Status  string          `json:"status"`   // ok / partial / failed
    Summary string          `json:"summary"`  // ≤2000 字符，直接进父上下文
    Paths   []string        `json:"paths"`    // 大产物：只给路径
    Meta    map[string]string `json:"meta"`
}

type JoinInput map[TaskID]Artifact // key = 直接前驱，禁止用共享 transcript
```

**这是从 ADK `JoinNode` 抄的关键设计**：下游按前驱命名取结果，并发无串扰、token 不随分支数膨胀。

### 5.4 记忆

```go
type Snippet struct {
    Subject string            // 唯一键，例 "gotcha/raw-github-blocked"
    Body    string            // markdown：事实 / 证据 / 影响
    Tags    []string
    Meta    map[string]string
}

type Memory interface {
    Remember(ctx context.Context, s Snippet) (id string, err error)
    Recall(ctx context.Context, query string, k int) ([]Hit, error) // 返回路径+行号
    Forget(ctx context.Context, id string) error
    Reindex(ctx context.Context, force bool) error
    Snapshot(ctx context.Context, budget int) (string, error) // 注入用
}
```

---

## 6. 运行机制

### 6.1 单 agent 循环（Turn 与 Engine 分开）

抄 Gemini CLI 的关键取舍：**一个 Turn = 一次模型流式调用，不是一次用户提问**。

```
Engine.Run:
  for step < maxSteps && !done:
     turn := Turn.Run(ctx, messages, tools)   // 一次流式调用，发 llm.request/response
     if turn.ToolCalls empty: break
     for call in turn.ToolCalls (可并行，见下):
         result := tools.Execute(call)         // 发 tool.call/tool.result
         append(messages, toolMessage(result))
     if hasTerminate(turn): done = true
```

并行工具的三条纪律（OpenManus 与 OpenHands 都栽在这）：
1. 只读工具默认可并行；写工具按 `write_scope` 串行。
2. 并行时必须先声明写集，冲突返回 `ErrWriteConflict`，**绝不允许"最后写的赢"**。
3. 每个工具的输出按 `max_observe` 截断（抄 OpenManus），截断后插 `[truncated N bytes]`。

### 6.2 DAG 调度：就绪集 + 局部屏障

**不用全局 superstep**（LangGraph 的 BSP）——agent 节点时长方差是数量级，实测例子中 BSP 比就绪集多花 61%。

```go
// 调度器主循环：单 goroutine，只有它能改图（等价 Temporal 的单协程，但只约束调度器）
for {
    ready := board.ReadySet()                 // indegree == 0 且 Pending
    for _, t := range ready {
        if inflight < maxParallel { go runTask(t) }
    }
    select {
    case ev := <-done:
        board.Record(ev)                      // 落事件日志
        board.DecIndegree(ev.TaskID)          // 推进后继
    case <-ctx.Done():
        return
    }
    if len(ready) == 0 && inflight == 0 { break }
}
```

`JoinMode` 语义：
- `JoinAll`：所有前驱完成才入就绪集（计数归零），**这就是"局部屏障"**——只有汇聚节点等，不阻塞其它分支。
- `JoinAny`：任一前驱完成即入就绪集，其余分支 `cancel`（抄 CrewAI racing listeners，但不吞异常）。

### 6.3 fan-in 与汇总

汇聚节点收到的输入是 `JoinInput`（前驱 → Artifact），而不是一段拼接文本。汇总有两种做法，**默认前者**：

1. **确定性汇总**（默认）：按前驱顺序模板渲染，交给父 agent 做最终表述。可复现、可测试。
2. **LLM 汇总**（可选）：把 `JoinInput` 交给一次模型调用生成综述。贵、不可复现，只在需要跨分支推理时用。

### 6.4 中断与人审

对齐 LangGraph 的 `interrupt()` 语义，但落到任务粒度：

- 任务状态 → `Waiting`，写 `hitl.ask` 事件，**进程可以退出**。
- resume 时按 `TaskID` 取回答案，**带值从头重跑该节点**（因为副作用必须重放，所以工具调用要先 `record` 再判断是否中断）。
- 关键区别：`Waiting` 不占 in-flight 名额，**其它分支继续推进**——这是就绪集相对 superstep 的实质优势。

### 6.5 恢复

三条纪律（抄 Temporal 的一半，丢掉不确定性重放）：

1. 事件 `{Seq, Kind, TaskID, Attempt, Payload}`，写入方单调分配 `Seq`。
2. 恢复时跳过 `Seq <= lastApplied` 的重复投递（幂等应用）。
3. 「执行」与「记账」分离：执行成功但事件未落盘 → 重启会重跑，所以**每个节点必须幂等或带幂等键**（`RunID+TaskID+Attempt`）。

---

## 7. Super Agent 的五个原语

| 原语 | 解释 | 来自 |
| --- | --- | --- |
| `plan` | 计划是一等数据，`create/update/mark_step/get/list/delete` 七个命令，四态 + 文本标记渲染回灌 | OpenManus `PlanningTool` |
| `spawn` | 派子 agent：独立 memory、独立事件子树、独立沙箱作用域、预算从父切块 | OpenHands `TaskTool` / Gemini CLI subagent |
| `join` | 汇聚：`JoinAll` 计数屏障 / `JoinAny` 竞速取消；输入是 `JoinInput` | AutoGen GraphFlow + ADK JoinNode |
| `ledger` | 任务账本（facts / plan / stalls / revision），只在 stall 或人工请求时触发**重规划补丁**，不接管主控制流 | Magentic-One（降级使用） |
| `board` | 任务板本身：`BlockedBy`、`WriteScope`、`Owner`、`Status`，可持久化、可恢复 | 自研（三家都没有） |

四道硬约束（全部来自实战教训）：

1. **禁递归**：子 agent 不能再 spawn（Gemini CLI 的 `ERROR_NO_COMPLETE_TASK_CALL` + 递归保护）。
2. **必须交结构化结果**：`complete_task{status, summary, paths}`，否则记失败。
3. **双限 + 预算切块**：`maxTurns=30`、`maxDuration=10min`、token 预算继承且不超父。
4. **权限只减不增**：`子 ToolSet ⊆ 父 ToolSet`，`Policy` 只能更严。

### 7.1 一次 super agent 任务的时序

```mermaid
sequenceDiagram
    participant U as 用户
    participant M as 主 Agent
    participant B as 任务板
    participant S as 调度器
    participant A as 子 Agent A
    participant C as 子 Agent B
    participant J as 汇聚节点
    U->>M: 任务
    M->>B: plan 拆成 3 步 + spawn A spawn B
    B->>S: 就绪集 A B
    S->>A: 独立沙箱 独立事件子树
    S->>C: 独立沙箱 独立事件子树
    A-->>S: complete_task Artifact
    C-->>S: complete_task Artifact
    S->>B: DecIndegree 归零
    B->>J: JoinAll 就绪
    J->>M: JoinInput 按前驱命名
    M->>U: 汇总答复
```

### 7.2 上下文隔离的四级

| 级别 | 做法 | 防什么 |
| --- | --- | --- |
| L1 记忆隔离 | 子 agent 独立 memory，只拿 task 文本 + 显式快照 | 工具噪音污染父上下文 |
| L2 结果压缩 | 子 agent 自己写 ≤2000 字符结构化摘要 | 长报告撑爆父上下文 |
| L3 引用而非内容 | 大产物落 `var/runs/<id>/artifacts/`，只传路径 | 大文件进不了上下文 |
| L4 事件可追溯 | 完整轨迹带 `parent_id` 留在事件日志 | 隔离导致失去可观测 |

---

## 8. 记忆：Markdown 真源 + 派生索引 + mem0 可选

### 8.1 三层记忆归位

| 层 | 载体 | 谁写 | 是否注入 |
| --- | --- | --- | --- |
| 工作记忆 | 当前上下文窗口 | 循环自己 | 就是它 |
| 会话记忆 | `var/runs/<id>/events.jsonl` + `messages.jsonl` | 事件写入方 | 投影后注入 |
| 长期记忆 | `memory/**/*.md` | **只有蒸馏器** | 按预算注入 |

**agent 本人只能写 `memory/session/<runID>/candidates.md`**（候选），蒸馏器在会话结束/压缩时把它提炼进 `memory/user/`、`memory/project/`。这条纪律防止 agent 把自己的胡话写成"长期事实"。

### 8.2 文件布局与格式

```
memory/
├─ index.md                 ← 人类目录，注入时优先读它
├─ user/                    ← 跨项目事实：偏好、环境 gotcha
│   └─ gotcha__raw-github-blocked.md
├─ project/                 ← 本仓库事实：架构决策、约定
│   └─ arch__dag-scheduling.md
└─ session/<runID>/
    └─ candidates.md
```

单个文件格式（frontmatter + 三段式正文，抄 basic-memory 的 Observation 结构）：

```markdown
---
subject: gotcha/raw-github-blocked
tags: [network, github]
updated: 2026-11-22
sources: [run-20261122-01]
---

## 事实
raw.githubusercontent.com 在本机被代理拦截，返回 404。

## 证据
三次抓取均为 404；github.com/.../raw/ 通道正常。

## 影响
抓源码一律用 github.com/.../raw/<ref>/<path>。
```

**一个事实一个文件，`subject` 即路径** —— 这样冲突就是"同路径"，取代就是覆写，天然可 diff。

### 8.3 注入策略

抄 OpenHands 的 `_truncate_top`：**6000 字符预算、按整行丢弃、保尾部、插 `[earlier memory truncated]`**。
并且**必须用 `<UNTRUSTED_CONTENT>` 包裹**——MD 记忆是 prompt injection 的天然入口（agent 可能把网页内容写进记忆）。

### 8.4 索引与 mem0

- **派生索引**：`var/index/memory.db`，FTS5 + sqlite-vec；用 `stat + sha256` 做增量，`Reindex` 幂等；**删掉索引只变慢，不丢数据**。
- **mem0**：可选 enricher，自托管（`server/`，Postgres+pgvector，API `:8888`），Go 侧只打 REST（无官方 Go SDK，OSS 端点无 `/v1` 前缀）。**单向灌入、永不回流**——它 v3 是 ADD-only，不承担冲突消解。
- **顺序**：MVP 先做 MD + FTS5；召回不够再加 sqlite-vec；mem0 放到第二优先，失败静默降级。

---

## 9. 记录与可观测

三类记录分开，**不共用一个 logger**：

| 类别 | 载体 | 用途 | 失败影响 |
| --- | --- | --- | --- |
| 人读运行日志 | `zlog` → `var/logs/app.log`（+ `app.jsonl` 结构化镜像） | 排障时人看 | 无 |
| 机器事实日志 | `var/runs/<runID>/events.jsonl` | 重放、恢复、评测 | **致命**，写不进必须中止 |
| LLM 调用追踪 | **Langfuse**（自托管，OTLP 上报） | 用户查询/token/成本/延迟/子 agent 树 | 无，降级为只写本地 |
| 审计 | `var/logs/audit.log`（只追加、不轮转） | 谁让 agent 干了什么危险动作 | 致命 |

### 9.1 zlog 的角色与边界

`zlog`（你自己那套，687 行）**保留作人读文本层**：7 级、`Logger/FormatLogger/CtxLogger` 三套接口、`CtxWithLogID` 正好提供"一次请求一个 id"。

但**不直接用它当全局日志**，外面包一层 `logx` 补四个缺口（不改 zlog 本体，别的项目还在用）：

| 缺口 | 补法 |
| --- | --- |
| 无结构化字段 | `logx.With(ctx, "run_id", ...)` → 同时写文本与 JSONL |
| 无轮转 | `logx` 自己按大小轮转（100MB × 7） |
| ctx 只有 log_id | 自定义 ctx key，携带 run/task/agent/trace id |
| `Fatal` 直接 `os.Exit(1)` | 约定 harness 内**禁用** Fatal，统一 Error + 返回 error |

另有两个已知问题在实现时规避：`SetLevel/SetOutput` 非并发安全（只在启动阶段设置）、`getGoroutineID()` 返回的是栈长度而非 goroutine id（`log_id` 自己生成，不复用它）。

### 9.2 Langfuse：本地 Docker 部署

- `langfuse/langfuse` **37,710★**，OSS + EE 同源，官方 Docker Compose 自托管。
- 依赖 postgres:17 / clickhouse:26.3 / redis:7 / minio；本机 3000 端口被 open-webui 占用，**映射到 3100**。
- 部署文件已落地：`deploy/langfuse/docker-compose.yml` + `scripts/langfuse-up.sh`（`.env` 自动生成，弱密钥仅限开发）。
- 接入走 **OTLP/HTTP**：`POST /api/public/otel`，Basic Auth（`pk-lf-*`:`sk-lf-*`），必须带 `x-langfuse-ingestion-version: 4`，**不支持 gRPC**。
- Go 侧**不用社区 SDK**（两个都只有 45★），用官方 **OpenTelemetry Go SDK + OTLP HTTP exporter**，将来换 Tempo/Jaeger 不用改埋点。

**代码接入状态（2026-12-27）**：`internal/telemetry` 已实现零依赖 OTLP/HTTP JSON 导出并挂到 CLI 与 daemon 的事件总线（默认关闭、fail-open、凭据脱敏、`langfuse.session.id` 挂到每个 span），`go vet/test ./...` 全绿，并用本地 OTLP 接收端实测 `-fake` run 产出完整调用树（7 spans：root → 3 generation → 3 tool）。**部署状态仍待 Docker 通道恢复后实测 Langfuse 服务端**。

**部署状态（2026-11-22 实测，未完成）**：编排文件 `.env`/compose 已就绪，但**镜像拉取被网络卡住**：

| 现象 | 结论 |
| --- | --- |
| `registry-1.docker.io` 直连 4s 超时 | 必须走镜像加速 |
| 加速器（daocloud）能拉 `library/*`，但 `postgres:17`/`redis:7`/`clickhouse` 90s 内只下完部分层 | 慢，非不可用；需要更长超时或预先 `docker pull` |
| `docker.langfuse.com/langfuse` 的 manifest 引用了 Docker Hub 的层 | **直接失败**，必须给 langfuse 也配可用的 Hub 通道 |
| `cgr.dev/chainguard/minio` | `unable to decode token response`（Chainguard 匿名 token 问题），改用 `minio/minio` |

处理办法（三选一）：① 给 docker daemon 配一个能代理任意仓库的加速器；② 宿主机开代理后重启 Docker Desktop；③ 在能联网的机器上 `docker save` 后离线 `docker load`。**在这个问题解决前，Langfuse 只作为"设计已就绪、运行待验证"**，不作为 M2 的前置依赖。

埋点映射：`run → trace`、`Turn → generation`、`工具 → tool`、`子 agent → agent span`（用 OTel parent span 挂树，与事件日志的 `ParentID` 同构）、`压缩/人审 → event`。`langfuse.user.id` / `langfuse.session.id` 需打到**每个 span** 才可过滤（用 Baggage 传播）。

**双向定位**：`zlog` 的 `log_id` 写进 `langfuse.trace.metadata.log_id`，于是"UI 看到异常 trace → 拿 log_id grep app.log"是 5 秒的事。

### 9.3 三条纪律

1. 可观测**必须可失败**：Langfuse 连不上、日志写不进，都不能让 agent 主流程失败（异步批量上报，错误只 Warn 一次）。
2. **默认关闭**：`LANGFUSE_ENABLED=false` 时不初始化 exporter，零依赖零开销。
3. **脱敏**：`input/output` 默认只发前 2KB + 全文哈希；密钥、绝对路径按正则剔除（本地部署数据不出机器，但会长期留在 postgres/clickhouse）。

---

## 10. 沙箱

### 10.1 选型（本机已实测）

| 环境事实 | 值 |
| --- | --- |
| WSL Docker | **可用**，server 24.0.7（用户已启动 Docker Desktop 并开启 WSL 集成） |
| `/dev/kvm` | 在位，`unshare -Ur` 可用 |
| 选定主实现 | **microsandbox**（`superradcompany/microsandbox`，9,167★，Apache-2.0，官方 Go SDK，microVM，无 daemon） |

**分工**：
- `microsandbox`：**日常执行主力**（快、免 daemon、真隔离）。
- `docker`：**同构实现与 CI/生产目标**（gVisor `runsc` 只需改 `HostConfig.Runtime` 一行）。
- `localproc`：**逃生舱**（本机进程 + 命令白名单 + 超时），用于沙箱自身故障与单测提速，不用于不可信代码。

### 10.2 接口（5+1 个动词）

```go
type Spec struct {
    Image    string
    WorkDir  string        // 挂载进沙箱的宿主目录（必须是 var/sandboxes/<runID>）
    Env      map[string]string
    CPUs     float64
    MemoryMB int64
    Net      NetworkPolicy // 默认零出网
    MaxLife  time.Duration
}

type Sandbox interface {
    Create(ctx context.Context, spec Spec) (Handle, error)
    Exec(ctx context.Context, h Handle, cmd []string, opt ExecOpt) (*Result, error)
    Upload(ctx context.Context, h Handle, dst string, r io.Reader, mode uint32) error
    Download(ctx context.Context, h Handle, src string, w io.Writer) error
    Stat(ctx context.Context, h Handle, path string) (*FileInfo, error)
    Destroy(ctx context.Context, h Handle) error // 幂等
    Capabilities() Caps
}
```

三条语义约定：**命令非 0 退出不是 error**（放 `Result.ExitCode`）；**统一走 shell 不解析 argv**（各实现分词规则不同）；**Upload/Download 必流式**（大文件不能进内存）。

### 10.3 权限与沙箱分开

沙箱回答"在哪执行"，策略回答"准不准执行"。`policy` 层独立：结构化 `Matcher{Name, MCP, Args}`（**不抄 Gemini CLI 的 argsPattern 正则**），决策 `allow / deny / ask`，按 tier 定优先级。子 agent 的策略只能更严。

---

## 11. 与三个开源项目的对照

| 维度 | OpenHands | Gemini CLI | OpenManus | **我们** |
| --- | --- | --- | --- | --- |
| 执行循环 | Conversation 驱动 Agent + ActionBatch | Turn 单轮流式 + 上层编多轮 | run→step→think/act | **Turn + Engine 分离**（抄 Gemini CLI） |
| 编排 | 父子树 + TaskTool | subagent 工具 + 禁递归 | 串行 PlanningFlow | **就绪集 DAG + JoinMode**（自研） |
| fan-in | 无 | 结构化 complete_task | 字符串返回 | **JoinInput 按前驱命名**（抄 ADK） |
| 压缩 | 墓碑事件 + View 投影 | 六态压缩 + 截断降级 | 三处硬裁剪 | **墓碑 + 预算 + 保尾部** |
| 记忆 | 两层 MEMORY.md 6000 字符 | GEMINI.md 三层 + JIT | 内存 list 100 条 | **MD 真源 + 索引派生** |
| 沙箱 | BaseWorkspace 5 方法 | seatbelt/容器的严格度×网络矩阵 | Docker 单例 | **microsandbox/docker/localproc 三实现** |
| 记录 | 事件溯源（强） | OTel（强） | 纯文本日志（弱） | **事件日志 + 幂等重放** |
| 并发 | 默认 1，注释承认 race | 工具分批 + 上限 | 全串行 | **并行 + write_scope 冲突检测** |

---

## 12. 风险与未决

### 11.1 已识别风险

| 风险 | 影响 | 缓解 |
| --- | --- | --- |
| microsandbox 仍是 beta | 沙箱层不稳 | 接口隔离 + Docker 实现随时顶上 + localproc 兜底 |
| **镜像拉取通道不可靠**（已发生） | Langfuse 起不来、沙箱镜像拉不动 | 先解决 registry 通道（换加速器/代理/离线导入），再谈依赖镜像的方案 |
| DAG 调度出现死锁/环 | 任务卡死 | 加图校验（环检测）+ `Blocked` 状态 + 看门狗超时 |
| 事件日志膨胀（30k+ 事件） | 恢复变慢 | 快照 + 压缩事件 + 只物化必要区间 |
| 子 agent 产物质量方差大 | 父层反复返工 | 强制结构化 `complete_task` + 失败可重试 |
| MD 记忆被注入污染 | 安全 | `<UNTRUSTED_CONTENT>` 包裹 + 只有蒸馏器能写长期层 |

### 11.2 已定的三个细节（原未决点，已拍板）

| # | 决策 | 结论 | 落地方式 |
| --- | --- | --- | --- |
| D6 | 汇总策略 | **确定性模板**为默认 | `join` 节点按前驱顺序渲染 `JoinInput`，输出可复现文本；LLM 综述做成 `JoinMode` 之外的独立开关 `Summarizer: template \| llm` |
| D7 | 主 agent 是否在沙箱内 | **不在** | 主 agent 的 `ToolSet` 只含 `plan / spawn / join / ask_human / complete_task`；任何 `bash/exec` 类工具在装配期就被剔除，策略层再兜一层 deny |
| D8 | 记忆蒸馏时机 | **会话结束 + 手动命令** | 会话结束触发一次蒸馏；压缩时只追加 `memory/session/<runID>/candidates.md`，不写 `user/`、`project/` |

**D7 的一个副作用要在实现时注意**：主 agent 看不到文件内容，只能看子 agent 的 `Artifact.Summary` 与 `Paths`。若它需要"看一眼"某个文件，走 `read` 这类**只读工具直连**（不进沙箱），并在事件里记 `policy=readonly`。这条口子必须窄：只读、限路径、限大小。

---

## 13. 里程碑（契约先行，代码后置）

| 阶段 | 交付 | 验收 |
| --- | --- | --- |
| M0（当前） | 本方案 + 6 份调研 | 你评审通过 |
| M1 | 契约层定稿：Event / Task / Artifact / Tool / Memory 五个接口签字 | 不改字段就能写代码 |
| M2 | 单 agent 内核（Turn + Engine + 3 个工具 + localproc 沙箱） | 跑通"读文件→改文件→跑测试" |
| M3 | DAG 任务板（就绪集 + JoinAll + 事件恢复） | 主 + 3 子并行、断点恢复 |
| M4 | 记忆（MD + FTS5 + 快照注入） | 跨会话召回 |
| M5 | 沙箱切 microsandbox + 人审（Waiting/resume） | 冷启动 P95 < 3s |
| M6 | 评测（回放 + 回归集） | 改 prompt 可量化对比 |

**M1 之前不写实现代码**——这是本版的结论。

---

## 附：文档索引

| 文档 | 内容 |
| --- | --- |
| [01-openhands.md](research/01-openhands.md) | 事件溯源、Condenser、TaskTool、Workspace 抽象 |
| [02-gemini-cli.md](research/02-gemini-cli.md) | Turn 事件流、工具七态状态机、subagent 四道硬约束 |
| [03-openmanus.md](research/03-openmanus.md) | 四层 Agent 继承链、计划即工具、串行编排的边界 |
| [04a-langgraph-temporal.md](research/04a-langgraph-temporal.md) | BSP superstep、确定性重放、就绪集 vs 屏障判据 |
| [04b-agent-orchestration.md](research/04b-agent-orchestration.md) | GraphFlow/JoinNode/ledger、handoff vs spawn |
| [05-memory.md](research/05-memory.md) | MD 真源、mem0 事实核查、注入与蒸馏 |
| [06-sandbox-options.md](research/06-sandbox-options.md) | Docker/gVisor/microsandbox/agent-sandbox 对比与 Go 接口 |
| [07-logging-observability.md](research/07-logging-observability.md) | zlog 能力/缺口评估、Langfuse 自托管与 OTLP 接入、埋点映射 |
| 源码副本 | `references/`（gemini-cli、OpenManus、software-agent-sdk、langgraph、temporal-sdk-go 等） |
