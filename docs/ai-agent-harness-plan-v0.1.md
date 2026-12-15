# Go Agent Harness 探索方案（v0.1 · 结论待定）

> 生成时间：2026-11-22。配套调研：`docs/research/01-openhands.md`、`02-gemini-cli.md`、`03-openmanus.md`。
> 本文按「激进架构师」格式写：**不给无法证伪的结论**，只给假设、实验、阈值、决断日。分歧点集中在第 10 节，等你拍板。
>
> **⚠️ 已被 [architecture-v0.2.md](architecture-v0.2.md) 取代**：第 10 节的 5 个分歧点已拍板（自研 Go 内核 / DAG 并行 / 就绪集调度 / microsandbox / MD 记忆），本文件保留作为「为什么这么选」的推演过程。

---

## 0. 一句话判断

现在最优动作**不是**挑一个开源项目 fork，而是用 **10 个工作日**做一版 Go 原生最小内核 + 一个真正的 super agent 调度器，用 3 组可证伪实验决定"继续投 / 换范式 / 收手"。
成本封顶：1 人 × 10 人日，全部在新仓库 `agent-harness`，不碰任何现有系统。
收益上限：一套能自托管、可回放、可评测、能并发调度子 agent 的执行底座——这块目前没有 Go 生态的现成答案（三个参照项目分别是 TypeScript / Python）。

**结论待定**，决断日 **2026-12-02**（D+10）。

---

## 1. 你的思维导图：保留什么、改什么

你的 6 层（执行循环与任务编排 / 上下文工程 / 工具执行与任务编排 / 记忆系统 / 沙箱 / 记录层）方向是对的，**分层粒度也基本合理**。需要改的是 5 处，其中 2 处是概念层级错误、3 处是缺层。

### 1.1 概念层级错误（必须改）

| 你画的 | 问题 | 建议 |
| --- | --- | --- |
| `执行循环` 下挂 `TOT` / `思考-行动-思考` / `COT` 三个并列子节点 | **它们不在同一层**。`思考-行动-思考`（ReAct）是**执行循环本身**；`COT` 是**推理格式**（在单次模型调用内部生效）；`TOT` 是**搜索策略**（要多次采样 + 剪枝 + 回填，属于循环之上一层的编排能力） | 拆成三层：`Loop`（ReAct 循环）/ `ReasoningFormat`（CoT、plan-first）/ `SearchStrategy`（ToT、best-of-N、reflexion）。ToT 绝不是循环里的一个分支 |
| `上下文压缩` 挂在 `工具执行与任务编排` 下 | 压缩的对象是**上下文**，不是工具。三个参照项目（OpenHands Condenser、Gemini CLI `context/`、OpenManus `max_observe`）都把它放在上下文层 | 移到「上下文工程」，与 `提示词工程`、`信息管理` 并列 |
| `输入文字`（两处） | 看不出语义，像是画图占位 | 工具层那个应为「工具输出回填/截断」，沙箱那个应为「执行环境入口」 |

### 1.2 缺的 3 层

1. **契约层（Action / Observation / Event）**——最容易漏、但最贵的一层。三个项目都把它当一等公民：OpenHands 的 `Event` + `Action`/`Observation` 成对协议、Gemini CLI 的 `ServerGeminiStreamEvent` 判别联合、OpenManus 的 `Message`/`ToolResult`。**没有稳定契约，后面所有能力（压缩、回放、评测、UI）都要返工。**
2. **模型网关（LLM Gateway）**——provider 抽象、重试/降级、token 计费、prompt cache 友好。OpenHands 用 prompt 静态段/动态段分离换 cache 命中，Gemini CLI 用 `ContentGenerator` 装饰器链，都是成本工程。
3. **评测层（Eval）**——Agent 是非确定系统，没有 trajectory 回放 + 评测集，你无法回答"改这个 prompt 是变好还是变坏"。这也是三个项目里 OpenManus 最大的空白（无持久化，进程一挂全丢）。

另外建议把 **权限/策略（Policy）** 从沙箱里拆出来：沙箱是"在哪执行"，策略是"准不准执行"。Gemini CLI 的 `allow/deny/ask_user` + 五层 tier 已经证明这两件事混在一起会失控。

### 1.3 目标分层（9 层）

