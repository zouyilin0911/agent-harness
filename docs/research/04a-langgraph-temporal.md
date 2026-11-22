# LangGraph 与 Temporal：可并行 DAG 的调度语义调研

> 基准：`langchain-ai/langgraph` HEAD `c6335a4`（2026-11-20，包版本 `langgraph 1.2.24`，见 `libs/langgraph/pyproject.toml`）；`temporalio/sdk-go` HEAD `2650b5c`（2026-11-20，`internal/version.go` 中 `SDKVersion = "1.51.0"`）。均浅克隆到 `references/`。
> 代码片段全部从上述克隆逐行读出，未改写逻辑（折行/删行处标「节选」）；无法验证的推断标「（未验证）」。抓取日期 2026-11-22。

本文件服务于 [ai-agent-harness-plan-v0.1.md](../ai-agent-harness-plan-v0.1.md) 里 `super/TaskBoard(DAG)` 的选型：三份既有调研（[01](01-openhands.md)/[02](02-gemini-cli.md)/[03](03-openmanus.md)）都没有「并行子 agent + 依赖 + fan-in」的调度层。

## 1. 为什么要 DAG

| 项目 | 子任务组织 | 缺的东西 |
| --- | --- | --- |
| OpenHands | 父子树（`delegate` + `task_id` + resume） | 没有依赖、没有 fan-in、没有并行派发 |
| Gemini CLI | 单循环串行 | 没有子任务对象 |
| OpenManus | `PlanningFlow` 线性步骤数组 | 串行，步骤间无依赖表达 |

共同点：**「下一步做什么」由模型在循环里决定**，而不是交给一个可检查、可持久化的任务图；「全部完成」必须由调度器判定，不能靠 LLM 记忆。

| 维度 | 批处理 DAG（Airflow/Spark） | agent 任务板 |
| --- | --- | --- |
| 图的确定性 | 提交前静态确定 | **运行期动态生长**（跑到一半才发现要再查 3 个文件） |
| 节点时长 | 秒~分钟，方差小 | **LLM 调用，几十秒~几百秒，方差极大** |
| 节点数量 | 成千上万 | 个位数~几十 |
| 失败语义 | 整 task 重跑 | 只重跑一颗节点，且**不能重复花钱** |
| 中断 | 无（审批算特例） | **一等公民**：审批、补信息、改方向 |
| 状态 | 中间结果可丢可重算 | 中间结果丢了就要重新烧 token |
| 并发度来源 | 集群资源 | API 限流 + 上下文预算，通常 3~8 |
| 恢复粒度 | 任务级 | **节点级**，且要跨进程重启 |

由此导出四个必需语义：**（1）状态快照**，任一时刻落盘、重启可续；**（2）就绪判定**，由依赖/版本决定而非执行顺序；**（3）fan-in 聚合**，合并顺序必须确定否则不可重放；**（4）动态加节点**，map 数量跑起来才知道。

## 2. LangGraph

### 2.1 StateGraph：节点 / 边 / 条件边，reducer 即 fan-in

`StateGraph` 是 builder（声明期），必须 `.compile()` 才能执行（`libs/langgraph/langgraph/graph/state.py:140-145`）。核心签名：**节点是 `State -> Partial<State>`，reducer 是 `(Value, Value) -> Value`**（`state.py:132-138`）——节点只写自己那部分，合并交给 reducer，这就是 fan-in 的全部秘密。

```python
# references/langgraph/libs/langgraph/langgraph/graph/state.py:168-196（节选）
def reducer(a: list, b: int | None) -> list:
    if b is not None:
        return a + [b]
    return a

class State(TypedDict):
    x: Annotated[list, reducer]      # 该字段每次更新都过 reducer 合并

graph = StateGraph(state_schema=State, context_schema=Context)

def node(state: State, runtime: Runtime[Context]) -> dict:
    r = runtime.context.get("r", 1.0)
    return {"x": state["x"][-1] * r * (1 - state["x"][-1])}   # 只返回增量

graph.add_node("A", node)
graph.set_entry_point("A")
graph.set_finish_point("A")
compiled = graph.compile()
```

条件边的 `path` 返回类型是 `Hashable | Sequence[Hashable]`（`state.py:982-988`）：**返回多个目标时同一 superstep 内并行执行**，这是除 `Send` 外第二条扇出途径。

### 2.2 Pregel 式 superstep（BSP）：一步内并行、步间同步

