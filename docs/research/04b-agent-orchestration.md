# 04b · 主流 Agent 编排框架的并行 / 依赖 / 汇总语义
> 目标：为 Go 自研 Harness 的 **super agent DAG 任务板**（并行子 agent + 依赖 + fan-in 汇总）确定"可移植的语义"。
> 已读过 01 OpenHands（父子树）、02 Gemini CLI（subagent 禁递归、必须 complete_task）、03 OpenManus（串行 PlanningFlow）。
> 本文不写功能清单，只回答一个问题：**"并行 + 依赖 + 汇总"在这些框架里究竟对应哪种数据结构、哪一次控制流？换成 Go 的 goroutine/DAG 能否等价表达？**

## 0. 结论摘要
1. **真正把"图"当编排原语**的只有三家：AutoGen `GraphFlow`（DiGraph + activation all/any）、Google ADK 2.x `Workflow`（Edge/route/JoinNode）、CrewAI `Flow`（事件触发 + or_/and_）。其余框架的"并行"都是**批并行 + 屏障**，不是依赖图。
2. **fan-in 有两种流派**：①"共享 transcript + 计数屏障"（AutoGen GroupChat / GraphFlow）；②"按前驱命名的结构化输出"（ADK `JoinNode` → `dict[前驱名]输出`）。**②才是 DAG 需要的语义**，①在并发下串扰且 token 线性膨胀。
3. **Magentic-One 的 ledger 不是 DAG 的反例，而是 DAG 的运行时补丁**：facts/plan/progress 三层账本 = 把计划从对话历史里提出来，变成可序列化、可重规划的对象。Go 任务板应当有 `Ledger`，但**只允许 controller 改图**。
4. **handoff ≠ spawn**：OpenAI Agents SDK 把目标 agent 编译成 `transfer_to_<name>` 工具，runner 只把 `_current_agent` 换掉（同一 run、同一上下文、串行）。它表达"谁接着说"，不是"并行开一个工作单元"。
5. **上下文隔离最差的是 ADK `ParallelAgent`**（作者自己在 docstring 里承认 session state 共享、后写覆盖），最好的是 Anthropic orchestrator-worker（子 agent 独立 context window，只回传压缩后的 findings）。
6. **失败语义几乎都是"一个节点抛错 → 整队终止"**（AutoGen manager、CrewAI futures.flush）。只有 ADK Workflow 有节点级 `RetryConfig` + `NodeStatus.FAILED/CANCELLED`，Anthropic 明确用 checkpoint/resume 而非重跑。
7. Go 侧建议：**BSP 屏障调度 + 边上一等公民的 join 语义 + 结构化 Artifact 通道 + 节点级 RetryPolicy + 可选 ledger 重规划**，五件套足够，不需要 actor runtime。

## 1. 方法与材料
全部结论来自**本地浅克隆的一手代码**与一篇公开工程博客；未逐行核对处直接标 `未验证`。

| 框架 | 仓库 | 浅克隆 commit | 版本（代码内） | 日期 |
|---|---|---|---|---|
| AutoGen | `microsoft/autogen` | `8390985108cb1e3881f5f7297765758d8ad2540c` | `autogen-core`/`autogen-agentchat` 0.7.5 | 2026-11-12 |
| CrewAI | `crewAIInc/crewAI` | `56c26a7fb3ece62c64de52e8b4228d15c9c81492` | `crewai` 1.15.44 | 2026-11-20 |
| Google ADK | `google/adk-python` | `2b90353cd2f1ee0a8a52262a7843333b6f7d2c8d` | `google-adk` 2.15.0 | 2026-11-20 |
| OpenAI Agents SDK | `openai/openai-agents-python` | `6c4e4a29cd08eef454db6980d74da6afc8939d24` | `openai-agents` 0.25.0 | 2026-11-20 |
| Anthropic | 工程博客（无源码） | — | — | 2025-06-13 |

克隆前必须 `export GIT_CONFIG_GLOBAL=/dev/null`（本机 git 把 https 重写成 ssh），再 `git clone --depth 1`。下文路径均相对工作目录 `D:\workspace\project\go\src\github.com\zouyilin0911\ai_agent`。

## 2. AutoGen v0.4+（actor 层 + 团队层 + GraphFlow + Magentic ledger）
### 2.1 编排原语：两层，别混为一谈
**下层 actor runtime**（`autogen-core`）：`RoutedAgent` + `@message_handler` 按**消息类型**路由（`match=` 可做同类型二级路由，同名 handler 按字母序取首个匹配）；两种投递——`send_message`（点对点 RPC，可等返回值）与 `publish_message`（投到 `TopicId` 广播），订阅用 `TypeSubscription`/`DefaultSubscription`。`SingleThreadedAgentRuntime` 是"单 asyncio 队列 + 每条消息一个 task"，注释明说只适合开发/单机。

**上层团队层**（`autogen-agentchat`）：`BaseGroupChat` + `BaseGroupChatManager` 回答"下一轮谁说话"。变体：`RoundRobinGroupChat`（轮流）、`SelectorGroupChat`（LLM 选**一个** speaker，`selector_func` 可覆盖）、`Swarm`（`HandoffMessage` 直接交接）、`MagenticOneGroupChat`（ledger）、`GraphFlow`（DAG，标注 experimental）。