```mermaid
graph TB
    subgraph L8[L8 评测与回放]
      EVAL[Trajectory 回放 与 评测集]
    end
    subgraph L7[L7 记录层]
      BUS[事件总线]
      STORE[事件存储 追加式]
      OBS[Trace Metrics Audit]
    end
    subgraph L6[L6 记忆]
      STM[短期 会话事件]
      LTM[长期 文件 与 检索]
      EPI[情景 任务轨迹]
    end
    subgraph L5[L5 沙箱与权限]
      SBX[执行环境 Local Docker Remote]
      POL[策略 allow deny ask]
    end
    subgraph L4[L4 工具]
      REG[注册表]
      RUN[调度 状态机 并发]
      MCP[MCP 与 远端能力]
    end
    subgraph L3[L3 上下文工程]
      BUILD[组装 静态段 与 动态段]
      COMP[压缩 截断 掩码]
      RETR[检索与引用]
    end
    subgraph L2[L2 编排]
      PLAN[计划即工具]
      TASK[任务板 DAG]
      SPAWN[子 Agent 调度]
    end
    subgraph L1[L1 内核]
      LOOP[ReAct 循环]
      BUDGET[预算 与 卡死检测]
    end
    subgraph L0[L0 契约层]
      SCHEMA[Event Action Observation Message]
    end
    GW[模型网关 Provider 重试 计费]
    L0 --> L1 --> L2 --> L3 --> L4 --> L5
    L6 --> L3
    L4 --> L7
    L1 --> GW
    L7 --> L8
```

---

## 2. 三个参照项目：一句话定位 + 对比

| 项 | OpenHands | Gemini CLI | OpenManus |
| --- | --- | --- | --- |
| Stars（2026-11-22 实测） | 93,981 | 108,977 | 59,005 |
| License / 语言 | MIT / TypeScript + Python | Apache-2.0 / TypeScript | MIT / Python |
| 本项目地位 | **Agent 运行时 + 协议层**的工业级参考 | **CLI harness 治理细节**的工业级参考 | **最小可读内核 + 计划编排**的教学参考 |
| 一句话架构 | `EventLog` 事件溯源 → `Conversation` 驱动 → `Agent` 单步 → `_ActionBatch` 批执行 → `Workspace` 沙箱；压缩是"墓碑事件 + View 投影" | `Turn` 只做一次流式调用 → `scheduler` 七态状态机调度工具 → `confirmation-bus` 解耦确认 → `context/` 流水线压缩 → subagent 包装成同名工具 | `BaseAgent.run` → `ReAct.step` → `ToolCall.think/act` 分层继承；`PlanningFlow` 串行调度；`PlanningTool` 把计划做成 7 命令函数工具 |
| 最强的 3 个机制 | ① 事件溯源 + Condensation 墓碑（压缩不毁审计）② 子 agent = 普通工具 + Markdown 定义 + 工具作用域 ③ `BaseWorkspace` 只有 5 个方法 | ① 工具调用七态联合类型（非法状态无法构造）② 确认总线 correlationId + `ModifyWithEditor` 循环 ③ subagent 四道硬约束（禁递归 / 必须 `complete_task` / 30 轮 / 10 分钟） | ① 计划即工具（create/update/mark_step…）② 四态 + `[ ][→][✓][!]` 文本标记渲染③ 子任务靠 prompt 注入 + 独立实例实现 memory 隔离 |
| 最该避开的坑 | `LocalConversation` 单文件 181KB；无 DAG/无 fan-in；工具并发默认 1（注释自承 race） | `geminiChat.ts` 78KB、`client.ts` 45KB；循环控制散落在各前端，导致 TUI/headless/A2A 各一份 | 无子 agent 对象模型、无并发、无事件溯源、Memory 硬砍 100 条、全局单例污染 |
| 与我们架构的对应 | L0 契约 + L2 编排 + L5 沙箱 + L7 记录 | L1 循环 + L4 工具调度 + L3 上下文 + L5 策略 | L1 最小循环 + L2 计划编排 + L3 提示词组织 |

### 2.1 一个反直觉但重要的发现

调研中发现两处"传闻 ≠ 代码"，直接影响选型：