核心机制。`Pregel` 类文档字符串原文（`libs/langgraph/langgraph/pregel/main.py:456-490`）：

```text
- **Plan**: Determine which **actors** to execute in this step. ... in subsequent
    steps, select the **actors** that subscribe to channels updated in the previous step.
- **Execution**: Execute all selected **actors** in parallel,
    until all complete, or one fails, or a timeout is reached. During this
    phase, channel updates are invisible to actors until the next step.
- **Update**: Update the channels with the values written by the **actors** in this step.
```

即：**一步内并行，步间同步，通道在步内只读**。主循环（`main.py:3074-3105`，节选）：

```python
# Channel updates from step N are only visible in step N+1; channels are
# immutable for the duration of the step, applied only at step transition.
while loop.tick():                       # Plan：选本步任务，检查中断点
    for _ in runner.tick(                # Execution：并行跑，边跑边 yield 流
        [t for t in loop.tasks.values() if not t.writes],
        timeout=self.step_timeout,       # 整步超时，不是单节点超时
        schedule_task=loop.accept_push,
    ):
        yield from _output(...)
    loop.after_tick()                    # Update：apply_writes + 落 checkpoint
    if durability_ == "sync":
        loop._put_checkpoint_fut.result()
```

`tick()` 骨架（`pregel/_loop.py:670-712`）：`step > stop` 置 `out_of_steps`；`prepare_next_tasks` 后无任务即 `done`；重放上一步未落盘的写入；`interrupt_before` 命中抛 `GraphInterrupt`。步上限 `self.stop = self.step + self.config["recursion_limit"] + 1`（`_loop.py:1936`），本版本默认 **10007**（`_internal/_config.py:42-44`）。

```mermaid
sequenceDiagram
    participant L as Pregel Loop
    participant A as Node A (10s)
    participant B as Node B (300s)
    participant CP as Checkpointer

    Note over L: superstep N / Plan：读 channel_versions + versions_seen，选出 A、B
    par Execution（并行，通道只读）
        L->>A: 调度 A
        A-->>L: writes [(state, a)]
    and
        L->>B: 调度 B（长尾）
        B-->>L: writes [(state, b)]
    end
    Note over L: 屏障：必须等最慢的 B；然后 Update：apply_writes 按 task path 排序合并
    L->>CP: put(checkpoint, channel_versions, versions_seen)
    Note over L: superstep N+1：C 的 versions_seen 已落后 → 选中 C
```

### 2.3 channel + reducer + versions_seen

state 不是一个大 dict，而是一堆 channel（`channels/base.py` 的 `BaseChannel`）：`LastValue`（最后写入胜出）、`Topic`（累加，`Send` 的队列就是 `TASKS` Topic）、`BinaryOperatorAggregate`（二元运算符折叠，`channels/binop.py`）。所以 **reducer 在实现层只是 channel 的 `update(values)` 方法**，返回 `True` 表示有变化并推进版本号——对 Go 移植很关键。

「下一步跑谁」不靠队列，靠版本比较。checkpoint 两张表（`libs/checkpoint/langgraph/checkpoint/base/__init__.py:93-124`）：

```python
class Checkpoint(TypedDict):
    """State snapshot at a given point in time."""
    v: int
    id: str
    ts: str
    channel_values: dict[str, Any]
    channel_versions: ChannelVersions
    versions_seen: dict[str, ChannelVersions]   # node ID -> (channel -> version seen)
    updated_channels: list[str] | None
```

`versions_seen` 文档原文：`Used to determine which nodes to execute next`（同文件 116-121 行）。触发条件 = **节点订阅的某 channel 当前版本 > 它上次看到的版本**。`prepare_next_tasks` 的返回值是 `the union of all PUSH tasks (Sends) and PULL tasks (nodes triggered by edges)`（`pregel/_algo.py:432-437`）——「运行期加节点」因此变成 push 任务，不改图结构。

### 2.4 fan-in：apply_writes

`pregel/_algo.py:235-346`，三件事决定正确性（节选、折行）：