### 2.2 并发模型与 fan-in：manager 里的 `_active_speakers` 屏障
这是 AutoGen 唯一真正的 fan-out/fan-in 机制，也是 GraphFlow 能跑 DAG 的全部秘密（`_base_group_chat_manager.py`）：

- `_transition_to_next_speakers()` 调用 `select_speaker()`，把结果**规范化成列表**；对每个 speaker `publish_message(GroupChatRequestPublish())` 并 append 进 `_active_speakers`；
- agent 各自产生 `GroupChatAgentResponse`；`handle_agent_response()` 把消息 append 进**同一个** `_message_thread`，再 `_active_speakers.remove(name)`。**关键一行**：`if len(self._active_speakers) > 0: return` —— 只有这批 speaker 全部回完，才继续下一轮。

也就是 **BSP（bulk synchronous parallel）**：一轮 frontier 整体起跑、整体汇合、再推下一轮。GraphFlow 的 `GraphFlowManager.select_speaker()` 把"就绪队列"整批 drain 成 `List[str]` 返回，join 语义由 `DiGraphEdge.activation_condition`（`"all"`/`"any"`，同 `activation_group` 内计数）决定：

```python
# references/autogen/.../teams/_group_chat/_graph/_digraph_group_chat.py (L406-L426 摘要)
if self._activation[target][activation_group] == "all":
    self._remaining[target][activation_group] -= 1
    if self._remaining[target][activation_group] == 0:
        self._ready.append(target)
else:  # "any"
    if not self._enqueued_any[target][activation_group]:
        self._enqueued_any[target][activation_group] = True
        self._ready.append(target)
```

调度时序正是 DAG 任务板要的那一张图：

```mermaid
sequenceDiagram
    autonumber
    participant M as Manager
    participant A as Worker A
    participant B as Worker B
    participant G as 图状态 remaining
    M->>M: select_speaker() 返回 ["A","B"]
    par 同一批并发起跑
        M->>A: GroupChatRequestPublish
    and
        M->>B: GroupChatRequestPublish
    end
    A-->>M: AgentResponse
    Note over M: 移除 A，_active_speakers 仍 >0 → return
    B-->>M: AgentResponse
    Note over M: _active_speakers 空 → 屏障通过
    M->>G: 对每个出边 activation 计数 -1
    G-->>M: 计数归零的节点入 ready
    M->>M: 进入下一轮 frontier
```

**要点是它没有的东西**：`DiGraphEdge` 只有 `condition`（字符串包含/谓词/None）+ `activation_group` + `activation_condition`，**没有 per-edge 数据通道**。下游 agent 的输入是"整段共享 transcript"，join 后谁说了什么只能靠文本顺序猜。

### 2.3 Magentic-One 的 ledger：与 DAG 最相关的部分
`_magentic_one_orchestrator.py` 把编排拆成三层**可序列化账本**：

| 账本 | 何时写 | 内容 |
|---|---|---|
| `_facts`（事实） | 起始一次 + 每次重规划 | 四段：GIVEN / TO LOOK UP / TO DERIVE / EDUCATED GUESSES |
| `_plan`（计划） | 起始一次 + 每次重规划 | bullet 计划，明确"不必用到所有队员" |
| progress ledger | 内层循环**每一步**一次 LLM 调用 | JSON：`is_request_satisfied`/`is_progress_being_made`/`is_in_loop`/`next_speaker`/`instruction_or_question`，每项带 `reason` |

内层循环 = 问一次 progress ledger → 满足则收尾；"没进展"或"在打转"则 `_n_stalls += 1`；到 `_max_stalls` **升级到外层重规划**：

```python
# references/autogen/.../teams/_group_chat/_magentic_one/_magentic_one_orchestrator.py (L387-L406)
        if progress_ledger["is_request_satisfied"]["answer"]:
            await self._prepare_final_answer(progress_ledger["is_request_satisfied"]["reason"], cancellation_token)
            return

        if not progress_ledger["is_progress_being_made"]["answer"]:
            self._n_stalls += 1
        elif progress_ledger["is_in_loop"]["answer"]:
            self._n_stalls += 1
        else:
            self._n_stalls = max(0, self._n_stalls - 1)

        if self._n_stalls >= self._max_stalls:
            await self._update_task_ledger(cancellation_token)   # 重写 facts + 新 plan
            await self._reenter_outer_loop(cancellation_token)   # 用新计划重开内层循环
            return
```

重规划 prompt 非常工程化（`_prompts.py`）：**先解释上一轮失败的根因，再给出避免重复错误的新计划**；facts 更新要求"至少新增或修订一条 educated guess 并给出推理"。完整回路：

```mermaid
flowchart TD
    A[handle_start] --> B[生成 facts 账本]
    B --> C[生成 plan 账本]
    C --> D[内层循环 _orchestrate_step]
    D --> E{progress ledger}
    E -->|is_request_satisfied| F[最终回答]
    E -->|正常推进| G[广播 instruction 给 next_speaker]
    G --> D
    E -->|未推进 / 在打转| H[n_stalls + 1]
    H --> I{n_stalls >= max_stalls}
    I -->|否| D
    I -->|是| J[重写 facts：根因 + 新猜测]
    J --> K[重写 plan：避免重复错误]
    K --> D
```