1. **OpenHands 已经不是单体 Python 项目**：主仓现在是 TypeScript 的 Agent Canvas（前端 + Electron），Agent 运行时搬到了 `software-agent-sdk`（Python，1,416 stars）。所以"fork OpenHands"这个动作在 2026 年已经不成立，只能"抄它的内核分层"。
2. **OpenManus 上游没有 `add_sub_agent` / `available_agents`**（main 与 2025-03 版本全文检索确认）。网上流传的"Manus 动态挂载子 agent"是社区 fork 的改造。它的多 agent 只是 `PlanningFlow` 里一个 dict + 步骤文本 `[TAG]` 路由。

**这两条合起来的结论：市面上没有一个"开箱即用的 super agent 编排器"可以抄。** 这正是自研的价值点，也是风险点。

---

## 3. 核心结论：不 fork，做"一抄三"

**不做的事**：不 fork 任何一个仓库。理由是三个项目都是 TS/Python，fork 等于把运行时技术栈一起接下，与 Go 目标直接冲突；且两个最大的项目都有"单文件 50KB~181KB"的维护陷阱。

**做的事**：从三个项目里各取一段，重写成 Go 原生内核。

| 抄什么 | 来自 | 落地形态（Go） |
| --- | --- | --- |
| 事件溯源 + 墓碑压缩 + 投影 | OpenHands | `EventStore` 追加写；`Condenser` 只追加 `CondensationEvent`，不删事件；`View` 投影出 LLM messages |
| 子 agent = 普通工具 + 工具作用域 | OpenHands | `spawn_agent` 是个普通 `Tool`；子 agent 可用工具 ⊆ 父 agent |
| `Workspace` 5 方法小接口 | OpenHands | `Exec/Upload/Download/GitDiff/Pause`，本地与容器同构 |
| 单轮 = 一次流式调用（Turn） | Gemini CLI | `Turn.Run()` 返回 `<-chan Event`；多轮编排在 `Loop`，不在 Turn 里 |
| 工具调用七态状态机 | Gemini CLI | `type ToolCall struct{ Status }` + `switch` 穷举，禁止布尔标志组合 |
| 确认总线（correlationId） | Gemini CLI | Go 里直接 `chan Result` + `ctx.Done()`，不需要额外总线 |
| Policy 分层 + 按 tier 定优先级 | Gemini CLI | `Matcher{Name, MCP, Args}` 结构化匹配（**不要抄它的 argsPattern 正则**） |
| subagent 四道硬约束 | Gemini CLI | 禁递归 / 必须 `complete_task` / maxTurns / maxDuration |
| 计划即工具 | OpenManus | `plan` 工具 7 命令 + 四态 + 文本渲染回灌 |
| 子任务 prompt 注入模板 | OpenManus | `PLAN STATUS + YOUR TASK + 只做这一步` 三段式，即 `SpawnSubAgent` 契约 |
| 步内三段防御 | OpenManus | 输出截断 + 重复检测 + 哨兵工具终止 |

---

## 4. 推荐方案（乐观上限）

### 4.1 Go 包结构

```
cmd/harness/            入口：flag + 装配
internal/
  schema/               L0 契约：Event / Message / ToolCall / ToolResult / Usage
  llm/                  L0 网关：Provider 接口 + 重试 + 计费 + fake/scripted
  loop/                 L1 内核：ReAct 循环、Turn、预算、卡死检测
  super/                L2 编排：TaskBoard(DAG) / Orchestrator / Mailbox / Plan 工具
  context/              L3 上下文：Builder（静态段+动态段）、Compressor 链、Retriever
  tools/                L4 工具：Registry、内置工具、MCP 适配
  sandbox/              L5 执行：Runner 接口、Local、Docker
  policy/               L5 决策：Matcher、allow/deny/ask、确认通道
  memory/               L6 记忆：Session(JSONL)、LongTerm(文件+索引)、Trajectory
  event/                L7 记录：Bus、JSONLSink、Replay
  telemetry/            L7 观测：OTel trace / 结构化日志 / 审计
  eval/                 L8 评测：replay 驱动的回归集
```

关键原则：**依赖只能单向往下**（`super → loop → schema`），`event` 与 `schema` 被所有层依赖但不反向依赖。这与 OpenHands 把复杂度堆进 `LocalConversation` 的做法相反。

### 4.2 Super Agent 设计（本文重点）

