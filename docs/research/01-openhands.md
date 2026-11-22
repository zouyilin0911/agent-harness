# OpenHands 架构分析（面向 Go 自研 AI Agent Harness）

> 抓取时间：2026-11-22（Asia/Shanghai）。所有数据来自 `api.github.com` 实时返回与 GitHub 页面源码，未使用本地 git clone。
> 分析对象说明：2026 年 11 月的 OpenHands 是**多仓拆分**结构。主仓 `OpenHands/OpenHands` 已变成 TypeScript 写的 Agent Canvas（前端 + 本机编排），核心 Agent 运行时在 `OpenHands/software-agent-sdk`（Python）。因为本报告服务于"自研 Harness 的执行内核"，**第 3 章以 software-agent-sdk 为主**，主仓只作为"产品外壳/协议层"分析。
> 标"（未验证）"的内容表示我这次没能读到一手代码。

---

## 1. 项目概况

| 项 | 值 |
| --- | --- |
| GitHub 全名 | `OpenHands/OpenHands` |
| Stars | **93,981**（抓取日期 **2026-11-22**，`api.github.com/repos/OpenHands/OpenHands`） |
| Forks | 12,578 |
| License | MIT |
| 主语言（API 判定） | TypeScript |
| 最近提交 | `7eb4108` 2026-11-22T00:00:42Z `chore(deps): bump framer-motion ...` (#19918)；上一条 `b1f3b66` 2026-11-21 `docs(verify-openhands)` |
| 当前版本 | Agent Canvas `1.43.0`（`.release-please-manifest.json` / helm chart） |
| 定位一句话 | 自托管的"编码 Agent 控制中心"：运行 OpenHands / Claude Code / Codex / Gemini / Pi / OpenCode 等 **ACP 兼容 agent**，可在本地、Docker、VM、云之间的多个 agent backend 上切换，并支持定时/事件触发的自动化 |
| 与 SWE-bench 等评测的关系 | 仓库自身不再包含 Python agent 内核与评测脚本；核心 agent 在 `OpenHands/software-agent-sdk`（Python，1,416 stars，2026-11-22 仍在日更），SWE-bench 一类评测属于该 SDK 栈的能力范围。SDK README 引用论文 arXiv:2511.03690（"The OpenHands Software Agent SDK"）。**具体 SWE-bench 分数本次未验证** |
| 相关仓库（README 官方边界表） | `OpenHands/OpenHands`＝Canvas 前端与控制中心；`OpenHands/software-agent-sdk`＝Python SDK + Agent Server + agents/tools/conversations/workspaces/events；`OpenHands/typescript-client`＝浏览器侧 TS 客户端；`OpenHands/automation`＝调度、webhook、run history、dispatch |

一句话结论：**OpenHands 已经从"一个 Python 单体 Agent"演化成"Agent 运行时 + 协议（REST/WebSocket/ACP）+ 多前端"的三层结构**。要抄的是运行时的分层与协议，不是它的仓库组织。

---

## 2. 整体架构

### 2.1 分层

自外向内五层：

1. **表现/控制层（本仓 `OpenHands/OpenHands`）**：Agent Canvas（React Router + Vite + Tailwind + Electron 打包），负责会话列表、多 backend 切换、Automation 配置、ACP 第三方 agent 接入。它**不跑 agent 循环**，只通过 `typescript-client` 调 Agent Server 的 REST + WebSocket。
2. **协议层**：Agent Server 暴露 OpenAPI 契约；事件用 WebSocket 推送；第三方 agent 走 **ACP**（Agent-Client Protocol）；客户端自定义工具走 `ClientToolSpec`（服务端只 ack，真正执行在前端）。
3. **会话/编排层（SDK）**：`LocalConversation`（进程内）或 `RemoteConversation`（连远端 Agent Server）。负责迭代上限、预算、卡死检测、hook、MCP 工具装载、skills/plugins、密钥、持久化。
4. **Agent 内核（SDK）**：`Agent`/`AgentBase`——LLM 调用 → 解析 tool calls → 生成 `ActionEvent` → 执行 → 生成 `ObservationEvent` → 追加事件；`Condenser` 负责上下文压缩；`Critic` 负责实时评判。
5. **执行/沙箱层**：`BaseWorkspace` 抽象（`LocalWorkspace` / 远端 workspace / Docker & K8s 上的 Agent Server），工具最终都落到 workspace 的 `execute_command` / `file_upload` / `file_download` / `git_*`。

### 2.2 架构图

```mermaid
graph TD
    UI[Agent Canvas 前端 React 与 Electron] -->|REST 与 WebSocket| TC[typescript-client]
    UI -->|ACP| ACP[Claude Code Codex Gemini 等外部 agent]
    TC --> SRV[Agent Server FastAPI 路由层]
    SRV --> REG[conversation_registry 与 conversation_lease]
    REG --> CONV[LocalConversation 或 RemoteConversation]
    CONV --> AG[Agent 执行 LLM 与工具调用]
    AG --> TOOLS[ToolDefinition 与 Executor]
    AG --> COND[Condenser 上下文压缩]
    AG --> LOG[EventLog 追加式事件日志]
    LOG --> VIEW[View 投影并应用 Condensation]
    VIEW --> AG
    TOOLS --> WS[BaseWorkspace 抽象]
    WS --> LOCAL[LocalWorkspace 本机]
    WS --> REMOTE[远端 Workspace 容器或 VM]
    CONV --> STORE[ConversationState base_state.json 与文件存储]
    AG --> OBS[Observability OpenTelemetry]
    CONV --> HOOK[Hooks 与 Security Analyzer]
    AUTO[automation 服务 调度与 webhook] --> SRV
```

### 2.3 顶层目录（真实存在，2026-11-22）

```
OpenHands/                       # 主仓 = Agent Canvas
├─ src/                          # 前端源码
│  ├─ api/            # Agent Server REST 封装
│  ├─ components/     # UI 组件（chat / conversation-panel / controls ...）
│  ├─ routes/ routes.ts
│  ├─ services/       # 业务服务层
│  ├─ stores/         # 状态（含 conversation store）
│  ├─ contexts/ context/
│  ├─ extensions/     # 前端扩展点（canvas_extensions 对接）
│  ├─ hooks/ i18n/ icons/ lib/ manifests/ mocks/ themes/ types/ ui/ utils/ wrapper/
│  └─ entry.client.tsx root.tsx
├─ electron/                     # 桌面壳
├─ docker/ helm/agent-canvas/    # 容器与 K8s 部署
├─ bin/ scripts/ config/         # 启动器与兼容配置（config 里 pin agent-server 版本）
├─ docs/ public/                 # 文档与静态资源
├─ tools/                        # canvas_ui_tool.py 等客户端工具定义
├─ examples/acp-docker/          # ACP 第三方 agent 示例
├─ __tests__/ tests/e2e/ test-evidence/
└─ .agents/skills/ .openhands/   # 仓库自身的 agent 配置与技能（dogfooding）
```

```
OpenHands/software-agent-sdk/   # 核心运行时（Python）
├─ openhands-sdk/openhands/sdk/ # 内核
│  ├─ agent/        # base.py agent.py parallel_executor.py response_dispatch.py critic_mixin.py
│  ├─ conversation/ # state.py event_store.py impl/local_conversation.py impl/remote_conversation.py
│  │                # stuck_detector.py secret_registry.py title_utils.py fifo_lock.py goal/
│  ├─ event/        # base.py condenser.py llm_convertible/ ...
│  ├─ context/      # agent_context.py memory.py condenser/ prompts/ view/
│  ├─ tool/         # tool.py schema.py registry.py defaults.py client_tool.py builtins/
│  ├─ workspace/    # base.py local.py remote/ repo.py models.py
│  ├─ subagent/     # load.py schema.py registry.py scope.py
│  ├─ llm/ mcp/ skills/ plugin/ marketplace/ hooks/ security/ observability/ profiles/ io/ git/
├─ openhands-tools/openhands/tools/   # terminal file_editor apply_patch glob grep task task_tracker
│                                     # delegate child_conversation browser_use workflow ask_user preset ...
├─ openhands-workspace/
├─ openhands-agent-server/openhands/agent_server/  # FastAPI 路由 + WebSocket + storage/ telemetry/
├─ clients/typescript/
└─ examples/ tests/
```

---

## 3. 核心模块逐个拆解

> 术语变迁：早期 OpenHands（V0）里的 `EventStream` / `AgentController` 在当前代码中**已不存在**；等价物是 `EventLog` + `Conversation` + `Agent`（V0 细节本次未验证，只能确认现行代码是这套）。

### 3.1 事件溯源内核：Event / EventLog / View

**职责**：一切非环境状态变更都落成不可变事件；事件日志是唯一事实来源，LLM 输入是由日志"投影"出来的。

**关键文件**：`openhands-sdk/openhands/sdk/event/base.py`、`event/types.py`、`conversation/event_store.py`、`context/view/`、`event/condenser.py`。

事件基类（`event/base.py`，frozen + `extra="forbid"`）：

```python
class Event(DiscriminatedUnionMixin, ABC):
    model_config: ClassVar[ConfigDict] = ConfigDict(extra="forbid", frozen=True)
    id: EventID = Field(default_factory=lambda: str(uuid.uuid4()), ...)
    timestamp: str = Field(default_factory=lambda: datetime.now().isoformat(), ...)
    source: SourceType = Field(..., description="The source of this event")
    parent_id: EventID | None = Field(
        default=None,
        description=(
            "Parent event id in the conversation tree. None for the root, or for "
            "legacy events predating the tree (see EventLog's effective-parent "
            "rule). Events sharing a parent_id are sibling branches."
        ),
    )
```

事件类型（来自目录与真实 import，非猜测）：`ActionEvent`（含 thought / reasoning_content / tool_call / llm_response_id）、`ObservationEvent`、`MessageEvent`、`SystemPromptEvent`、`TokenEvent`、`Condensation` / `CondensationRequest`、`InterruptEvent`、`PauseEvent`、`UserRejectObservation`、`AgentErrorEvent`、`ConversationErrorEvent`、`HookExecutionEvent`、`LLMCompletionLogEvent`、`SecurityRisk` 相关、`AskUserEvent`、`MessageEditEvent`、`ReactionEvent`、`ACPToolCallEvent`、`StreamingDelta`、`ResumeTranscript`。

**事件 → LLM 消息的投影**（`event/base.py`，节选）：

```python
    @staticmethod
    def events_to_messages(events: list["LLMConvertibleEvent"]) -> list[Message]:
        """Convert event stream to LLM message stream, handling multi-action batches."""
        messages = []
        i = 0
        while i < len(events):
            event = events[i]
            if isinstance(event, ActionEvent):
                batch_events: list[ActionEvent] = [event]
                response_id = event.llm_response_id
                j = i + 1
                while j < len(events) and isinstance(events[j], ActionEvent):
                    event = events[j]
                    if event.llm_response_id != response_id:
                        break
                    batch_events.append(event)
                    j += 1
                msg = _combine_action_events(batch_events)   # 并行 tool call 合并回一条 assistant 消息
                ...
```

**为什么用事件溯源**（项目自己在 `context/condenser/README.md` 里写明）：追加式日志让"即使环境丢了，也有近乎完整的现场"，可调试、可回放、可做 compaction——而压缩不能删日志，只能在日志里追加"墓碑"式 `Condensation` 事件，再由 `View` 在投影时应用。`View` 还携带元数据，防止把关键事件摘要掉或把 summary 插到非法位置。

**设计取舍**：写入侧极简（append-only + frozen 事件），复杂度全部推到读取侧的 `View`。代价是"事件 schema 一旦发布就要长期兼容"——代码里 `parent_id` 的注释、`DelegateAction` 的 `deprecated since v1.60.0 / Retained to read stored events` 都是这个代价的痕迹。

### 3.2 执行循环：Conversation 驱动 Agent 的 think → act → observe

**职责**：一次 `run()` 内反复让 Agent 走一步；控制迭代上限、预算、取消、卡死、持久化。

**关键文件**：`conversation/impl/local_conversation.py`（181KB，单文件）、`conversation/state.py`（43KB）、`conversation/stuck_detector.py`、`agent/agent.py`、`agent/parallel_executor.py`、`agent/response_dispatch.py`。

`LocalConversation.__init__` 的真实参数就是"循环契约"（节选签名）：

```python
    def __init__(
        self,
        agent: AgentBase | None,
        workspace: str | Path | LocalWorkspace,
        plugins: list[PluginSource] | None = None,
        persistence_dir: str | Path | None = None,
        conversation_id: ConversationID | None = None,
        callbacks: list[ConversationCallbackType] | None = None,
        token_callbacks: list[ConversationTokenCallbackType] | None = None,
        hook_config: HookConfig | None = None,
        max_iteration_per_run: int = 500,
        stuck_detection: bool = True,
        stuck_detection_thresholds: StuckDetectionThresholds | Mapping[str, int] | None = None,
        ...
        max_budget_per_run: float | None = None,
    ):
```

`think → act` 落到实处：LLM 返回被 `response_dispatch.classify_response` 分类（消息 vs tool calls），每个 tool call 变成一个 `ActionEvent`（`thought` 只挂在批内第一条），交给 `_ActionBatch` 执行并 emit observation：

```python
    @classmethod
    def prepare(cls, action_events, state, executor, tool_runner, tools=None,
                cancel_token=None, span_owner=None) -> "_ActionBatch":
        """Truncate, partition blocked actions, execute the rest, return the batch."""
        action_events, has_finish = cls._truncate_at_finish(action_events)
        blocked_reasons: dict[str, str] = {}
        executable: list[ActionEvent] = []
        for ae in action_events:
            reason = state.pop_blocked_action(ae.id)   # hook 拦下的动作
            if reason is not None:
                blocked_reasons[ae.id] = reason
            else:
                executable.append(ae)
        executed_results = executor.execute_batch(
            executable, tool_runner, tools, cancel_token, span_owner=span_owner,
        )
        results_by_id = dict(zip([ae.id for ae in executable], executed_results))
        return cls(action_events=action_events, has_finish=has_finish,
                   blocked_reasons=blocked_reasons, results_by_id=results_by_id)
```

`observe` 的实现就是"把 observation 事件带回日志，下一轮由 `View` 投影成 messages"。终止条件：出现 `FinishTool` 即 `has_finish=True`，其后的 tool call 被丢弃并告警（`_truncate_at_finish`）；`finalize()` 里还会跑"迭代改进"检查（`check_iterative_refinement`），决定是 FINISHED 还是追加上下文继续。

**设计取舍**：把"一轮 = 一次 LLM 调用 + 一批工具调用"做成不可变批对象 `_ActionBatch`，Agent 特有逻辑通过回调注入（`tool_runner` / `check_iterative_refinement` / `mark_finished`），因此 `Agent` 与批处理解耦。代价是 `LocalConversation` 承担了插件、MCP、skills、hooks、ACP、预算、密钥、可视化、持久化，单文件 18 万字节——**这是最该拆分的地方**（未完整读到 `run()` 主体，属部分未验证）。

### 3.3 Runtime 与沙箱：Workspace 抽象 + Agent Server

**职责**：给工具一个"能执行命令、能传文件、能算 git diff"的环境；本地进程内或远端容器内。

**关键文件**：`workspace/base.py`、`workspace/local.py`、`workspace/remote/`、`workspace/repo.py`；`openhands-agent-server/openhands/agent_server/`。

`BaseWorkspace` 的抽象非常小（真实签名）：

```python
class BaseWorkspace(DiscriminatedUnionMixin, ABC):
    """Workspaces provide a sandboxed environment where agents can execute commands..."""

    @abstractmethod
    def execute_command(self, command: str, cwd: str | Path | None = None,
                        timeout: float = 30.0) -> CommandResult: ...

    @abstractmethod
    def file_upload(self, source_path, destination_path) -> FileOperationResult: ...

    @abstractmethod
    def file_download(self, source_path, destination_path) -> FileOperationResult: ...

    @abstractmethod
    def git_changes(self, path) -> list[GitChange]: ...

    @abstractmethod
    def git_diff(self, path) -> GitDiff: ...

    def pause(self) -> None: ...   # 容器可暂停以省资源，本地为 no-op
    def resume(self) -> None: ...
```

**action/observation 如何跨界**：工具不直接碰 Docker/SSH，而是拿 `ConversationState` 里的 workspace 引用，调上面的抽象方法；`LocalWorkspace` 就在本机进程里跑，远端实现则 HTTP 打到 Agent Server 的 `bash_router` / `file_router` / `git_router` / `workspace_router`，observation 再作为事件回流。Agent Server 侧的真实模块名（目录列出）：`conversation_router`、`event_router`、`bash_router` + `bash_service`、`file_router`、`git_router`、`workspace(s)_router`、`session_socket`/`sockets`/`session_protocol`（WebSocket）、`conversation_registry` / `conversation_lease`（会话租约）、`storage/`、`telemetry/`、`vscode_router`、`mcp_router`、`skills_router`、`sub_agents_router`。

**设计取舍**：沙箱被压成"5 个方法 + pause/resume"的极小接口，好处是本地/容器/VM 可换、单测可以直接塞一个假 workspace；坏处是**没有资源配额、没有路径白名单语义**，安全策略被上移到 `security/analyzer.py`（`SecurityAnalyzerBase`）+ `security/confirmation_policy`，属于"执行不设限、决策先确认"的路线。

### 3.4 Memory / Context Condenser

**职责**：把无限增长的事件日志压到上下文窗口内，同时保住"早期要点 + 近期细节"。

**关键文件**：`context/condenser/base.py`、`llm_summarizing_condenser.py`（23KB）、`pipeline_condenser.py`、`no_op_condenser.py`、`context/view/`、`event/condenser.py`。

策略（项目 README 原文要点，非我编造）：

- 每轮或按请求，**用一条 summary 事件替换"前一半"事件**；"后一半"保持原样，让 agent 容易接上当前任务。
- 反复压缩时 summary 会被再摘要，从而让早期信息持续存活（同时也意味着信息逐轮漂移）。
- 触发分两类：**软触发**（`max_size` / `max_tokens` 达到，压缩失败就本轮跳过、下步再试）与**硬触发**（显式 `Conversation.condense` 或上下文窗口异常，压缩失败必须 `hard_context_reset` 全量摘要重来）。
- 压缩本身会摧毁 prompt cache，因此"定期压"比"极限才压"更省——这是把 cache 成本算进策略里的工程判断。

`AgentBase` 上挂着压缩器与评判器（真实字段）：

```python
    condenser: CondenserBase | None = Field(
        default=None,
        description="Optional condenser to use for condensing conversation history.",
        examples=[{"kind": "LLMSummarizingCondenser",
                   "llm": {...}, "max_size": 80, "keep_first": 10}],
    )
    critic: CriticBase | None = Field(
        default=None,
        description=("EXPERIMENTAL: Optional critic to evaluate agent actions and messages "
                     "in real-time. API and behavior may change without notice."),
        examples=[{"kind": "AgentFinishedCritic"}],
    )
    tool_concurrency_limit: int = Field(
        default=1, ge=1,
        description=("Maximum number of tool calls to execute concurrently within a single "
                     "agent step. Default is 1 (sequential). Values > 1 enable parallel "
                     "execution; concurrent tools share the conversation object, filesystem, "
                     "and working directory, so mutations to shared state may race."),
    )
```

**长期记忆**是另一套，不走 condenser（`context/memory.py`）：

```python
"""Two-tier persistent-memory loader.

Reads the agent-maintained ``MEMORY.md`` indexes -- ``~/.openhands/memory/``
(user tier) and ``<workspace>/.openhands/memory/`` (project tier) -- into one
prompt-ready string. ... Daily logs (``YYYY-MM-DD.md``) in the same directories
are deliberately NOT loaded -- the agent reads them on demand.
"""
MEMORY_CHAR_BUDGET: Final[int] = 6000
```

即：**用户级 + 项目级两层索引文件，注入 prompt 有 6000 字符预算，超预算按"从顶部丢整行、保留最近内容"截断**；日志文件不预加载，由 agent 自己按需读。Agent Server 侧另有 `project_memory.py` / `project_board.py` / `project_turns.py` 做项目态记忆（未深入验证）。

**设计取舍**：condenser 是"投影层压缩"，memory 是"外部文件 + 预算注入"，两者刻意不混。前者保任务连续性，后者保跨会话知识；代价是长期记忆质量完全取决于 agent 自己维护 `MEMORY.md` 的纪律。

### 3.5 工具系统：ToolDefinition / Action / Observation / MCP

**职责**：把"模型能调用的能力"统一成"声明 + schema + 执行器"，并支持 MCP 与客户端工具。

**关键文件**：`tool/tool.py`（36KB）、`tool/schema.py`、`tool/registry.py`、`tool/defaults.py`、`tool/client_tool.py`、`tool/builtins/`、`mcp/tool.py`；具体工具在 `openhands-tools/openhands/tools/{terminal,file_editor,apply_patch,glob,grep,task,task_tracker,browser_use,workflow,ask_user,preset}`。

工具定义的最小形态（来自 `task/definition.py` 的真实用法）：`ToolDefinition[ActionT, ObservationT]`，字段 `action_type` / `observation_type` / `description` / `annotations`（`readOnlyHint` / `destructiveHint` / `idempotentHint` / `openWorldHint`）/ `executor`，通过 `register_tool(name, cls)` 进全局注册表，`Tool(name=...)` 按名字解析成实例。工具描述是**独立常量字符串**（`TASK_TOOL_DESCRIPTION`），可以按可用 agent 类型动态渲染。

```python
class TaskTool(ToolDefinition[TaskAction, TaskObservation]):
    """Tool for launching (blocking) sub-agent tasks."""
    user_selectable: ClassVar[bool] = False

    @classmethod
    def create(cls, executor: "TaskExecutor", description: str) -> Sequence["TaskTool"]:
        return [cls(
            action_type=TaskAction,
            observation_type=TaskObservation,
            description=description,
            annotations=ToolAnnotations(
                title="task", readOnlyHint=False, destructiveHint=True,
                idempotentHint=False, openWorldHint=True,
            ),
            executor=executor,
        )]
```

工具集合（tool set）这一层很有意思：`TaskToolSet.create(conv_state, ...)` 负责把"当前会话能提供哪些子 agent"渲染进 description，再返回 `[TaskTool]`；即**工具的描述是运行时按上下文生成的**，而不是静态 prompt。

**设计取舍**：用 Pydantic 模型当 schema 源，一次定义同时产出 JSON Schema（给模型）、校验（给执行）、可视化（`visualize` 富文本）。代价是 Python 类型系统与 JSON Schema 的边角（`SkipJsonSchema`、`json_schema_extra={"deprecated": True}`）会漏到业务代码里。

### 3.6 Delegation / 子 agent（super agent 参考点）

**职责**：主 agent 拆任务给子 agent，隔离上下文与工具集。

**关键文件**：`openhands-tools/openhands/tools/task/`（`definition.py` `impl.py` `manager.py`）、`openhands-tools/.../delegate/`（legacy）、`openhands-tools/.../child_conversation/`、`openhands-sdk/openhands/sdk/subagent/{load,schema,registry,scope}.py`。

现行委派工具是 `TaskTool`，schema 极简（真实定义）：

```python
class TaskAction(Action):
    """Schema for launching a sub-agent task."""
    description: str | None = Field(default=None,
        description="A short (3-5 word) description of the task.")
    prompt: str = Field(description="The task for the agent to perform.")
    subagent_type: str = Field(default="general-purpose",
        description="The type of specialized agent to use for this task.")
    resume: str | None = Field(default=None,
        description="Task ID of the task to resume from.")
```

子 agent 是**文件定义的**（`subagent/AGENTS.md` 里写得很细，以下为原文事实）：扫描 `{project}/.agents/agents/*.md`、`{project}/.openhands/agents/*.md`、`~/.agents/agents/*.md`、`~/.openhands/agents/*.md`；Markdown frontmatter 支持 `name` `description` `tools` `skills` `model`（`inherit` 表示复用父 LLM）`permission_mode`（`always_confirm|never_confirm|confirm_risky`）`condenser` `max_iteration_per_run` `max_budget_per_run` `hooks` `mcp_config`；**正文即 system prompt**。注册表"first registration wins"，优先级：显式注册 > 插件 > 项目文件 > 用户文件 > 内置。

隔离手段有三个真实存在的机制：

1. **工具作用域**：`SubAgentScope`，`TaskToolSet.create(..., sub_agent_scope=...)` 会过滤掉"父 agent 没有的工具"的子 agent，并在 description 里只列可用的（`_offered()` 里 `logger.info("Not offering sub-agent %r: it uses %s, which this agent does not have")`）。
2. **独立会话与持久化**：每个 task 有 `task_id`（`TaskObservation.task_id`），支持 `resume`；子会话的 `prompt_cache_key` 默认继承父会话以共享缓存分片（`LocalConversation` 的 `_prompt_cache_key` 注释："Sub-conversations set this to the parent's ID to share the same cache shard"）。
3. **工作区**：工具都是共享同一 workspace 的（并发注释明确"concurrent tools share the conversation object, filesystem, and working directory"）；`child_conversation` 与 `workflow` 工具提供更细的编排（未深入验证）。

`delegate` 工具本身已标 legacy：

```python
class DelegateAction(Action):
    """Legacy delegation action, deprecated since v1.60.0.

    Use TaskAction for new tasks. Retained to read stored events.
    """
    command: CommandLiteral = Field(
        description="The commands to run. Allowed options are: `spawn`, `delegate`.")
    ids: list[str] | None = Field(default=None, ...)
    tasks: dict[str, str] | None = Field(
        default=None,
        description=("Required parameter of `delegate` command. "
                     "Dictionary mapping sub-agent identifiers to task descriptions."))
```

**设计取舍**：delegation 不做成内核概念，而是**做成一个普通工具**——这是最值得抄的决策：新增 agent 类型只加 Markdown 文件，不改循环；同时"工具即能力边界"，作用域过滤天然可做。代价：**只有父子树，没有 DAG/依赖/聚合语义**，任务图与并行汇合要上层（automation、`workflow` 工具）自己补。

### 3.7 持久化与可观测

- **会话状态**：`conversation/state.py` 保存 `base_state.json`（agent 配置、工具 spec、client tools，是"resume 时的真源"）+ `EventLog`；`file_store`（`io.FileStore` / `LocalFileStore`）可替换成远端存储；`persistence_dir` 与 `conversation_id` 决定路径。事件是文件后端，`len()` 为 O(1)、注释提到"conversations can reach 30k+ events"，所以刻意避免 `list(state.events)` 物化。
- **恢复语义**：`LocalConversation(agent=None)` 即"从 base_state 恢复"，会重新注册持久化里的 client tool 类；`_copy_event_for_fork` 用于 fork 会话（排除 executor 之类运行期字段）。
- **可观测**：`observability/laminar.py`（`observe` / `record_tool_result` / `maybe_init_laminar`），每个 conversation 一个 root span，工具结果单独记录；Agent Server 侧有 `telemetry/`、`telemetry_types.py`、`logging_config.py`、`middleware.py`。`event/llm_completion_log.py` 与 `TokenEvent` 让 token/成本可追溯，`conversation_stats.py` 累计。
- **卡死/异常**：`stuck_detector.py`（阈值含 `action_observation` / `action_error` / `monologue` / `alternating_pattern`）、`event/error_classification.py`（`AGENT_OUTCOME`）、`ConversationErrorEvent` 分类错误。

### 3.8 多 LLM 抽象

`llm/` 包：`LLM`（Pydantic 配置对象，示例里就是 `model="litellm_proxy/openai/gpt-5.5"`，说明底层走 LiteLLM 命名空间）、`llm_registry.py`、`llm_profile_store.py`（`~/.openhands/profiles`）、`auth/openai.py`（订阅制登录）、`router/base.py` 的 `RouterLLM`（多模型路由）、`utils/model_prompt_spec.py`（按模型家族/变体选 prompt 片段）、`exceptions.py`（`LLMContextWindowExceedError`、`FunctionCallValidationError`、`LLMContentPolicyViolationError` 等分类异常）。消息模型自带 `reasoning_content` / `thinking_blocks` / `responses_reasoning_item`，说明同时兼容 OpenAI Responses、Anthropic thinking、以及各家 reasoning 字段。

**设计取舍**：把"模型差异"收敛成两个旋钮——prompt 片段（`PromptPreset` + `model_family` / `model_variant`）与异常分类（用于触发压缩/重试）；而不是给每家写 adapter。代价是所有差异处理都散在 `LLM` 与 prompt 里，Go 侧要自己重做一遍。

---

## 4. 关键设计模式总结

1. **事件溯源（append-only + 投影）**：写入只 append 不可变事件；读取用 `View` 应用 `Condensation` 墓碑。压缩不破坏审计，回放天然可用。
2. **Action/Observation 协议**：`Action`（意图，含 thought/security_risk）与 `Observation`（结果，含 error/content/to_llm_content）成对出现，二者都是 LLM 可见的序列化模型；事件是二者的载体。
3. **配置驱动的 agent**：`Agent` 是 frozen 配置对象（llm + tools + prompt 模板 + condenser + critic），行为差异靠"配置 + Markdown 定义 + prompt 注册表（`PromptPreset.DEFAULT/PLANNING`）+ SOUL.md 身份文件"，而不是子类爆炸。
4. **能力即工具（含 agent 自己）**：delegation、ask_user、task_tracker、workflow、skills 全是工具；新增编排语义不需要动内核。
5. **Condenser 链**：`NoOp` → `LLMSummarizing` → `Pipeline` 可组合，软/硬触发分离，失败有降级路径（跳过 / hard reset）。
6. **小接口 + 大实现**：`BaseWorkspace` 只有 5 个方法，`CondenserBase` 只有 1 个核心方法（`condense(view)`，从 README 与实现推知）；复杂度集中在少数几个大文件里，接口面很窄。
7. **单点收口**：所有事件都过 `LocalConversation` 的默认 callback（注释称"Single chokepoint: stamps parent_id"），因此树结构、持久化、可视化、hook 都在一个地方落地。

---

## 5. 优点 / 局限

**优点**

1. **事件溯源与压缩解耦得很干净**：`Condensation` 当墓碑、`View` 做投影，使得"能压缩"和"能回放"同时成立，这在自己的 harness 里很难得。
2. **工具协议可测试、可生成**：Action/Observation 是 Pydantic 模型，一份定义同时产出 schema、校验、UI 渲染、事件；`ToolAnnotations` 还带 `destructiveHint` 这类语义位，可直接驱动审批策略。
3. **沙箱抽象极小**（5 方法 + pause/resume），本地/容器/远端同构，替换成本低。
4. **多 agent 不需要动内核**：`TaskTool` + Markdown 子 agent 定义 + `SubAgentScope` 工具作用域，加"角色"是加文件而不是改代码。
5. **压缩策略把成本算进去了**：明确"压缩会摧毁 prompt cache，所以定期压更便宜"，并区分软/硬触发，工程味很足。
6. **可观测与恢复是真做的**：每会话 root span、tool result 记录、`base_state.json` 真源、30k+ 事件的 O(1) len、resume 时重建 client tool。

**局限**

1. **仓库被切成 4 个，追溯成本高**：主仓只有 TS 外壳，Python 内核在另一仓，协议契约在第三仓、调度在第四仓；读一个行为要跨仓跳转。
2. **压缩会漂移**：前半段被摘要、摘要在下次再被摘要；对"必须记住早期细节"的长任务（大重构、跨文件契约）必然丢信息。
3. **工具并发默认 1**，代码注释自己承认 >1 时共享 filesystem/cwd 会 race——并行工具在它这里不是"能用的能力"，只是"可以打开的开关"。
4. **`LocalConversation` 单文件 181KB**，插件/MCP/skills/hooks/ACP/预算/密钥/可视化/持久化全在一处；这恰恰是"要抄架构、不要抄实现"的典型。
5. **没有任务图**：delegation 是父子树 + `task_id` + `resume`，没有依赖、没有 fan-in 聚合、没有失败重试策略；`task_tracker` 只是给模型看的 checklist。
6. **安全靠"确认"而不是"限制"**：workspace 没有配额/路径白名单，`security/analyzer` + `confirmation_policy` 在动作前问人；无人值守场景下这层很薄。

---

## 6. 对 Go 自研 Harness 的借鉴点

### 6.1 机制 → 六层映射

| 你的分层 | OpenHands 对应机制（真实） | 结论 | 理由与 Go 落地建议 |
| --- | --- | --- | --- |
| ① 执行循环与任务编排（拆分/跟踪/协作，TOT·ReAct·COT） | `LocalConversation.run()` 驱动 `Agent`，一轮＝一次 LLM + 一批 tool call（`_ActionBatch`）；`max_iteration_per_run=500`、`max_budget_per_run`、`stuck_detector`；`TaskTool`+子 agent；`CriticMixin` 实时评判 | **改造借鉴** | 循环骨架（批对象、finish 截断、卡死检测、预算）直接抄；TOT/并行分支不要抄——它没有 DAG。Go：`type Step struct{ In []Event; Out []Event }`，用 `for i:=0;i<maxIter;i++ { step() }` + `context.Context` 做取消，`select` 处理用户打断事件。 |
| ② 上下文工程（提示词、信息管理） | prompt 注册表：`PromptPreset.DEFAULT/PLANNING`、`PromptContext` 分段（`static` / dynamic 两块，dynamic 不带 cache marker 以复用静态前缀缓存）、`SOUL.md` 身份、`AgentContext(skills/system_message_suffix)`、按 `model_family/model_variant` 选片段 | **直接借鉴** | "静态段+动态段分离，只有静态段参与 prefix cache"是能省钱的硬设计。Go：`type PromptSection interface{ Name() string; Render(ctx PromptCtx) string }`，`static := join(sections[:k])`、`dynamic := join(sections[k:])`，用 `text/template`，把 section 顺序做成可配置数组。 |
| ③ 工具执行与编排（工具 + 上下文压缩） | `ToolDefinition[Action,Observation]` + `register_tool` + `executor`；MCP 工具 `MCPToolDefinition`；`ClientToolSpec` 让前端执行并回 ack；`Condenser`（NoOp/LLMSummarizing/Pipeline） | **直接借鉴** | 工具＝`schema + executor + annotations`，schema 与描述都是运行时生成。Go：`type Tool[In, Out any] interface{ Name() string; Schema() json.RawMessage; Execute(ctx, In) (Out, error); Annotations() Annotations }`；泛型接口在 Go 里可行，但注册表要存 `any` 再断言。压缩抄"软触发跳过 / 硬触发全量重置"两级兜底。 |
| ④ 记忆系统（短期/长期/会话） | 短期＝`EventLog` + `View`；长期＝两层 `MEMORY.md`（user + project，6000 字符预算，按行截断保尾部）；会话＝`base_state.json` + 事件文件 | **改造借鉴** | 事件日志当短期记忆（有据）、文件当长期记忆（简单可靠）都值得抄；但"靠 agent 自觉维护 MEMORY.md"质量不可控。Go：`type Memory interface{ Recall(ctx, query) ([]Snippet, error); Remember(ctx, s Snippet) error }`，长期记忆加一层结构化检索（SQLite FTS 或向量），预算截断抄它的"保尾部"。 |
| ⑤ 沙箱 | `BaseWorkspace`：`execute_command` / `file_upload` / `file_download` / `git_changes` / `git_diff` + `pause` / `resume`；本地 = `LocalWorkspace`，远端 = Agent Server（REST + WebSocket） | **直接借鉴（接口），不借鉴（安全模型）** | 5 方法接口是极好的最小契约；但无配额/无白名单。Go：`type Workspace interface { Exec(ctx, cmd string, opt ExecOpt) (Result, error); Upload/Download; GitDiff() (Diff, error); Pause/Resume() error }`，另加 `WithQuota`、`WithPathPolicy` 装饰器；容器实现用 `docker exec` 或独立 worker 进程。 |
| ⑥ 记录层（审计/日志） | 事件即审计（frozen + 单调 append + `parent_id` 树）；`observability/laminar` root span + `record_tool_result`；`TokenEvent`/`LLMCompletionLogEvent`/`conversation_stats` | **直接借鉴** | "审计记录＝事件日志本身，日志不是另一套格式"最省事。Go：`type EventStore interface{ Append(ctx, Event) (Seq, error); Range(from Seq, fn func(Event) error) error }` + 一个 `observability` 装饰器把同一条事件同时写 OTel span。 |
| 超级 agent 专项 | `TaskTool` + `subagent/*.md`（frontmatter 声明 tools/skills/model/permission_mode）+ `SubAgentScope` 作用域 + 共享 `prompt_cache_key` | **改造借鉴** | "子 agent＝文件定义 + 工具即委派"直接抄；它缺的 DAG/依赖/汇总要自己补。Go：`type SubAgentSpec struct{ Name, Prompt string; Tools []string; Model string }`，`type Scheduler interface{ Dispatch(ctx, Task) (Result, error) }`，用 `errgroup` + 有界 worker pool 做 fan-out/fan-in，结果写回父事件日志形成树。 |

### 6.2 三条最容易踩的坑（来自它的真实代码）

1. **不要把 delegation 做成内核特例**——OpenHands 把它做成普通工具（`TaskTool`），才能"加角色＝加文件"；如果你在循环里 `if isSubAgent {...}`，后面一定失控。
2. **不要让"压缩"和"日志"用同一份可变结构**——它是 logging append + projection；如果你直接截断 `[]Message`，就永久丢审计。
3. **不要一开始就开工具并发**——它的默认值是 1 且注释警告共享 cwd 会 race；并发应该在 workspace 层做隔离（每 agent 一个 worktree/副本）之后再打开。

---

## 7. 关键源码索引

| 路径（`OpenHands/software-agent-sdk`，除注明外） | 说明 |
| --- | --- |
| `openhands-sdk/openhands/sdk/event/base.py` | `Event` 基类（frozen、id/timestamp/source/parent_id）与事件→消息投影 `events_to_messages` |
| `openhands-sdk/openhands/sdk/event/condenser.py` | `Condensation` / `CondensationRequest` 墓碑事件 |
| `openhands-sdk/openhands/sdk/event/llm_convertible/` | 可转 LLM 消息的事件族（Action/Observation/Message/SystemPrompt 等） |
| `openhands-sdk/openhands/sdk/conversation/impl/local_conversation.py` | 本地会话主实现（181KB）：run 循环装配、插件/MCP/skills/hooks、预算、持久化 |
| `openhands-sdk/openhands/sdk/conversation/impl/remote_conversation.py` | 远端会话（连 Agent Server，86KB） |
| `openhands-sdk/openhands/sdk/conversation/event_store.py` | `EventLog` 追加式文件后端与事件读取 |
| `openhands-sdk/openhands/sdk/conversation/state.py` | `ConversationState` 与 `base_state.json` 真源、恢复语义 |
| `openhands-sdk/openhands/sdk/conversation/stuck_detector.py` | 卡死检测（四种重复模式阈值） |
| `openhands-sdk/openhands/sdk/agent/base.py` | `AgentBase`：llm/tools/condenser/critic/prompt 装配、SOUL.md 加载 |
| `openhands-sdk/openhands/sdk/agent/agent.py` | `Agent`：`_ActionBatch`（finish 截断、hook 拦截、批执行、emit、finalize） |
| `openhands-sdk/openhands/sdk/agent/parallel_executor.py` | 单步内工具并发执行器 |
| `openhands-sdk/openhands/sdk/context/condenser/README.md` | 压缩策略的一手设计说明（软/硬触发、View、墓碑） |
| `openhands-sdk/openhands/sdk/context/condenser/llm_summarizing_condenser.py` | LLM 摘要压缩器与 `hard_context_reset` |
| `openhands-sdk/openhands/sdk/context/memory.py` | 两层 `MEMORY.md` 记忆加载与 6000 字符预算截断 |
| `openhands-sdk/openhands/sdk/tool/tool.py` | `ToolDefinition` / `Action` / `Observation` / 注册与描述装配 |
| `openhands-sdk/openhands/sdk/workspace/base.py` | `BaseWorkspace` 沙箱契约（5 抽象方法 + pause/resume） |
| `openhands-sdk/openhands/sdk/subagent/AGENTS.md` | 文件式子 agent 的发现、优先级、frontmatter schema（一手设计文档） |
| `openhands-tools/openhands/tools/task/definition.py` | `TaskAction` / `TaskObservation` / `TaskToolSet` 与动态工具描述 |
| `openhands-tools/openhands/tools/task/manager.py` | `TaskManager`：子任务生命周期、确认回调、作用域（20KB） |
| `openhands-agent-server/openhands/agent_server/` | FastAPI 路由层：`bash_router` `file_router` `event_router` `conversation_router` `session_socket` `conversation_lease` `storage/` `telemetry/` |
| `OpenHands/OpenHands`：`README.md` + `src/` + `electron/` + `config/` | Agent Canvas 外壳：多 backend 切换、ACP 接入、Automation、agent-server 版本 pin |

---

### 附：本次未能验证的部分

- 当前主仓是否仍保留任何 Python 代码（顶层目录中未见 `openhands/`，但未逐个目录遍历确认）。
- `AgentBase.step()` 的完整方法体（`agent/base.py` 页面在 4 万字节处被截断，只读到 `init_state` 与字段定义）。
- `LocalConversation.run()` 的循环主体（同文件过大，只读到构造与默认 callback）。
- SWE-bench / 其它 benchmark 的具体分数。
- `workflow` 工具与 `child_conversation` 的编排语义（仅列表层面确认存在）。