对 Go DAG 的映射：**ledger = 图的运行时补丁集**。图（plan）是慢变量，progress ledger 是每步快照，stall 计数是补丁触发器。`save_state()` 持久化的正是 `facts/plan/n_stalls` —— 作者认为恢复执行只需要这三样，对话历史是可重建的。

### 2.4 六维速查
- **结果汇总**：所有 agent 输出按序 append 进同一 `_message_thread`；join 靠 `_remaining` 计数。
- **上下文隔离**：几乎没有。`SelectorGroupChat` 会把 `HandoffMessage.context` 注入共享 `model_context`（`_add_messages_to_context`），仍是一个窗口。
- **失败与重试**：manager 捕获异常 → `SerializableException` → `_signal_termination_with_error` 并 re-raise，即**任一 agent 抛错 = 整队终止**；ledger 只有 `_max_json_retries` 处理 JSON 解析失败。
- **局限**：① 单 manager 串行调度，吞吐 = 一轮 frontier 的最慢者；② 无类型化边，条件只能读最后一个 message 的文本；③ fan-in 结果不可按分支命名取值；④ `GraphFlow`/`DiGraphEdge` 明确标注 experimental，API 会变。

## 3. CrewAI（Crew vs Flows，两套完全不同的编排）
### 3.1 两套原语

| | Crew | Flow |
|---|---|---|
| 单位 | `Agent`（role/goal/backstory）+ `Task` | 普通 Python 方法 + 装饰器 |
| 编排 | `process=sequential` 或 `hierarchical` | `@start` / `@listen(...)` / `@router(...)` |
| 并行 | `Task(async_execution=True)` | 同一事件触发的多个 listener → `asyncio.gather` |
| 依赖 | 列表顺序 + `context=[task1, task2]` | 触发条件（方法名/标签/`or_`/`and_`） |

### 3.2 Crew 的并行：fire-and-forget + 同步任务处强制屏障
`crew.py::_execute_tasks` 的真实逻辑（注意 else 分支第一件事就是 flush）：

```python
# references/crewAI/lib/crewai/src/crewai/crew.py (L1629-L1657 节选)
            if task.async_execution:
                context = self._get_context(task, [last_sync_output] if last_sync_output else [])
                future = task.execute_async(agent=exec_data.agent, context=context, tools=exec_data.tools)
                futures.append((task, future, task_index))
            else:
                if futures:
                    task_outputs.extend(self._process_async_tasks(futures, was_replayed))
                    futures.clear()
                context = self._get_context(task, task_outputs)
                task_output = task.execute_sync(agent=exec_data.agent, context=context, tools=exec_data.tools)
                task_outputs.append(task_output)
```

语义要点（**Go 侧不要照抄**）：async 任务**只能看到 `last_sync_output`**，看不到 async 兄弟的输出；下一个同步任务会把所有 pending future 全部 `future.result()` 收掉（屏障）；`validate_context_no_future_tasks()` 禁止 `context` 引用更靠后的任务——这是**静态 DAG 的弱化校验**，只能指向前驱。

### 3.3 Flows：真正有 fan-out / any-of / join-all 的一套
- 同一事件触发的多个 listener：各自 `asyncio.create_task`，再 `await asyncio.gather(*other_tasks, return_exceptions=True)` —— **并发执行、全部等齐**（join-all）。
- `or_(a, b, c)` 触发的 listener 归入 "racing group"，用 `asyncio.as_completed` **第一个完成者胜出，其余 `task.cancel()`** —— **any-of 竞速**。
- `@router(...)` 的返回值（`Literal`/`Enum`/`emit=`）决定下游事件标签，属于**条件边**。

```python
# references/crewAI/lib/crewai/src/crewai/flow/runtime/__init__.py (L1222-L1263 节选)
racing_tasks = [asyncio.create_task(self._execute_single_listener(n, result, triggering_event_id))
                for n in racing_listeners]
other_tasks = [asyncio.create_task(self._execute_single_listener(n, result, triggering_event_id))
               for n in other_listeners]
if racing_tasks:                         # or_ 触发的监听器：first-wins
    for coro in asyncio.as_completed(racing_tasks):
        try:
            await coro
        except Exception as e:
            logger.debug(f"Racing listener failed: {e}")
            continue
        break
    for task in racing_tasks:
        if not task.done():
            task.cancel()
if other_tasks:                          # 普通/and_ 监听器：join-all
    await asyncio.gather(*other_tasks, return_exceptions=True)
```

这是全篇**唯一**实现 `JoinModeAny`（先到先得、取消其余）的代码。注意 `return_exceptions=True`：**兄弟节点失败被吞掉**，只写 debug 日志 —— "best effort fan-out"，与 Go 的 `errgroup.WithContext` fail-fast 相反。

### 3.4 hierarchical process 的 manager agent
`_create_manager_agent()`：用户没给 `manager_agent` 时，用 `manager_llm` 造 `Agent(..., allow_delegation=True, tools=AgentTools(agents=self.agents).tools())` —— **manager 的工具集 = 若干个 `delegate work to <role>` 工具**。仓库里还有一条硬约束：