市面缺的正是这一层，所以自己设计。核心是**三个原语 + 四道硬约束 + 一条隔离纪律**。

**三个编排原语**

| 原语 | 语义 | 类比 |
| --- | --- | --- |
| `spawn_agent{role, task, budget, write_scope}` | 派一个子 agent 干活，同步或异步，只回传结构化结果 | OpenHands `TaskTool` / Gemini CLI subagent |
| `plan{create\|update\|mark_step\|get\|list\|delete}` | 计划是一等数据，主 agent 可自读自写自改 | OpenManus `PlanningTool` |
| `TaskBoard`（DAG，不是树） | 任务有 `blocked_by`、`owner`、`write_scope`；调度器按依赖就绪派发，支持 fan-out / fan-in | **三个项目都没有**，需要自研 |

为什么必须是 DAG 而不是父子树：OpenHands 的 delegation 只有父子树 + `task_id` + `resume`，没有依赖、没有 fan-in 聚合。真实任务（"改 5 个包 + 跑全量测试 + 汇总"）天然是图：5 个包的修改可以并行，测试必须等 5 个都完成。树结构表达不了"等所有子任务完成再继续"。

```mermaid
sequenceDiagram
    participant U as 用户
    participant M as 主 Agent
    participant TB as 任务板 DAG
    participant S as 调度器
    participant A1 as 子 Agent A
    participant A2 as 子 Agent B
    U->>M: 任务
    M->>M: plan create 拆成 A B C
    M->>TB: 登记 3 个任务 含 write_scope 与 blocked_by
    TB-->>M: 就绪任务 A B
    M->>S: spawn A B 并行
    S->>A1: 任务 A 独立 memory 独立事件 subtree
    S->>A2: 任务 B
    A1-->>S: complete_task 结构化结果
    A2-->>S: summary 与 artifacts
    S-->>TB: 标记 A B 完成
    TB-->>M: C 就绪 依赖已满足
    M->>S: spawn C
    S-->>M: 汇总
    M->>U: 最终答复
```

**四道硬约束**（全部来自 Gemini CLI 的实战教训，直接抄）

1. **禁止递归**：子 agent 不能再 spawn 子 agent。否则一次任务能炸出指数级调用，成本不可控。
2. **必须提交结构化结果**：子 agent 必须调用 `complete_task{status, summary, artifacts, open_questions}`，否则记为 `ERROR_NO_COMPLETE_TASK_CALL`。防止"跑了一堆工具但什么也没交"。
3. **双限 + 预算切块**：`maxTurns=30`、`maxDuration=10min`，且 token 预算从父切块下发（子 agent 超支即 abort，不能吃穿父预算）。
4. **权限只减不增**：子 agent 的 `ToolSet ⊆ 父 ToolSet`，`Policy` 只能更严不能更松。

**一条隔离纪律：上下文不共享，结果才共享**

这是整个设计里最容易做错的地方。正确做法是四级：

| 级别 | 做法 | 防的是什么 |
| --- | --- | --- |
| L1 记忆隔离 | 子 agent 新建独立 memory，只拿到 task 文本 + 显式传入的上下文快照 | 子 agent 的工具噪音污染主上下文 |
| L2 结果压缩 | 子 agent 自己先把结果写成 ≤2000 字符的结构化摘要再返回 | 父上下文被长报告撑爆 |
| L3 引用而非内容 | 大产物落盘（`artifacts[]` 是路径），父 agent 需要时再 `read_file` | 大文件内容进不了上下文 |
| L4 事件可追溯 | 完整轨迹留在事件日志（带 `parent_id` / `root_id` / `depth`），父 agent 可按需回查 | 隔离导致失去可观测性 |

**并发与取消（Go 的天然优势）**

- 一个子 agent = 一个 goroutine；`errgroup.WithContext` 管理 fan-out；`sem chan struct{}` 做有界并发（默认 4，可配）。
- 取消级联：父 `ctx` 取消 → 子 `ctx` 取消 → 工具内 `exec.CommandContext` 直接被 kill。**这是 Go 相对 Python/TS 版本最实在的收益**：OpenManus 完全没有并发，Gemini CLI 的 `AbortSignal` 要靠手工透传每一层。
- 事件总线用 `chan Event` + 单写者 goroutine 串行落盘，避免多 agent 并发写乱序。