```python
    # 按 task path 排序 → 应用顺序确定
    tasks = sorted(tasks, key=lambda t: writes_sort_key(task_path_str(t.path)))
    # Consume 被读过的 channel → 推进 channel_versions
    for chan in {chan for task in tasks for chan in task.triggers
                 if chan not in RESERVED and chan in channels}:
        if channels[chan].consume() and next_version is not None:
            checkpoint["channel_versions"][chan] = next_version
    # 按 channel 分组后一次性 update → 交给 reducer 折叠
    for chan, vals in pending_writes_by_channel.items():
        if chan in channels:
            if channels[chan].update(vals) and next_version is not None:
                checkpoint["channel_versions"][chan] = next_version
```

### 2.5 Send：运行期 fan-out（map-reduce）

`Send` = 「条件边里动态指定目标节点 + 该节点私有输入」，官方文档直接定位成 map-reduce（`types.py:748-792`）：

```python
# references/langgraph/libs/langgraph/langgraph/types.py:776-791
class OverallState(TypedDict):
    subjects: list[str]
    jokes: Annotated[list[str], operator.add]

def continue_to_jokes(state: OverallState):
    return [Send("generate_joke", {"subject": s}) for s in state["subjects"]]

builder = StateGraph(OverallState)
builder.add_node("generate_joke", lambda state: {"jokes": [f"Joke about {state['subject']}"]})
builder.add_conditional_edges(START, continue_to_jokes)
builder.add_edge("generate_joke", END)
builder.compile().invoke({"subjects": ["cats", "dogs"]})
# {'subjects': ['cats', 'dogs'], 'jokes': ['Joke about cats', 'Joke about dogs']}
```

机制上 `Send` 写进 `TASKS` Topic，下一 superstep 由 `prepare_next_tasks` 变成 PUSH 任务（`_algo.py:443-460`）。**关键：`arg` 是节点私有输入、不等同全局 state**——同一节点可被 N 份不同输入并行跑，输出经 reducer 收进全局 state；每个 Send 还能单独带 `timeout`（`types.py:764-766`）。

### 2.6 checkpointer 与 interrupt

落盘粒度就是 superstep（`_loop.py:1308-1311` 注释：`_put_checkpoint is called once per superstep`）。是否每步真写盘由 `durability` 控制（`types.py:99`：`Literal["sync","async","exit"]`，门在 `_loop.py:1336-1339`）：`sync` 每步同步落盘最慢；`async` 默认后台写、崩溃可能丢最后一步；`exit` **只在结束时写**，不适合 HITL。恢复按 `thread_id` 取最近 `CheckpointTuple`（含 `pending_writes`），把挂起写入重放给已完成节点（`tick()` 的 `_reapply_writes_to_succeeded_nodes`），再从断点续跑——**没有魔法，就是「快照 + 尾部写入重放」**。

`interrupt()` 从节点内部抛可恢复异常，恢复用 `Command(resume=...)`，并**从节点开头重新执行该节点全部逻辑**（`types.py:916-935`：`The graph resumes from the start of the node, re-executing all logic`）：

```python
# references/langgraph/libs/langgraph/langgraph/types.py:950-993（节选）
def node(state: State):
    answer = interrupt("what is your age?")   # 第一次调用即抛 GraphInterrupt
    return {"human_value": answer}

checkpointer = InMemorySaver()               # interrupt 必须配 checkpointer
graph = builder.compile(checkpointer=checkpointer)
config = {"configurable": {"thread_id": uuid.uuid4()}}
graph.stream({"foo": "abc"}, config)
# > {'__interrupt__': (Interrupt(value='what is your age?', id='...'),)}
graph.stream(Command(resume="some input from a human!!!"), config)
```

**「从头重跑」是必须记住的坑**：interrupt 之前的副作用（已发出的 HTTP 请求）会再执行一次。LangGraph 的答案是「副作用放进 `@task`」，其输入输出进 checkpoint、resume 时返回缓存值（`func/__init__.py:144-169`）；`@task` 返回 future，攒一批再 `f.result()` 就得到无显式依赖声明的并行（`func/__init__.py:179-193`）。

### 2.7 subgraph 与 Command

**subgraph**：`StateNode` 类型包含 `Runnable`（`graph/_node.py:76-87`），而编译后的图本身是 `Runnable`——**编译好的图可直接当另一个图的节点**，运行时用独立 `checkpoint_ns` 隔离，`get_subgraphs(recurse=True)` 递归枚举（`pregel/main.py:908`）。意义：子任务板 = 子图，父子共享 checkpoint 存储、各自 namespace。

**Command** 一次返回同时改状态 + 改路由（`types.py:865-868`）：