```python
# references/crewAI/lib/crewai/src/crewai/crew.py (L1552-L1561)
            if manager.tools is not None and any(not isinstance(tool, BaseAgentTool) for tool in manager.tools):
                self._logger.log("warning", "Manager agent should not have tools", color="bold_yellow")
                manager.tools = []
                raise Exception("Manager agent should not have tools")
```

即 **manager 只能委派、不能自己干活**。`hierarchical` 与 `sequential` 的差别只是"每个 task 由谁执行"（`executing_agent = self.manager_agent if is_hierarchical else task.agent`），**执行顺序与屏障逻辑完全一样** —— hierarchical 不是并行模型，只是"主管代跑"。

### 3.5 六维速查
- **结果汇总**：`_get_context(task, task_outputs)`；`task.context` 为 `NOT_SPECIFIED`（默认）时拼**全部已完成任务的 raw 输出**，显式给 `[task1, task2]` 时只拼这两个（`aggregate_raw_outputs_from_tasks`）。是文本拼接，不是结构化 Artifact。
- **上下文隔离**：无。所有任务共享同一 crew 上下文与 `self.state`。
- **失败与重试**：Crew 层无节点级重试抽象；async 异常在屏障处 `future.result()` 抛出（`_process_async_tasks`），Flow 的竞速分支异常被吞。`未验证`：是否有上层统一 retry 装饰器。
- **局限**：① Crew 的并行没有依赖图，只有"列表位置 + 屏障"；② Flow 触发依赖方法名/标签字符串，重构即断；③ 状态集中在 `self.state` 单对象，并发 listener 同时写同一 key 的竞态**未加锁**（`未验证`是否靠单事件循环兜底）；④ hierarchical 的 manager 是 LLM，不可复现。

## 4. Google ADK（agent 树 + workflow agents + ADK 2.x 的 Workflow 图）
ADK 目前**同时存在两套编排模型**：树（sub_agents + transfer）与图（Workflow）。

### 4.1 树模型：sub_agents + workflow agents + transfer_to_agent
- `LlmAgent(sub_agents=[...])` 组成树；`SequentialAgent`/`ParallelAgent`/`LoopAgent` 是"用代码写死编排"的容器 agent（`_run_async_impl` 里遍历子 agent）。
- `transfer_to_agent` 是**工具**，实现只有两行（`tools/transfer_to_agent_tool.py`）：

```python
def transfer_to_agent(agent_name: str, tool_context: ToolContext, *, transfer_reason: str = '') -> None:
    tool_context.actions.transfer_to_agent = agent_name
    tool_context.actions.transfer_reason = transfer_reason or None
```

  真正执行转移的是 `LlmAgent.__get_transfer_to_agent_or_none()` / `_get_available_agent_names()`；`TransferToAgentTool` 还会把 `agent_name` 收窄成 JSON Schema `enum`，防止模型瞎编 agent 名。**transfer 只写一个动作标记**，由上层 flow 决定切到哪个 agent —— 与 OpenAI handoff 的 `on_invoke_handoff` 返回 agent 是同一类语义（控制权转移）。

- `output_key`：`LlmAgent.__maybe_save_output_to_state(event)` 在**最终响应**时把输出写进 session state 的 `output_key` 键，并显式跳过"event 作者不是自己"的情况（被 transfer 走了就不写）。这是 ADK 的"节点输出 → 共享状态"通道。

### 4.2 ParallelAgent：并发 + 共享 state 的经典坑
真实 docstring（作者自己写的警告，`agents/parallel_agent.py` L185-L188）：

> "Only conversation history is isolated between branches... **Session state is shared by every branch, so branches writing the same key leave only the value written last.**"

实现是 `asyncio.TaskGroup` + 一个 `asyncio.Queue` 合并事件（`_merge_agent_run`）：每个子 agent 一个 task，事件一条条入队、上游消费后放行（`resume_signal`），因此是"**真并发、事件流串行化输出**"。分支靠 `InvocationContext.branch`（`f"{agent.name}.{sub_agent.name}"`）隔离历史；任一分支 `event.actions.escalate` 且作者是直接子 agent 时 `_cancel_tasks()` 取消其余分支。**并行分支 + 共享可变 state = 没有 fan-in 语义**：谁最后写谁赢，没有合并函数。

### 4.3 ADK 2.x Workflow：官方承认"图才是答案"
`ParallelAgent` 已被标记 `@deprecated('ParallelAgent is deprecated in favor of Workflow ...')`，而 `workflow/` 是一个完整 DAG 引擎（6500+ 行）：

| 概念 | 实现 | 对 Go 的启发 |
|---|---|---|
| 边 | `Edge(from_node, to_node, route=None|value|list)`，route 匹配才走 | 条件边 = 谓词，不是字符串包含 |
| fan-out | `RoutingMap` 的值可为 `tuple[NodeLike, ...]`（"both triggered"） | 一个 route 触发多个后继 |
| fan-in | `JoinNode`：`_requires_all_predecessors=True`，输出 `dict{前驱名: 最新输出}` | **DAG 需要的那种 join** |
| 失败 | `RetryConfig(max_attempts/initial_delay/backoff_factor/jitter/exceptions)`，默认 5 次；`WorkflowConfigurationError`/`WorkflowInvariantError` **永不重试** | 重试策略是数据，不是代码 |
| 状态 | `NodeStatus`：INACTIVE/PENDING/RUNNING/COMPLETED/WAITING/FAILED/CANCELLED（整数持久化、不许复用） | 节点状态机可持久化、可 resume |
| 人在环 | `WAITING` + `interrupt_ids` + `resume_inputs` | 审批不必新造概念，就是节点停在 WAITING |