**写冲突治理**

`write_scope` 在任务登记时声明（glob 前缀），调度器保证同 scope 任务串行；强隔离场景用 `git worktree` 给每个子 agent 一份副本，完成后由父 agent 决定合并。**注意**：OpenHands 代码注释自己承认"并发工具共享 cwd 会 race"，OpenManus 干脆全串行。这块不能抄，必须自己设计。

### 4.3 与"生产级 harness"的差距清单

做完 10 天 Demo 后，距离一个能天天用的 harness 还差：

- 无长任务断点续跑（事件溯源给了基础，但恢复语义要写）
- 无多租户 / 配额 / 计费
- 沙箱只有本地 + Docker，无远端集群调度
- 无 MCP 服务端（只能当客户端）
- 无 IDE / Web UI（先做 CLI + 结构化事件，UI 后置）

---

## 5. 要验证的假设（可证伪）

| # | 假设 | 实验 | 度量 | 阈值 | 决断日 |
| --- | --- | --- | --- | --- | --- |
| H1 | Go 原生最小内核能在一个工作日内跑通"读文件→改文件→跑测试"闭环 | D1–D3 写 `loop` + 4 个内置工具 + scripted provider，跑 20 条手工任务 | 任务成功率 / 内核代码行数 | 成功率 ≥ 80% 且内核 ≤ 3000 行 → 继续 | 11-25 |
| H2 | 事件溯源带来的回放能力，真的能加速调试（而不只是好看） | 对 5 个失败 run 做 replay，统计定位耗时 | 平均定位耗时 vs 纯看日志 | 提速 ≥ 50% → 保留事件溯源；否则降级为普通日志 | 11-27 |
| H3 | super agent（主 + 3 子并行）比单 agent 更快完成任务，且成本可接受 | 同一批 20 个任务，单 agent vs 多 agent 各跑一遍 | 完成率 / 墙钟时间 / token 成本 | 完成率 +10pp 以上且成本 ≤ 2.5× → 采纳 | 12-02 |
| H4 | 上下文压缩在长任务（> 50 轮）上不会显著损伤成功率 | 50 轮以上任务，压缩 vs 不压缩 | 成功率差 / 峰值 token | 成功率下降 ≤ 5pp → 可默认开启 | 12-02 |
| H5 | Docker 沙箱的冷启动开销可接受（否则先用本机进程） | 测量 create→ready 耗时，跑 30 次 | P50 / P95 | P95 ≤ 3s → 默认 Docker；否则本机 + 白名单 | 11-29 |
| H6 | 结构化 `complete_task` 契约能显著降低"子 agent 交付质量方差" | 对比"自由文本返回" vs "结构化返回"的二次返工率 | 返工率 | 降 ≥ 30% → 强制 | 12-02 |

阈值全部是**先验设定**，跑完不许改口——改阈值就等于换假设，要重新登记。

---

## 6. 10 个工作日 Demo 计划（WSL）

### 6.1 环境事实（已实测，2026-11-22）

| 项 | 值 | 影响 |
| --- | --- | --- |
| WSL 发行版 | Ubuntu 22.04.3 LTS，内核 5.15.146.1-WSL2 | — |
| Go | **1.22.0 linux/amd64**，位于 `/usr/local/go/bin`（**不在默认 PATH**） | 每条命令都要 `export PATH=$PATH:/usr/local/go/bin` |
| GOPATH | `/mnt/d/workspace/project/go` | 跨 9p 文件系统，构建偏慢 |
| GOPROXY | `https://mirrors.aliyun.com/goproxy/,direct` | 国内可用 |
| 代码位置 | `/mnt/d/workspace/project/go/src/github.com/zouyilin0911/agent-harness` | 9p 上的 `go build` 比 ext4 慢 2~4 倍 |

**优化建议**（低成本、可逆）：把 `GOCACHE` 放到 WSL 内部
```bash
wsl.exe -e bash -lc '/usr/local/go/bin/go env -w GOCACHE=$HOME/.cache/go-build GOMODCACHE=$HOME/go/pkg/mod'
```
代码仍留在 `/mnt/d`（Windows 侧 IDE 能用），只把缓存搬到 ext4。预计构建提速 30%~50%。