```python
    graph: str | None = None          # None=当前图，Command.PARENT=最近的父图
    update: Any | None = None         # 本步要写的 state
    resume: dict[str, Any] | Any | None = None
    goto: Send | Sequence[Send | N] | N = ()   # 下一跳：节点名 / Send / 序列
```

`goto` 带 `Send` = 动态加节点并立刻调度；`graph=Command.PARENT` 跨层跳父图。**这是运行期改任务图的官方姿势**：不改 `StateGraph` 结构，只在节点返回值里 push 新任务。

## 3. Temporal

### 3.1 durable execution 的本质：事件历史 + 确定性重放

workflow 代码看起来是普通阻塞代码（`internal/workflow.go` 文档里就是 `workflow.ExecuteActivity(ctx, ...).Get(ctx, &r)` 这种写法，这一行会「阻塞」几百秒）：进程重启后它「从上次位置继续」，但实现不是保存调用栈，而是——**server 保存完整命令/事件历史（event history），worker 拿到 workflow task 后把代码从头重跑，遇到 history 里已记录的 activity 完成事件就直接返回结果、不再真调一次。**

SDK 侧是一个事件循环（`internal/internal_task_handlers.go:1085-1130`，节选）：

```go
	var replayOutbox []outboxEntry
	var replayCommands []*commandpb.Command
ProcessEvents:
	for {
		nextTask, err := reorderedHistory.nextTask()
		if err != nil {
			return nil, err
		}
		reorderedEvents := nextTask.events
		markers := nextTask.markers
		...
	}
```

「是否重放」只看事件 ID（`internal_task_handlers.go:282-284`）：

```go
func (eh *history) IsReplayEvent(event *historypb.HistoryEvent) bool {
	return event.GetEventId() <= eh.workflowTask.task.GetPreviousStartedEventId() || isCommandEvent(event.GetEventType())
}
```

重放时 SDK 把生成的命令与 history 里记录的命令逐个比对，不一致即 non-determinism 失败——这是「确定性」的执行期强制。命令本身是状态机（`internal_command_state_machine.go:17-45`：`commandState`/`commandType`/`getCommand()`/`handleCompletionEvent()`）。

### 3.2 workflow / activity 分层

| 层 | 能做 | 不能做 | 原因 |
| --- | --- | --- | --- |
| workflow | 编排、等待、分支、计时、调 activity | 网络请求、`time.Now()`、`go`/`chan`/`select`、`range map` | 会被重放，必须确定性 |
| activity | 真正的 IO：LLM、HTTP、文件 | 调用 workflow API | 只在非重放时执行（语义至少一次） |

配置面就是 `ActivityOptions`（`internal/activity.go:110-198`，节选）：

```go
	ActivityOptions struct {
		ScheduleToCloseTimeout time.Duration   // 含所有重试的总预算
		ScheduleToStartTimeout time.Duration   // 排队上限（不可重试）
		StartToCloseTimeout    time.Duration   // 单次尝试上限
		HeartbeatTimeout       time.Duration   // 活性检测
		ActivityID             string          // 业务主键（幂等用）
		RetryPolicy            *RetryPolicy
		// server 默认：InitialInterval 1s、BackoffCoefficient 2.0、
		// MaximumInterval 100x initial、MaximumAttempts 0（无限）
	}
```

`workflow.ExecuteActivity(ctx, a.Activity1)` **立刻返回 Future**（`workflow/workflow.go:299`）；攒一批 future 再逐个 `Get`，就是 workflow 层的 fan-out / fan-in。

### 3.3 确定性约束清单

`workflow/doc.go:75-93` 是一份可直接当检查表的清单：

```text
The requirements are that:
  - Execution must be deterministic
  - Execution must be idempotent
  - Should interact with time only through the functions provided by the
    Temporal client library (i.e. [workflow.Now](), [workflow.Sleep]())
  - Should not create and interact with goroutines directly, it should instead
    use the functions provided by the Temporal client library. (i.e.
    [workflow.Go]() instead of go, [workflow.Channel] instead of chan,
    [workflow.Selector] instead of select)
  - Should not iterate over maps using range as order of map iteration is randomized
```

workflow 内部的「并发」是协程级协作调度，**同一时刻只有一个协程在跑**（`workflow/deterministic_wrappers.go:146-147`）。调度器（`internal/internal_workflow.go:81-105`，节选）：