`JoinNode` 的真实实现极短：

```python
# references/adk-python/src/google/adk/workflow/_join_node.py (L30-L72 节选)
class JoinNode(BaseNode):
    """Waits for every predecessor, then emits their outputs keyed by name."""

    @property
    @override
    def _requires_all_predecessors(self) -> bool:
        return True

    @override
    async def _run_impl(self, *, ctx: Context, node_input: Any) -> AsyncGenerator[Any, None]:
        """JoinNode simply passes through the aggregated inputs provided by the orchestrator."""
        yield Event(output=node_input, ...)
```

注意最后一句注释：**join 本身不做计算，聚合由 orchestrator 完成**（`_workflow.py` 的 `join_arrivals: dict[str, set[str]]` 记录哪些前驱已到达，fire 时清空，所以循环里每轮重新等）。这个"聚合逻辑放调度器、节点只声明 requires_all"的分工，比把 join 写成节点内部 `wait()` 更干净。

### 4.4 六维速查
- **并发**：真并发（TaskGroup），事件输出串行化；Workflow 另有 `_at_concurrency_limit` + `max_parallel_workers`。
- **结果汇总**：`output_key`（写共享 state，后写覆盖）vs `JoinNode`（按前驱命名）——两套并存，后者才可组合。
- **上下文隔离**：树模型只隔离 conversation history，session state 共享；Workflow 有 `isolation_scope`/`branch`（`_compute_isolation_scope_for_node`）。
- **失败**：RetryConfig + NodeStatus + error 传播；escalate 取消兄弟分支。
- **局限**：① 树/图两套模型并存，且 docstring 明说 **Workflow 目前不能作为 LlmAgent 的 sub-agent**；② `output_key` 是全局命名空间，同名即覆盖；③ resume/replay 复杂度极高（`_rehydration_utils`、`_replay_manager`、`sequence_barrier`），小团队不要全抄。

## 5. OpenAI Agents SDK（handoff = 控制权转移，不是并行）
### 5.1 handoff 在数据结构上是什么
`Handoff` 是个 dataclass，核心字段（`src/agents/handoffs/__init__.py` L126-L160 节选）：

```python
@dataclass
class Handoff(Generic[TContext, TAgent]):
    tool_name: str                 # 默认 "transfer_to_<agent_name>"
    tool_description: str
    input_json_schema: dict[str, Any]
    on_invoke_handoff: Callable[[RunContextWrapper[Any], str], Awaitable[TAgent]]
    agent_name: str
    input_filter: HandoffInputFilter | None = None
    nest_handoff_history: bool | None = None
    is_enabled: bool | Callable[[RunContextWrapper[Any], AgentBase[Any]], MaybeAwaitable[bool]] = True

    @classmethod
    def default_tool_name(cls, agent: AgentBase[Any]) -> str:
        return _transforms.transform_string_function_style(f"transfer_to_{agent.name}")
```

即：**handoff 被编译成一个普通工具调用**，工具返回值是一个 Agent 对象；runner 拿到后把 `run_state._current_agent = new_agent`（`run_internal/turn_resolution.py:3081`），然后**继续同一个 loop**。此后模型看到的身份、instructions、tools 全换成新 agent，历史默认全量传递（`input_filter` 可裁剪）。

### 5.2 handoff 与 spawn 的语义差异（本节重点）

| 维度 | handoff（OpenAI / ADK transfer / Swarm） | spawn（DAG 子任务） |
|---|---|---|
| 谁在执行 | 同一 run、同一执行栈、串行 | 新执行单元，可并发 |
| 上下文 | 默认**继承全部历史**（可 filter 裁剪） | 通常从零/按需注入 |
| 返回 | 不返回：原 agent 不再是主角 | 必须返回 Artifact 给父/后继 |
| 生命周期 | 到 run 结束（或再次 handoff） | 节点完成即结束 |
| 图上的位置 | 一条"人转向"的边，图结构不变 | 新增节点/子图 |
| 失败归属 | 失败属于整条对话 | 失败可归到节点，可重试/降级 |
| 适合 | 分诊、专家路由、客服转接 | 并行调研、批量处理、fan-in 汇总 |

一句话：**handoff 改变"谁在说话"，spawn 增加"有多少活在同时干"**。把 handoff 当并行用，会得到一条永远串行的对话；把 spawn 当 handoff 用，会丢掉父子之间的结果契约。（该 SDK 另有 `agent.as_tool()` 把子 agent 包成工具调用，那是"调用"而非"转移"，更接近 spawn 的同步版本；`未验证`：本次未逐行核对其实现。）