### 6.2 构建与运行（唯一入口）

```bash
# 编译
wsl.exe -e bash -lc 'export PATH=$PATH:/usr/local/go/bin; cd /mnt/d/workspace/project/go/src/github.com/zouyilin0911/agent-harness && go build ./...'

# 测试
wsl.exe -e bash -lc 'export PATH=$PATH:/usr/local/go/bin; cd /mnt/d/workspace/project/go/src/github.com/zouyilin0911/agent-harness && go test ./...'

# 跑 demo（scripted provider，不需要 API key）
wsl.exe -e bash -lc 'export PATH=$PATH:/usr/local/go/bin; cd /mnt/d/workspace/project/go/src/github.com/zouyilin0911/agent-harness && go run ./cmd/harness -fake -task "列出目录并写 hello.txt"'
```

### 6.3 排期

| 天 | 动作 | 产出 | 验收 |
| --- | --- | --- | --- |
| D1 | 契约层定稿：`Event` / `Message` / `ToolCall` / `ToolResult` / `Usage`；事件类型枚举 | `internal/schema` + 一页契约表 | 契约评审通过，字段不再改 |
| D2 | 内核循环 + 事件总线 + JSONL 落盘 + replay | `internal/loop`、`internal/event` | 一次 run 的事件可完整回放 |
| D3 | 工具层 + 沙箱 + 策略白名单 + 结构化截断 | `internal/tools`、`internal/sandbox`、`internal/policy` | **H1 决断点**：20 条手工任务成功率 |
| D4 | 上下文工程：静态段/动态段分离 + 窗口压缩 + 掩码 | `internal/context` | 压缩前后 prompt 差异可解释 |
| D5 | 记忆：session JSONL + 长期文件索引 + 预算截断 | `internal/memory` | 跨 session 能召回 |
| D6–D7 | super agent：TaskBoard(DAG) + `spawn_agent` + `complete_task` + 并发/取消 | `internal/super` | 主 + 3 子并行跑通，取消能级联 |
| D8 | 计划即工具 + 四态渲染 + 挂到 TaskBoard | `internal/super/plan.go` | 主 agent 能自己改计划 |
| D9 | 评测：replay 驱动的回归集 + 指标；**H2/H3/H4 实验** | `internal/eval` | 实验数据出表 |
| D10 | 收口：CLI 体验、文档、技术债登记、决断会 | 一页纸结论 | **12-02 决断会** |

### 6.4 代码状态：暂缓，方案确认后再写

按"先定方案、再写代码"的要求，**本阶段不产出实现代码**。

过程中曾有一个打样草稿（`internal/` 下 7 个包：schema / event / llm / tools / sandbox / memory / context），在 WSL 里 `go build` 与 `go vet` 均通过，但它没有 `loop` / `super` / `cmd`，跑不起来，且契约尚未评审——**已移除**，避免"半成品被误当成定稿"。

结论：D1–D3 的骨架可以在 3 天内重建，成本已知、风险很低。真正的风险不在"能不能写出来"，而在第 10 节那几个需要你拍板的设计分歧。

---

## 7. 失败与退出

| 失败信号 | 判断标准 | 止损动作 |
| --- | --- | --- |
| H1 失败 | D3 时 20 条任务成功率 < 60% | 停：说明 Go 重写成本被低估，改为"Python 内核 + Go 网关"混合 |
| H3 失败 | 多 agent 完成率不升反降 | 降级：只做单 agent + 计划工具，放弃并行编排（省 30% 工作量） |
| 事件溯源成本失控 | D2 后事件 schema 还在频繁改 | 降级：改成"结构化日志 + 只读快照"，放弃 replay |
| 预算超支 | 超过 12 人日 | 停，复盘是"需求没想清"还是"技术选错" |

**影响面隔离**：全部在新仓库，无生产流量、无用户数据、无资金链路。最坏情况 = 12 人日沉没 + 一套可复用的研究文档。

---

## 8. 技术债登记