```go
	dispatcher interface {
		// ExecuteUntilAllBlocked executes coroutines one by one in deterministic order
		// until all of them are completed or blocked on Channel or Selector or timeout is reached.
		ExecuteUntilAllBlocked(deadlockDetectionTimeout time.Duration) (err error)
	}
	// Code of a workflow must be deterministic. It must use workflow.Channel,
	// workflow.Selector, and workflow.Go instead of native channels, select and go.
```

`deadlockDetectionTimeout`：协程全阻塞且无待处理事件即判死锁——「单线程 + 协作调度」的代价，也是确定性的来源。

### 3.4 signal / query / update，child workflow，continue-as-new

- **signal**：外部发事件进来，`workflow.GetSignalChannel(ctx, name)` 收（`workflow/workflow.go:458-461`），配 `Selector` 多路等待。
- **query**：只读查询、不推进 workflow（`workflow.go:695` 的 `SetQueryHandler`）。
- **update**：带返回值的 signal（`workflow.go:710` 的 `SetUpdateHandler`）；HITL 的「批准并拿到确认」应该用 update。

```go
// workflow/workflow.go:458 + deterministic_wrappers.go:127/148
ch := workflow.GetSignalChannel(ctx, "approve")
sel := workflow.NewSelector(ctx)
var answer string
sel.AddReceive(ch, func(c workflow.ReceiveChannel, more bool) { c.Receive(ctx, &answer) })
sel.Select(ctx)   // 阻塞到有人发 signal，期间 workflow 可停几天，不占进程
```

**这是 Temporal 相对 LangGraph 的最大优势**：等待不占进程；LangGraph 的 interrupt 需要有个服务在 resume 时把图重新拉起来。

子 workflow 有独立 run/history/重试（`workflow/workflow.go:351-376`），并行多个 = 循环发 future 再一起 `Get`，**这就是 Temporal 版 fan-out/fan-in**，聚合成父 workflow 里的普通变量（单协程，无数据竞争）。history 会无限增长而每个 workflow task 都要传输它，所以长跑必须续命（`workflow.go:941-953`）：

```go
ctx := WithChildOptions(ctx, ChildWorkflowOptions{WorkflowExecutionTimeout: 10 * time.Minute})
fut := workflow.ExecuteChildWorkflow(ctx, SomeChildWorkflow, input)
err := fut.Get(ctx, &childResult)                    // 失败为 *ChildWorkflowExecutionError
return workflow.NewContinueAsNewError(ctx, MyWorkflow, nextInput)  // 同 ID 起新 run，history 清零
```

配 `GetLastCompletionResult`/`HasLastCompletionResult`（`workflow.go:809-831`）把上轮结论带进新 run。**代价**：跨 continue-as-new 的未完成子任务要自己序列化进参数，SDK 不管。

### 3.5 重试与超时语义

`RetryPolicy`（`internal/client.go:1403-1427`，节选）：

```go
	RetryPolicy struct {
		InitialInterval        time.Duration // 0 → 1s
		BackoffCoefficient     float64       // 默认 2.0
		MaximumInterval        time.Duration // 默认 100x initial
		MaximumAttempts        int32         // 0 → 无限，靠 ScheduleToCloseTimeout 兜底
		NonRetryableErrorTypes []string      // 命中即不重试
	}
```

三个超时的分工最值得抄：`ScheduleToClose` = **总预算**（含重试），`StartToClose` = **单次上限**，`Heartbeat` = **活性检测**（文档明确说 server 不直接检测 worker 崩溃、只靠心跳超时，`internal/activity.go:133-139`）。对 LLM 调用：`StartToClose=300s`、`ScheduleToClose=900s`（含 2 次重试）、`Heartbeat` 让流式输出期间保活。

### 3.6 sdk-go 的 API 形态

| 能力 | 形态 | 备注 |
| --- | --- | --- |
| 发起调用 | `ExecuteActivity(ctx, fn, args...)` → `Future` | 立即返回 |
| 等结果 / 并行 | `fut.Get(ctx, &out)`；先全发 future 再逐个 `Get` | 阻塞协程、让出调度，确定性无 race |
| 等条件 / 多路 | `Await(ctx, cond)`；`NewSelector` + `AddReceive` | 代替 `select` |
| 定时 / 非确定值 | `NewTimer`、`Sleep`（**不是** `time.Sleep`）；`SideEffect` | 定时走 server 计时器；SideEffect 只执行一次、结果进 history |