### 5.3 guardrails、tracing 与失败
- **guardrails**（`guardrail.py`）：`@input_guardrail` / `@output_guardrail` 挂在 Agent 边界，tripwire 触发即中止 run。它是**节点装饰**不是图节点 —— Go 里对应"节点执行前后的 hook 链"。
- **tracing**：默认开启，span 类型显式区分 `AgentSpanData`/`TurnSpanData`/`HandoffSpanData`/`GuardrailSpanData`/`FunctionSpanData`（`tracing/span_data.py`）。**handoff 有独立 span**，说明作者把"控制权转移"当一等观测事件；Go DAG 板可照抄：节点 span + 边 span（依赖等待时间）+ 重试 span。
- **失败**：`failure_error_function` 可把 handoff 调用异常格式化成工具输出交回模型（可重试/换策略），`None` 则上抛；`max_turns` 兜底防死循环。
- **局限**：① 无并行、无 fan-in、无依赖图，多 agent 协作要靠外部编排或 `as_tool` 递归；② 历史默认全量继承，长对话必然爆 context；③ `input_filter` 在流式与服务端会话（`conversation_id`/`previous_response_id`）下不生效（docstring 明说），即上下文隔离能力取决于部署形态。

## 6. Anthropic orchestrator-worker（一手材料已取到）
来源：Anthropic Engineering 博客 *How we built our multi-agent research system*，2025-06-13（本地抓取正文 26.7KB 核对）。**该文不公开源码**，故本节无代码片段；以下为原文结论的转述与直引。

### 6.1 架构与并发
形态：`LeadResearcher`（Opus 4）规划 → **同时 spawn 3–5 个 Subagent**（Sonnet 4）→ 子 agent 各自多轮 search + interleaved thinking → 回传 findings → Lead 综合并决定"是否再 spawn / 改策略" → 最后交给 `CitationAgent` 做引用定位。

原文数字：内部 research eval 上比单 agent Opus 4 **高 90.2%**；并行（lead 起 3–5 个子 agent + 子 agent 内 3+ 工具并行）让复杂查询耗时**降低最多 90%**；成本方面 chat 约 4× token，**multi-agent 约 15×**，且"token 使用量单独解释了 BrowseComp 上 80% 的性能方差"。适用边界作者写得很直白：**"most coding tasks involve fewer truly parallelizable tasks than research"**。

### 6.2 上下文隔离：相对其他框架的最大差异
子 agent "operating in parallel with **their own context windows**"，充当 "**intelligent filters**"，"condensing the most important tokens for the lead research agent"；Lead 会把 plan **写进 Memory**，因为 "if the context window exceeds 200,000 tokens it will be truncated and it is important to retain the plan"。

→ 隔离靠两件事：**独立 context window** + **只回传压缩结果**（不回传 transcript）。Go 里对应"子 agent 独立 session + 只把 Artifact 写回父节点"。

### 6.3 失败与重试：durable execution，不是重跑
- "we built systems that can **resume from where the agent was** when the errors occurred"；"letting the agent know when a tool is failing and letting it adapt works surprisingly well"；
- "combine the adaptability of AI agents ... with **deterministic safeguards like retry logic and regular checkpoints**"；部署用 **rainbow deployments**，新旧版本同时在线逐步切流量。

### 6.4 局限（作者自述，正是我们该警惕的）
- **同步执行子 agent 是瓶颈**："the lead agent can't steer subagents, subagents can't coordinate, and the entire system can be blocked while waiting for a single subagent"；异步能提升并行度，但 "adds challenges in result coordination, state consistency, and error propagation"。早期失败模式：简单查询 spawn 50 个子 agent、重复劳动、子 agent 互相干扰 —— 最终靠**在 prompt 里写"规模规则"**（simple: 1 agent/3–10 calls；comparison: 2–4 agents/10–15 calls；complex: >10 agents）约束。对 Go DAG 板的直接结论：**并行度必须由图/策略决定，不能让模型自由 spawn**，每轮 fan-out 宽度要有配额（max fan-out / max nodes / token budget）。

## 7. 横向对比表

| 方案 | 并发 | 依赖表达 | fan-in | 上下文隔离 | 人在环 | 动态图 | 失败语义 | Go 可移植性 |
|---|---|---|---|---|---|---|---|---|
| AutoGen GroupChat（Selector） | 单 speaker 串行 | 无（LLM/函数选下一个） | 无 | 无（共享 thread） | 可插 handler（`未验证`） | LLM 自由选 | 任一 agent 错 → 整队终止 | 中（要 actor，收益低） |
| AutoGen GraphFlow | 一批 speaker 并发 | DiGraph 边 + condition | `activation=all/any` 计数屏障 | 无 | 同上 | 静态图（边可条件） | 同上 | **高** |
| AutoGen Magentic ledger | 单 speaker | 无（ledger 决定） | 无（靠对话收敛） | 无 | 同上 | **完全动态** | stall 计数 → 重规划 | 中（作为 overlay 值） |
| CrewAI Crew | async 批 + 同步处屏障 | 列表顺序 + `context=[...]` | 屏障处收全部 future | 无（context 是文本拼接） | `human_input` 字段（`未验证`） | 静态 | 屏障处抛异常 | 中 |
| CrewAI Flow | listener 并发 gather | 事件（方法名/标签/or_/and_） | join-all + **any-of 竞速** | 无（`self.state` 共享） | `human_feedback` 装饰器 | 半动态（router 返回值） | **异常被吞**（best effort） | **高（any-of）** |
| ADK 树（Seq/Parallel/Loop） | TaskGroup 真并发 | 代码顺序 | 无（仅事件合并） | 仅 branch 隔离历史；state 后写覆盖 | `WAITING`+interrupt | 否 | 异常冒泡 + escalate 取消兄弟 | 中 |
| ADK Workflow（2.x） | 有并发上限 | Edge + route + tuple fan-out | **JoinNode 按前驱命名** | `isolation_scope` | `WAITING`/`resume_inputs` | 半动态（动态节点） | `RetryConfig` + 7 态 NodeStatus | **最高** |
| OpenAI handoff | 无（单 run 串行） | 无（模型选工具） | 无 | 默认继承全部历史 | `max_turns` 兜底 | 否 | `failure_error_function` 可回灌 | 低（语义不对口） |
| Anthropic orchestrator-worker | 批并行子 agent | Lead 的 prompt 计划（无显式图） | 汇总 findings（文本压缩） | **独立 context window** | 非重点 | 动态（Lead 随时再 spawn） | checkpoint/resume，非重跑 | 高（思想），低（无代码） |