| 债 | 原因 | 利息 | 到期日 | 偿还触发 |
| --- | --- | --- | --- | --- |
| 沙箱先本机白名单，Docker 后置 | 冷启动验证（H5）未做 | 不可跑不可信代码 | D+30 | H5 通过 |
| 记忆存 SQLite/JSONL，无向量检索 | 先验证结构与回放 | 长期记忆召回率低 | D+45 | 任务跨度 > 1 周 |
| 单机事件存储，无分布式 | 单机够用 | 无法横向扩展 | QPS > 50 | 多用户 |
| prompt 内联在 Go 代码里 | 快速迭代 | 改提示要重新编译 | **D+3** | 必须外置为模板文件 |
| super agent 只有一个调度策略（就绪即派发） | 先跑通 | 无优先级/抢占 | D+30 | 出现长任务阻塞 |
| 无鉴权/多租户 | Demo 阶段 | 不能对外 | 上线前 | 任何外部用户 |

**硬规则**：到期日到了不还，必须在周报里写"继续欠 + 新到期日"，不允许静默漂移。

---

## 9. 如果验证通过：生产化要补的 5 件事

1. **恢复语义**：从任意事件点 resume，而不只是 replay。事件溯源给了地基，但要写 checkpoint + 幂等工具。
2. **评测集与回归门禁**：把 H1–H6 的实验固化成 CI，每次改 prompt / 改循环都跑一遍。
3. **安全与合规**：策略引擎（结构化 matcher）、审计不可关闭、密钥不进上下文（secret 引用而非值）。
4. **多模型路由与降本**：按任务类型路由（便宜模型做摘要、贵模型做推理），prompt cache 命中率作为一等指标。
5. **可观测性**：agent 树的 trace（父 span / 子 span）、token 成本归因到任务。

---

## 10. 需要你拍板的 5 个分歧点（停在这里）

| # | 分歧 | 选项 A | 选项 B | 我的倾向 |
| --- | --- | --- | --- | --- |
| 1 | 要不要真的做 super agent 并行 | 做（H3 验证），复杂度 +40% | 先只做"主 + 串行子 agent"，简单可控 | **A**，但 H3 不达标立刻退回 B |
| 2 | 事件溯源 vs 普通结构化日志 | 事件溯源（可回放、可评测） | JSONL 日志（简单，省 2 天） | **A**，回放是后续所有能力的地基 |
| 3 | 沙箱默认形态 | Docker（干净、慢） | 本机进程 + 白名单（快、脏） | 先 B 后 A，由 H5 决定 |
| 4 | 编排原语做到什么程度 | DAG 任务板（真并行、fan-in） | 只用 plan 工具 + 串行步骤 | **A**，但 DAG 可以在 D8 之后再加 |
| 5 | 是否要做 Web UI | 不做，先 CLI + 事件流 | 做，方便你观察 | **不做**，事件 JSONL + replay 足够观察 |

**下一步（等你确认后才动）**：
- 若同意方向 → 我按 D1 重审契约，然后进入 D2。
- 若想先看别的 → 我可以补一个 LangGraph / Temporal 式 DAG 调度样本（当前三份调研在这块是空白，OpenHands 只有父子树、OpenManus 只有串行计划）。

---

## 附：文档与源码索引

- 三份深度调研（各 460~520 行，含 mermaid、真实代码片段、源码索引）：
  - [OpenHands 架构分析](research/01-openhands.md)
  - [Gemini CLI 架构分析](research/02-gemini-cli.md)
  - [OpenManus 架构分析](research/03-openmanus.md)
- **上游源码本地副本**（`references/`，`--depth 1` 浅克隆，与调研报告的 commit 一致）：

| 目录 | 上游仓库 | commit | 体积 | 说明 |
| --- | --- | --- | --- | --- |
| `references/gemini-cli/` | google-gemini/gemini-cli | `eecccfc` | 135 MB | 重点看 `packages/core/src/{core,scheduler,context,agents,policy}` |
| `references/OpenManus/` | FoundationAgents/OpenManus | `3309bf4` | 2.3 MB | 重点看 `app/agent/`、`app/flow/planning.py`、`app/tool/planning.py` |
| `references/software-agent-sdk/` | OpenHands/software-agent-sdk | `74f198d` | 38 MB | 重点看 `openhands-sdk/openhands/sdk/{event,conversation,agent,context,tool,workspace,subagent}` |

复现脚本：`bash scripts/clone-refs.sh`（本机 git 全局配置把 https 重写成了 ssh，脚本里用 `GIT_CONFIG_GLOBAL=/dev/null` 规避）。