## 4. 对 agent 编排的适配度

### 4.1 LangGraph 的 BSP 适不适合长任务

**适合「结构性 fan-in」，不适合「时长方差大的并行」。** 量化：A(10s)→B(300s)，C(200s)→D(5s) 且 C 独立。BSP：step1={A,C}=200s，step2={B,D}=300s，合计 **500s**；就绪集：关键路径 A→B = **310s**，BSP 多花 61%——因为 BSP 把「D 早就能跑」推迟到「C 那一步全部结束」，而 agent 节点时长方差是数量级的，屏障浪费随方差放大。

BSP 换来两个不可替代的好处：**每步一个确定快照点**（恢复语义就是「回到第 N 步」）、**fan-in 天然正确**（合并只发生在步边界，读不到半成品）。LangGraph 的两个缓解：`step_timeout`（`pregel/main.py:733`，整步超时防拖死）与 `Send`（宽度由运行期决定）。**隐患是写放大**：`durability="sync"` 时每步落完整 checkpoint，8 个并行 LLM 调用各产 10KB → 一步 80KB+。

### 4.2 Temporal 的确定性约束对 LLM 调用的影响

**LLM 调用必须包在 activity 里，没有第二条路。** workflow 可能重放几十次，直接在 workflow 里发 HTTP 就是「每次重放都重新调一次 LLM」：费用与时延不可接受，且模型输出不同会直接触发 non-determinism。包进 activity 后结果进 history，重放直接返回、不执行 activity 体。

三个次生问题：**（1）activity 至少一次**——worker 崩在半路 server 会重试，同一请求可能发两次，必须幂等（用 `RunID+TaskID+Attempt` 当幂等键、查结果缓存；`ActivityInfo.ActivityID` 是现成主键）。**（2）history 膨胀**——每次 LLM 调用 2~4 个事件且 payload 全进 history，跑 200 次工具调用能到几 MB，每个 workflow task 都要传（continue-as-new 为此存在）。**（3）部署重**——要么上 server，要么自己实现等价的，后者更难。

### 4.3 两者各自代价

一句话：**LangGraph 便宜在起得快**（一个 Python 进程 + sqlite 就能跑，图可视化、`stream()` 逐事件好调），**贵在进程得活着**（小时级任务靠 checkpointer 续，不是天生）**与写放大**（每步一次 checkpoint，durability 三档自己权衡）。**Temporal 便宜在长任务与人审天生**（不占进程、可停几天、事件溯源强一致），**贵在要运维 server、整段代码守确定性纪律、history 大小要自己控制**（continue-as-new + 大 payload 外置）。

## 5. 对比表

| 维度 | LangGraph (Pregel/BSP) | Temporal (durable execution) | 对 DAG 任务板 |
| --- | --- | --- | --- |
| **并发模型** | superstep 内真并行，步间全屏障 | 协程级协作调度，同一时刻只跑一个协程；真并行靠多 activity/child workflow | LangGraph 更贴「并行子 agent」 |
| **依赖表达** | 边 + 条件边 + `versions_seen` 版本比较（数据驱动、隐式） | 代码顺序 + `Await`/Selector（控制流驱动、显式） | 任务板要声明式依赖 → LangGraph |
| **fan-in 聚合** | channel + reducer，步边界合并，顺序确定 | 父 workflow 普通变量/future `Get`，天然串行无竞争 | reducer 可直接照搬 |
| **状态持久化** | 每 superstep 一个 checkpoint（三档 durability） | 每 workflow task 一批事件，完整 history | 前者=节点级恢复，后者=精确重放 |
| **恢复粒度** | superstep / 节点（`pending_writes` 重放） | workflow task（可能一批 activity） | 要节点级 → LangGraph 更细 |
| **人机中断** | `interrupt()` + `Command(resume)`，**节点从头重跑** | signal/update，原地等待，不重跑 | Temporal 语义更干净 |
| **动态图** | 一等公民：`Send` / `Command(goto)` push 任务 | 不能改图，只能 `ExecuteChildWorkflow` | 必须支持 → LangGraph 胜 |
| **重试语义** | 节点级 `RetryPolicy`（`types.py:428-447`：initial 0.5s、backoff 2.0、max 128s、3 次、jitter） | activity 级 + 三种超时 + 心跳 + 不可重试错误 | Temporal 更完备 |
| **可观测** | `stream()` 逐事件（values/updates/messages/checkpoints/tasks/debug） | Web UI + history + search attributes + 指标 | 前者对 agent UI 更友好 |
| **Go 可用性** | 无官方 Go 版（克隆内只有 `sdk-py`/`sdk-js`） | **原生 Go SDK**，主推语言之一 | 对 Go 项目决定性 |