## 8. 值得移植进 Go DAG 任务板的 6 条语义
### 8.1 边是一等公民，且带 `JoinMode`（AutoGen GraphFlow + ADK Edge）

```go
type JoinMode uint8
const (
    JoinAll JoinMode = iota // 所有前驱完成（默认）
    JoinAny                 // 任一个前驱完成；先到先得，其余可取消
)

type Edge struct {
    From, To NodeID
    When     func(a Artifact) bool // 条件边；nil = 无条件
    Join     JoinMode              // 汇聚到 To 时的语义
}
```

调度器维护 `remaining map[NodeID]int`（初始 = `len(In[id])`），节点完成时对出边递减、归零且 `When` 通过则入 ready 集 —— 与 `GraphFlowManager` 的计数同构，但**边带类型**，不用文本条件。

### 8.2 fan-in 输出按前驱命名，而不是共享 transcript（ADK `JoinNode`）

```go
type Artifact struct {
    NodeID  NodeID
    Payload json.RawMessage // 结构化，非自由文本
    Meta    map[string]string
}
type JoinInput map[NodeID]Artifact // key = 直接前驱

type Node interface {
    ID() NodeID
    Run(ctx context.Context, in JoinInput) (Artifact, error)
}
```

收益：并发无串扰；下游能精确判断"哪个分支给了什么"；token 不随分支数线性膨胀。AutoGen 的共享 `_message_thread` 是反面教材（§9.1）。

### 8.3 账本 `Ledger` 作为"图的可序列化补丁"（Magentic-One）

```go
type Ledger struct {
    Facts    string      // 已核实 / 待查 / 推测
    Plan     []PlanItem  // 意图层计划（可由 LLM 生成）
    Stalls   int
    Revision int
    Patches  []GraphPatch // 每次重规划产生的边/节点增删
}
type Replanner interface {
    // 仅在 stall / 显式请求时调用；返回补丁，不直接改图
    Propose(ctx context.Context, l Ledger, obs []Observation) (GraphPatch, error)
}
```

铁律：**worker 只产 Artifact，controller 才改图**。`Ledger` 必须能 `json.Marshal` 落盘（对应 AutoGen `save_state` 只存 facts/plan/n_stalls）。

### 8.4 BSP 屏障调度：一轮 frontier 整体起跑、整体汇合（AutoGen `_active_speakers`、CrewAI futures flush）

```go
for len(ready) > 0 {
    var wg sync.WaitGroup
    results := make(chan Artifact, len(ready))
    for _, id := range ready {           // 一批同时起跑
        wg.Add(1); go func(id NodeID) { defer wg.Done(); results <- run(id) }(id)
    }
    wg.Wait(); close(results)            // 屏障：整批汇合
    ready = advance(results, graph)      // 再推下一轮
}
```

优点：可 checkpoint（屏障处状态天然一致）、可复现、易限流（`maxParallel`）。代价：慢节点拖住整轮 —— 先要正确性，再谈 work-stealing。

### 8.5 `JoinAny` 用 context 取消实现"先到先得"（CrewAI racing listeners）

```go
func runAny(ctx context.Context, nodes []Node) (Artifact, error) {
    ctx, cancel := context.WithCancel(ctx)   // 先到者 cancel 其余
    defer cancel()
    ch := make(chan Artifact, 1)
    for _, n := range nodes {                 // 全部起跑，只有一个能写进 ch
        go func(n Node) {
            if a, err := n.Run(ctx, nil); err == nil { select { case ch <- a: default: } }
        }(n)
    }
    select {
    case a := <-ch: return a, nil
    case <-ctx.Done(): return Artifact{}, ctx.Err()
    }
}
```

CrewAI 用 `return_exceptions=True` 吞错，Go 侧应保留"全失败才失败"的显式策略，不要静默。

### 8.6 重试策略是节点上的数据（ADK `RetryConfig`）

```go
type RetryPolicy struct {
    MaxAttempts   int           // 0/1 = 不重试
    InitialDelay  time.Duration
    MaxDelay      time.Duration
    BackoffFactor float64       // 默认 2.0
    Jitter        float64
    RetryOn       []error       // nil = 除 InvariantError/ConfigError 外全重试
}
type NodeSpec struct {
    ID    NodeID
    Retry *RetryPolicy // nil = 不重试
    State NodeState    // Pending/Running/Completed/Waiting/Failed/Cancelled
}
```

ADK 两条细节值得抄：**配置错误/不变量错误永不重试**；**`Attempt` 计数与 `NodeStatus` 一起持久化**（`_node_state.attempt_count`，状态整数不复用）。

## 9. 明确不该抄的 3 条
### 9.1 ❌ 用"共享对话 transcript"当 fan-in 通道（AutoGen GroupChat / GraphFlow）
问题：① 无类型，下游只能读文本、靠字符串包含判分支（`DiGraphEdge.condition` 的示例就是 `"yes" in msg.to_model_text()`）；② 并发写入顺序不确定；③ token 随分支数 × 轮次线性膨胀；④ 无法"只取 B 分支的结论"。替代：§8.2 的 `JoinInput map[NodeID]Artifact`。共享 transcript 只能作为**可选的人类可读日志**，不能当数据总线。

### 9.2 ❌ 把 LLM 驱动的 ledger / progress ledger 当主控制流（Magentic-One）
问题：① 每一步都要一次额外 LLM 调用（`_orchestrate_step` 里必发一次 `create(...)`），成本与时延翻倍；② 输出是 JSON，要 `_max_json_retries` 重试 + 五个 key 强校验，失败即 `ValueError`；③ 不可复现；④ 单 speaker 串行。正确姿势：**主控制流是确定性图**；ledger 只在 stall / 人工请求 / 计划变更时作为 **overlay** 触发重规划（§8.3），且重规划产出 `GraphPatch`（可审计、可回滚），不直接接管执行。

### 9.3 ❌ 照抄"伪并行"：fire-and-forget + 隐式屏障 + 共享 state 后写覆盖
三个具体反例：① CrewAI `async_execution` —— async 任务只能看 `last_sync_output`，下一个同步任务处强制 flush，有并行无依赖且结果依赖列表顺序；② ADK `ParallelAgent` —— session state 全分支共享，"branches writing the same key leave only the value written last"（作者原话）；③ CrewAI racing listeners —— 兄弟异常被 `return_exceptions=True` 吞掉。正确姿势：**并行节点必须声明写集（write set）**，调度器在 fan-out 前给每个分支发只读快照，fan-in 时按 §8.2 合并；冲突写要么报错（`ErrWriteConflict`），要么显式声明 merge 函数。绝不允许"最后写的赢"。

## 10. 参考资料（本地路径 + 行号）
**AutoGen**（`references/autogen`，commit `8390985`）`autogen-core/.../_routed_agent.py`（`RoutedAgent` L415）· `_single_threaded_agent_runtime.py` L149 · `_group_chat/_base_group_chat_manager.py` L135-L193（`_active_speakers` 屏障）· `_graph/_digraph_group_chat.py`（`DiGraphEdge` L25、`activation_condition` L58、`GraphFlowManager.select_speaker` L458）· `_magentic_one/_magentic_one_orchestrator.py`（L300 内层循环、L387 stall、L451 重规划）· `_magentic_one/_prompts.py`（三个 ledger prompt、`LedgerEntry` L103）
**CrewAI**（`references/crewAI`，commit `56c26a7`，v1.15.44）`lib/crewai/src/crewai/crew.py`（`_execute_tasks` L1590、屏障 L1629-L1657、`_create_manager_agent` L1546、`_get_context` L1905、manager 禁工具 L1552）· `flow/dsl/_start.py`/`_listen.py`/`_router.py` · `flow/runtime/__init__.py`（`_execute_racing_listeners` L1219）· `task.py`（`context` L184、`async_execution` L188）
**Google ADK**（`references/adk-python`，commit `2b90353`，v2.15.0）`agents/parallel_agent.py`（L92 `_merge_agent_run`、L172 deprecation、L185-L188 state 共享警告）· `workflow/_join_node.py` L30-L72 · `workflow/_graph.py` · `workflow/_retry_config.py` · `workflow/_node_status.py` · `tools/transfer_to_agent_tool.py` L49-L65 · `agents/llm_agent.py` L1119
**OpenAI Agents SDK**（`references/openai-agents-python`，commit `6c4e4a2`，v0.25.0）`src/agents/handoffs/__init__.py`（`Handoff` L126、`handoff()` L284）· `run_internal/turn_resolution.py` L3081 · `tracing/span_data.py`（`HandoffSpanData` L249）
**Anthropic** *How we built our multi-agent research system*（2025-06-13）https://www.anthropic.com/engineering/multi-agent-research-system

## 11. 与已有 01/02/03 的衔接
- OpenHands 只有父子树、Gemini CLI 禁递归 —— 都无法表达"DAG 的并行与汇聚"；§2.2（AutoGen 屏障）、§3.3（CrewAI any-of）、§4.3（ADK `JoinNode`）正好补上"多前驱汇聚"这一环。
- Gemini CLI 的"必须 `complete_task` 才能结束子 agent"其实已是**显式结果契约**的雏形；§8.2 把结果契约升级成 `map[NodeID]Artifact`，是它的类型化版本。
- OpenManus 串行 PlanningFlow 的问题（计划与执行耦合）在 Magentic-One 里有更成熟的解法（ledger 分离 facts/plan/progress），但 §9.2 提醒：**别把它当主控制流**。