## 6. 能移植到 Go 的 5 个语义

### 6.1 superstep 屏障 + 每步快照

`sync.WaitGroup` 做屏障，「本步只读快照」保证步内不可见性（下列 Go 代码是**设计草案，非任何框架源码**）：

```go
// 设计草案：plan → 并行执行 → barrier → 合并 → 快照
func (g *Graph) RunSuperstep(ctx context.Context, step int) error {
	tasks := g.plan(step)                 // 读 versions_seen，选出本步要跑的节点
	snap := g.readOnlySnapshot()          // 步内所有节点读同一份只读快照
	results := make([]StepResult, len(tasks))

	var wg sync.WaitGroup
	for i, t := range tasks {
		wg.Add(1)
		go func(i int, t *Task) {
			defer wg.Done()
			out, err := g.exec(ctx, t, snap) // 节点只产出 update，不写全局 state
			results[i] = StepResult{TaskID: t.ID, Writes: out, Err: err}
		}(i, t)
	}
	wg.Wait()                             // ← 屏障：等最慢的节点

	if err := firstErr(results); err != nil {
		return err
	}
	if err := g.applyWrites(results); err != nil { // 按 taskID 排序后逐 channel 折叠
		return err
	}
	return g.snapshot(step)
}
```

要点：`results` 按**下标**写而非 append（免锁）；排序放到 `applyWrites` 里，保证合并顺序与调度顺序无关（下述为**设计草案，非框架源码**）。

### 6.2 reducer：`func(old, new T) T`

不要学 Python 的 `Annotated[T, reducer]`（Go 无运行时注解），直接做成 channel 字段：`type Channel[T any] struct { value T; reducer func(old, new T) T; version int64 }`，`Update(vals []T) bool` 里循环折叠、有写入则 `version++`。常用 reducer 各一行：`AppendSlice`、`LastWrite`。注意 Go 泛型做不了「异构 channel 列表」，实际通常是 `map[string]Channel` 的接口版（`Update([]any) (bool, error)`）+ 少量类型断言。

### 6.3 checkpoint：事件日志 + 幂等重放（**不要**全量确定性重放）

Temporal 的重放要求「代码 + 输入 → 相同命令序列」，LLM 做不到（非确定、还会被限流）。可移植的是它的一半：**只追加事件日志 + 快照 + 按 `Seq` 幂等应用**。三条纪律：事件 `{Seq, Kind, TaskID, Attempt, Payload}` 由写入方单调分配 `Seq`，恢复时跳过 `Seq <= lastAppliedSeq` 的重复投递；「执行」与「记账」分离（执行成功但事件未落盘 → 重启会重跑，所以节点必须幂等或带幂等键）；快照只是优化，事件少时直接全量重放。

### 6.4 就绪集调度（依赖计数）

入度计数表达依赖，fan-in = 「所有前驱完成自动减到 0」。**关键约定：只有调度器主循环能改图**——所有 goroutine 只往 `done` channel 发事件，图变更（加节点、改依赖、取消）全在主循环串行处理。这样既无锁，也不会「边遍历边改 map」。这条规则等价于 Temporal 的「单协程」，但只约束调度器、不约束任务体。循环骨架：`readySet()` → 派发并标 in-flight → `select` 收 `done` → `record(ev)` → `decIndegree(successors)` → 无 ready 且无 in-flight 时结束（用 status 区分「全完成」与「死锁/环」）。

### 6.5 中断原语

对齐 LangGraph：`Interrupted{TaskID, Ask}` 作为控制流（不是错误）；任务状态置 `paused` 并写快照，进程可退出；resume 时按 `TaskID` 取回 resume 值**带值从头重跑节点**。因此 LLM 结果必须先 `record` 再判断是否中断——这正是 LangGraph 要求「副作用包 `@task`」的原因。

### 6.6 不该移植的

| 不该移植 | 原因 |
| --- | --- |
| Temporal **全量确定性重放** | LLM 输出不确定，重放必分歧；强行做只能把每次结果记进 history，那就退化成事件日志了 |
| Temporal **单协程确定性调度器 + server/worker/task queue 分层** | 前者只需约束调度器主循环（6.4）；后者让个人项目自己运维分布式系统，要语义不要部署形态 |
| LangGraph **`recursion_limit` 当唯一终止条件** | 10007 步是防死循环，不是业务终止；任务板应有显式 `done/failed/blocked` 状态机 |
| Python 式「注解/静态断点」写法 | Go 无运行时注解，用 `Channel[T].reducer` 字段；`interrupt_before/after` 这类静态断点表达不了「针对某个任务审批」，任务级 `paused` + resume 值更精确 |

## 7. 结论

### 7.1 建议：就绪集为主，superstep 降级为局部聚合屏障

**用「就绪集调度」作为主调度器；只在 fan-in 节点上按需插入局部屏障（`JoinPolicy: All`）。**

1. **任务板的核心诉求是「依赖」不是「阶段」**。就绪集（indegree==0）直接编码依赖；superstep 的「步」是假想分层，且动态加节点会让分层立刻失效（新节点插哪层？）。
2. **时长方差大**：4.1 的例子 BSP 多花 61%，agent 场景方差更大。
3. **恢复与可观测**：就绪集天然「一个任务完成记一条事件」，恢复时精确知道谁没跑完；「任务 3 完成、4 在跑、5 被 4 阻塞」也是用户能懂的 UI 状态。
4. **中断不阻塞全板**：一个任务 `paused` 时其它分支继续推进；superstep 里一个节点 interrupt 则整步停摆。

### 7.2 判据表（何时两者结合）

| 条件 | 选择 |
| --- | --- |
| 节点 ≤ 8 且同层方差 < 2x | superstep 更简单，一个 `WaitGroup` + 天然对齐的快照点 |
| 方差 > 3x，或明显长尾 LLM 调用 | 就绪集，别让快节点等慢节点 |
| 运行期要加节点 | 就绪集：加节点 = 入度+1 插队，不破坏已有分层 |
| fan-in 需读「全部前驱的一致快照」 | 只在该节点前插局部屏障（等前驱 `Seq` 到齐），不要全局每步屏障 |
| 要整批一起回滚/整批重试 | superstep 更自然（步边界=事务边界） |

### 7.3 就绪集调度的形状

```mermaid
flowchart TD
    A["T1 脚手架 ✅"] --> C["T3 包A 改造"]
    A --> D["T4 包B 改造"]
    B["T2 鉴权 ✅"] --> D
    C --> E["T5 跑全量测试<br/>JoinPolicy=All"]
    D --> E
    E --> F["T6 汇总"]
    F --> G["T7 人审 paused"]
    G -.->|resume 值回填| F

    subgraph sched["调度器主循环（单 goroutine）"]
        S1["readySet()"] --> S2["派发 → in-flight"]
        S2 --> S3["收 done → record(ev)"]
        S3 --> S4["decIndegree(successors)"]
        S4 --> S5{"ready 非空 或 in-flight>0?"}
        S5 -->|是| S1
        S5 -->|否| S6["结束 / 标 blocked"]
    end
```

T7 中断时，调度器继续推进其它分支（`paused` 不占 in-flight 额度，人审回填后重新进就绪集）。

### 7.4 最小落地清单（对齐 plan 的 D6–D7）

1. `internal/super/taskboard`：`Task{ID, BlockedBy, Owner, WriteScope, Status, Attempt}`、`readySet()`、`decIndegree()`。
2. `internal/super/sched`：单 goroutine 主循环 + `done` channel + `context` 取消传播（取消要级联到 goroutine 与子任务）。
3. `internal/super/state`：`Channel[T]` + reducer + `versions_seen`；`internal/super/journal`：只追加事件日志 + 快照 + `Recover()` 幂等重放，**这是「可恢复」的唯一来源**。
4. `internal/super/hitl`：`paused` 状态 + resume 值表，按 `TaskID` 取回放值重跑节点；幂等键 `RunID + TaskID + Attempt`，重试前查结果缓存（对应 activity 至少一次）。

**忠告**：不要一开始就做通用工作流引擎。Temporal 用十年才把 history/版本演进/心跳打磨稳；本项目只需要它语义里的三件事——**事件日志、节点级重试、长时挂起**，其余（server、task queue、确定性重放）全部丢掉。
