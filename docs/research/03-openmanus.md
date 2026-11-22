# OpenManus 架构分析（FoundationAgents/OpenManus）

> 基准：`main` 分支 HEAD `3309bf4`（2026-08-16）；抓取日期 2026-11-22。
> 代码片段均取自 `https://github.com/FoundationAgents/OpenManus/raw/main/<path>` 真实文件，未改写；历史对比另取 2025-03-31 的 `f616c5d`。

## 1. 项目概况

| 项 | 内容 |
| --- | --- |
| 仓库 | `FoundationAgents/OpenManus`（原 `mannaandpoem/OpenManus`，已迁组织号） |
| Stars | **59,005**（抓取日期 2026-11-22）；Forks 10,227；Open Issues 443 |
| License | MIT |
| 语言 | Python 3.12（pydantic 2.10 / openai 1.66 / mcp 1.5 / docker 7.1 / tiktoken） |
| 最近提交 | `3309bf4` 2026-08-16；仓库 `pushed_at` 2026-11-02 |
| 定位 | 「Manus 风格通用 Agent 的最小可读实现」：Agent 循环 + 工具调用 + 规划 Flow + MCP + 沙箱，追求可读可改而非生产完备 |
| 与 Manus | 闭源 Manus 的开源等价物（README："Manus is incredible, but OpenManus can achieve any idea without an Invite Code"），团队来自 MetaGPT，原型 3 小时上线，有 Zenodo DOI |
| 与 OWL | **无代码关系**。README 未提及 OWL；OWL 出自 CAMEL-AI，是同期平行实现。本仓库衍生品是 `OpenManus-RL` |
| 是否活跃 | 活跃但放缓：2026 年主要修依赖与 MCP/Daytona 接线，Agent 抽象基本冻结（`base.py`/`toolcall.py` 与 2025-03 版本几乎一致） |

价值不在功能全，而在**分层干净、全文可读**，最适合做 Go Harness 的结构对照样本。

## 2. 整体架构

### 2.1 `app/` 真实目录（GitHub tree API 抓取）

```text
OpenManus/
├── app/
│   ├── agent/                 # 一层一个文件，继承链清晰
│   │   ├── base.py            # BaseAgent：状态机 + memory + run 循环 + stuck 检测
│   │   ├── react.py           # ReActAgent：think/act/step
│   │   ├── toolcall.py        # ToolCallAgent：tool_calls 解析 + 分发 + 终止工具
│   │   ├── manus.py           # Manus：默认工具组 + MCP 接入（入口 agent）
│   │   ├── sandbox_agent.py   # SandboxManus：Daytona 沙箱版
│   │   ├── mcp.py             # MCPAgent：一个 MCP server = 一个 agent
│   │   ├── browser.py         # BrowserAgent + BrowserContextHelper
│   │   ├── data_analysis.py swe.py
│   ├── flow/                  # 仅 3 个文件
│   │   ├── base.py            # BaseFlow：agents 字典 + primary_agent
│   │   ├── planning.py        # PlanningFlow：唯一实现的编排流程
│   │   └── flow_factory.py    # FlowType.PLANNING -> PlanningFlow
│   ├── tool/                  # base / tool_collection / planning / mcp / terminate
│   │   ├── bash.py python_execute.py str_replace_editor.py ask_human.py
│   │   ├── web_search.py crawl4ai.py computer_use_tool.py
│   │   ├── search/            # baidu / bing / duckduckgo / google
│   │   ├── sandbox/           # sb_browser_tool / sb_files_tool / sb_shell_tool / sb_vision_tool
│   │   └── chart_visualization/
│   ├── prompt/                # 每 agent 一个 .py 常量：manus toolcall planning mcp browser ...
│   ├── sandbox/               # client.py（Base/LocalSandboxClient + 全局单例）+ core/（DockerSandbox）
│   ├── daytona/               # 另一套远端沙箱 + tool_base.py
│   ├── mcp/server.py          # 反向：把工具暴露成 MCP server
│   ├── schema.py              # Message / ToolCall / Memory / AgentState / ToolChoice
│   ├── config.py llm.py logger.py exceptions.py bedrock.py utils/
├── config/                    # config.example.toml + 8 厂商变体 + mcp.example.json
├── protocol/a2a/app/          # agent.py / agent_executor.py / main.py（A2A 远程服务化）
├── examples/ tests/
├── main.py run_flow.py run_mcp.py run_mcp_server.py sandbox_main.py
```

两个与常见印象不符的事实：

1. **没有 `app/memory/`**，`Memory` 类写在 `app/schema.py` 里（与 `Message` 同文件），只有 6 个方法。
2. **没有 `add_sub_agent` / `available_agents`**：在 main 与 `f616c5d` 的 `base.py`、`manus.py` 全文均检索不到。super agent 能力由 **Flow 多 agent 编排 + MCP 工具热插拔 + A2A 远程代理** 拼成（见 3.4）。

### 2.2 分层关系

```mermaid
graph TD
    UI[main.py 或 run_flow.py] --> FLOW[BaseFlow]
    FLOW --> PF[PlanningFlow]
    PF --> PT[PlanningTool 计划状态机]
    PF --> AG1[Manus]
    PF --> AG3[MCPAgent]
    AG1 --> TC[ToolCallAgent]
    AG3 --> TC
    TC --> RA[ReActAgent] --> BA[BaseAgent]
    BA --> MEM[Memory 消息栈]
    BA --> LLM[LLM 单例]
    BA --> SB[SANDBOX_CLIENT]
    TC --> TOOLS[ToolCollection]
    TOOLS --> LOCAL[本地工具 Bash PythonExecute StrReplaceEditor Terminate]
    TOOLS --> MCPTOOL[MCPClientTool 远端代理]
    LLM --> PROMPT[app prompt 常量]
    SB --> DOCKER[DockerSandbox 或 Daytona]
```

## 3. 核心模块逐个拆解

### 3.1 Agent 继承链：四层，每层只加一件事

| 层 | 文件 | 新增能力 | 默认值 |
| --- | --- | --- | --- |
| `BaseAgent` | `app/agent/base.py` | Pydantic 基座、`state` 状态机、`memory`、`llm`、`run()` 主循环、stuck 检测、sandbox 清理 | `max_steps=10` |
| `ReActAgent` | `app/agent/react.py` | 定义 `think() -> bool` / `act() -> str`，`step() = think + act` | — |
| `ToolCallAgent` | `app/agent/toolcall.py` | `ask_tool` 产出 `tool_calls`、逐个分发入栈、`ToolChoice` 三态、特殊工具改状态、`max_observe` 截断 | `max_steps=30` |
| `Manus` | `app/agent/manus.py` | 默认工具组、`max_observe=10000`、MCP 连接与工具挂载、`create()` 异步工厂 | `max_steps=20` |

`ReActAgent` 全文 30 行，只做三件事：

```python
# app/agent/react.py
class ReActAgent(BaseAgent, ABC):
    llm: Optional[LLM] = Field(default_factory=LLM)
    memory: Memory = Field(default_factory=Memory)
    state: AgentState = AgentState.IDLE
    max_steps: int = 10
    current_step: int = 0

    @abstractmethod
    async def think(self) -> bool: ...
    @abstractmethod
    async def act(self) -> str: ...

    async def step(self) -> str:
        """Execute a single step: think and act."""
        should_act = await self.think()
        if not should_act:
            return "Thinking complete - no action needed"
        return await self.act()
```

`BaseAgent.run()` 把预算、状态、stuck、收尾四件事固定住：

```python
# app/agent/base.py
async def run(self, request: Optional[str] = None) -> str:
    if self.state != AgentState.IDLE:
        raise RuntimeError(f"Cannot run agent from state: {self.state}")
    if request:
        self.update_memory("user", request)

    results: List[str] = []
    async with self.state_context(AgentState.RUNNING):
        while (self.current_step < self.max_steps
               and self.state != AgentState.FINISHED):
            self.current_step += 1
            step_result = await self.step()
            if self.is_stuck():
                self.handle_stuck_state()
            results.append(f"Step {self.current_step}: {step_result}")

        if self.current_step >= self.max_steps:
            self.current_step = 0
            self.state = AgentState.IDLE
            results.append(f"Terminated: Reached max steps ({self.max_steps})")
    await SANDBOX_CLIENT.cleanup()
    return "\n".join(results) if results else "No steps executed"
```

取舍与坑：① `state_context` 异常时置 `ERROR`、`finally` 恢复**进入前**状态，故 `FINISHED` 不残留、`run()` 可重入；但 `current_step` **只在撞 max_steps 分支归零**，同实例第二次 `run()` 只剩残余预算（`PlanningFlow` 每步都调 `executor.run()`，这是最隐蔽的行为）。② `is_stuck()` 判据是"最后一条 assistant 内容在历史中出现 ≥ `duplicate_threshold`(2) 次"，处置只是往 `next_step_prompt` 前拼一句"别重复"，提示词层面的软干预，不重试不回滚。③ `SANDBOX_CLIENT.cleanup()` 写死在 `run()` 末尾而沙箱是全局单例：多 agent 串行时任意一个跑完都会清掉。

### 3.2 执行循环：think 造 messages，act 分发，step 累积 memory

```python
# app/agent/toolcall.py（节选）
async def think(self) -> bool:
    if self.next_step_prompt:
        self.messages += [Message.user_message(self.next_step_prompt)]

    response = await self.llm.ask_tool(
        messages=self.messages,
        system_msgs=([Message.system_message(self.system_prompt)]
                     if self.system_prompt else None),
        tools=self.available_tools.to_params(),
        tool_choice=self.tool_choices,
    )
    # TokenLimitExceeded 特判：写一条 assistant 说明后 state=FINISHED 并 return False
    self.tool_calls = tool_calls = response.tool_calls if response else []
    content = response.content if response and response.content else ""

    assistant_msg = (Message.from_tool_calls(content=content, tool_calls=self.tool_calls)
                     if self.tool_calls else Message.assistant_message(content))
    self.memory.add_message(assistant_msg)
    return bool(self.tool_calls)
```

`act()` 是纯分发 + 入栈，顺序执行、无并发（`for command in self.tool_calls` 逐个 `await`），工具输出按 `max_observe` 字符截断，图片结果另作 user 消息追加：

```python
# app/agent/toolcall.py（act 的循环体节选）
    results, image_messages = [], []
    for command in self.tool_calls:
        self._current_base64_image = None
        result = await self.execute_tool(command)
        if self.max_observe:
            result = result[: self.max_observe]
        self.memory.add_message(Message.tool_message(
            content=result, tool_call_id=command.id, name=command.function.name))
        if self._current_base64_image:
            image_messages.append(Message.user_message(
                content=f"Image returned by {command.function.name}:",
                base64_image=self._current_base64_image))
        results.append(result)
```

三个要点：① **system 消息不进 memory**，每步临时拼在 `system_msgs` 参数里（`llm.ask_tool` 内部做 `system_msgs + messages`）——memory 全是事实，但无法审计"当时用的哪版系统提示词"；② **`next_step_prompt` 每步都作为一条 user 消息入栈**，Manus 默认 20 步就积 20 条一模一样的消息，代码里没有去重；③ `ToolChoice` 三态（`none`/`auto`/`required`）都在 think 里分支，`required` 且模型没给工具时 think 返回 True，让 act 抛 `ValueError(TOOL_CALL_REQUIRED)`，形成硬约束。

异常与重试责任划分清晰：`LLM` 层用 `@retry(wait_random_exponential, stop_after_attempt(6))` 兜网络/限流，但 `TokenLimitExceeded` 不在重试类型里，被包成 `RetryError` 后在 think 里用 `e.__cause__` 反查；`execute_tool` 把工具错误**转成文本**喂回模型（JSON 解析失败、未知工具、任意异常都返回 `Error: ...`）；`ToolCollection.execute` 只把 `ToolError` 转 `ToolFailure`；`run()` 不捕获 step 异常，沿 `state_context` 冒泡。

### 3.3 Flow 层：一个真实现，但状态机完整

`BaseFlow` 极薄：`agents: Dict[str, BaseAgent]` + `primary_agent` + `add_agent`，构造函数把单 agent / 列表 / 字典统一成字典（`{"default": agent}` 或 `agent_0..n`）。`flow_factory.py` 里 `FlowType` **只有 `PLANNING`**——没有 ReactFlow，网上教程提到的 `ReactFlow` 本仓库不存在。

`PlanningFlow.execute()` 的真实结构：

```text
_create_initial_plan(request)          # flow 自己的 LLM + PlanningTool 生成计划
while True:
   _get_current_step_info()            # 找首个 not_started/in_progress 步骤并置 in_progress
   get_executor(step_type)             # 按步骤文本里的 [TAG] 选 agent
   _execute_step(executor, info)       # plan 全文塞进 prompt，调 executor.run()
   _mark_step_completed()              # 成功后标 completed
   if executor.state == FINISHED: break
_finalize_plan()                       # 再用 LLM 生成总结
```

状态机四态 + 四个渲染标记（`app/flow/planning.py` 的 `PlanStepStatus`）：

```python
class PlanStepStatus(str, Enum):
    NOT_STARTED = "not_started"; IN_PROGRESS = "in_progress"
    COMPLETED = "completed";     BLOCKED = "blocked"

    @classmethod
    def get_status_marks(cls) -> Dict[str, str]:
        return {cls.COMPLETED.value: "[✓]", cls.IN_PROGRESS.value: "[→]",
                cls.BLOCKED.value: "[!]", cls.NOT_STARTED.value: "[ ]"}
```

**"计划是工具，不是框架对象"** 是最聪明的取舍：计划被做成 agent 可通过 function call 操作的数据结构，只有 7 个命令。

```python
# app/tool/planning.py（节选）
class PlanningTool(BaseTool):
    name: str = "planning"
    parameters: dict = {
        "type": "object",
        "properties": {
            "command": {"enum": ["create", "update", "list", "get",
                                 "set_active", "mark_step", "delete"], "type": "string"},
            "plan_id": {"type": "string"}, "title": {"type": "string"},
            "steps": {"type": "array", "items": {"type": "string"}},
            "step_index": {"type": "integer"},
            "step_status": {"enum": ["not_started", "in_progress",
                                     "completed", "blocked"], "type": "string"},
            "step_notes": {"type": "string"},
        },
        "required": ["command"], "additionalProperties": False,
    }
    plans: dict = {}                        # plan_id -> plan
    _current_plan_id: Optional[str] = None  # 当前激活计划
```

计划是纯 dict：`{plan_id, title, steps, step_statuses, step_notes}`；`update` 时按"同位置且文本相同"保留旧状态。**关键缺陷：没有任何持久化**——没写 `plan.json`，没有 save/load 命令，进程退出计划即丢，不能断点续跑。步骤→agent 路由靠步骤文本里的方括号标签（`re.search(r"\[([A-Z_]+)\]", step)`），多 agent 时 `_create_initial_plan()` 会把 agent 名单与 description 告诉模型并要求写 `[agent_name]`；建计划失败时静默生成 "Analyze request / Execute task / Verify results" 三步假计划。

### 3.4 「sub-agent 动态挂载」的真相：三层替代方案

> **结论：OpenManus（main 与 2025-03 版本）都没有 `Manus.add_sub_agent()` / `available_agents` 这类"主 agent 内嵌子 agent 池"。** `BaseAgent` 字段只有 `name/description/system_prompt/next_step_prompt/llm/memory/state/max_steps/current_step/duplicate_threshold`；`Manus` 只有 `mcp_clients/available_tools/connected_servers/special_tool_names`。流传的 "add_sub_agent" 来自社区 fork 或其他复刻项目，不在上游主干。

**(1) Flow 层：多 agent 实例 + 步骤级路由（唯一真正的多 agent 协作）**

```python
# run_flow.py
agents = {"manus": Manus()}
if config.run_flow_config.use_data_analysis_agent:
    agents["data_analysis"] = DataAnalysis()
flow = FlowFactory.create_flow(flow_type=FlowType.PLANNING, agents=agents)
result = await asyncio.wait_for(flow.execute(prompt), timeout=3600)
```

agents 是**同级兄弟**，`PlanningFlow` 当调度器；主/子是流程意义而非对象关系；**memory 天然隔离**（每个 agent 是独立 Pydantic 实例，各持 `Memory`，Flow 不共享不合并）；**回传只有字符串一条通道**，子 agent 的思维过程不回流父上下文。

```python
# app/flow/planning.py（节选）
step_prompt = f"""
        CURRENT PLAN STATUS:
        {plan_status}

        YOUR CURRENT TASK:
        You are now working on step {self.current_step_index}: "{step_text}"

        Please only execute this current step using the appropriate tools. When you're done, provide a summary of what you accomplished.
        """
try:
    step_result = await executor.run(step_prompt)
    await self._mark_step_completed()
    return step_result
except Exception as e:
    return f"Error executing step {self.current_step_index}: {str(e)}"
```

这就是"上下文通过 prompt 传、隔离靠新建实例天然获得、回传靠返回值"的经典做法；代价是子 agent 的中间 observation 全丢，父层只能看计划状态 + 每步结果文本。

**(2) 工具层：MCP 热插拔——真正的"运行时挂载"**

Manus 首次 think 时惰性连 MCP，把远端工具动态加进 `available_tools`，连不上只记日志不阻断启动：

```python
# app/agent/manus.py（节选）
async def think(self) -> bool:
    if not self._initialized:
        await self.initialize_mcp_servers()
        self._initialized = True
    return await super().think()

async def connect_mcp_server(self, ...):
    new_tools = [t for t in self.mcp_clients.tools if t.server_id == server_id]
    self.available_tools.add_tools(*new_tools)
    instructions = self.mcp_clients.server_instructions.get(server_id or server_url)
    if instructions and (server_id or server_url) not in self.mcp_instruction_servers:
        self.memory.add_message(Message.system_message(
            f"MCP server instructions:\n{instructions}"))
        self.mcp_instruction_servers.add(server_id or server_url)
```

三个值得抄的细节：① 工具名加前缀 `mcp_{server_id}_{name}` 并经 `_sanitize_tool_name()` 正则清洗 + 64 字符截断，内置 browser-use 传 `tool_name_prefix=False` 保留原名，避免与本地工具撞名；② server 的 instructions 以 **system 消息注入 memory 一次**、用集合去重——挂载能力时同步行为约定；③ `disconnect` 时剔除 `isinstance(tool, MCPClientTool)` 再重建，绕开 `ToolCollection.add_tool` 同名静默跳过导致的脏状态。

**(3) Agent 层：`MCPAgent` = 一个远端 server 就是一个 agent 躯壳**

`available_tools` 直接指向 `MCPClients` 本体（不拷贝），远端工具变化即能力变化；每 5 步 diff schema 并把增删写成 system 消息，server 消失即自终止：

```python
# app/agent/mcp.py（节选，stdio 分支）
    if self.connection_type == "stdio":
        await self.mcp_clients.connect_stdio(command=command, args=args or [],
            server_id=server_id, tool_name_prefix=tool_name_prefix)
    self.available_tools = self.mcp_clients
    await self._refresh_tools()
    self.memory.add_message(Message.system_message(
        f"{self.system_prompt}\n\nAvailable MCP tools: {', '.join(self.mcp_clients.tool_map)}"))

async def think(self) -> bool:
    if not self.mcp_clients.sessions or not self.mcp_clients.tool_map:
        self.state = AgentState.FINISHED   # server 没了就收摊
        return False
    if self.current_step % self._refresh_tools_interval == 0:  # 每 5 步
        await self._refresh_tools()
    return await super().think()
```

**(4) 跨进程：A2A 让它成为"可被调度的一方"**——`protocol/a2a/app/agent_executor.py` 的 `ManusExecutor.execute()` 调 `await self.agent.invoke(query, context.context_id)`，结果包成 `TextPart` artifact 入队。"OpenManus 当子 agent 被别人调度"走的是 **A2A 协议而非内部 API**，反而更可移植。

**小结**：OpenManus 用"没有子 agent 对象"证明了 super agent 最小内核只需三样：① 可被 LLM 编辑的计划状态机；② 每执行体独立 memory + prompt 注入任务上下文；③ 返回值文本 + 状态码回传。真正值钱的"挂载"在工具层，不在 agent 层。

### 3.5 工具系统：BaseTool / ToolResult / ToolCollection / MCP

```python
# app/tool/base.py（节选）
class ToolResult(BaseModel):
    output: Any = Field(default=None); error: Optional[str] = Field(default=None)
    base64_image: Optional[str] = Field(default=None); system: Optional[str] = Field(default=None)

    def __bool__(self):   # 任一字段非空即视为有结果
        return any(getattr(self, field) for field in self.__fields__)

class BaseTool(ABC, BaseModel):
    name: str
    description: str
    parameters: Optional[dict] = None      # 手写 JSON Schema，OpenAI 格式

    async def __call__(self, **kwargs) -> Any:
        return await self.execute(**kwargs)

    def to_param(self) -> Dict:            # 唯一协议出口
        return {"type": "function", "function": {
            "name": self.name, "description": self.description,
            "parameters": self.parameters}}
```

`ToolResult.__add__` 支持同字段拼接（`base64_image` 冲突即报错）；`__bool__` 用"任一字段非空"判定，所以 `ToolResult(output="")` 是 falsy，act 会走 "completed with no output" 分支。文件里还有大段被注释掉的旧设计（`_schemas`、装饰器注册多方法工具），说明曾想做"一类多工具"、最后收敛为"一类一工具"。`ToolCollection` 是薄包装，两个坑：`execute` 只兜 `ToolError`；`add_tool` 同名**静默跳过**只 warn。MCP 接入靠 `MCPClientTool` 继承 `BaseTool` 但重写 execute 转发 `session.call_tool`（`TextContent` 拼字符串、`ImageContent` 取 data 放 `base64_image`），`MCPClients` 继承 `ToolCollection`，用 `AsyncExitStack` 管 SSE/stdio 会话。

### 3.6 Memory：一个 list 加一个上限

```python
# app/schema.py（节选）
class Memory(BaseModel):
    messages: List[Message] = Field(default_factory=list)
    max_messages: int = Field(default=100)

    def add_message(self, message: Message) -> None:
        self.messages.append(message)
        if len(self.messages) > self.max_messages:
            self.messages = self.messages[-self.max_messages:]

    def add_messages(self, messages: List[Message]) -> None:
        self.messages.extend(messages)
        if len(self.messages) > self.max_messages:
            self.messages = self.messages[-self.max_messages:]
```

**淘汰策略是"从头砍"**：`messages[-100:]` 直接丢最早的（往往是原始任务与初始上下文）；20 步 × 每步若干条 ≈ 100+ 条，长任务几乎必然触发且**静默无日志**。角色四态 `system/user/assistant/tool`，tool 结果必须带 `tool_call_id` + `name` 否则协议非法，图片结果以 **user 消息**（带 `base64_image`）单独追加。**token 计数不在 Memory 而在 LLM**：`TokenCounter` 用 tiktoken（未命中回落 `cl100k_base`），支持文本 / 图片（low=85、512px tile 累加 170）/ tool_calls 三项；`max_input_tokens` 是**跨请求累计预算**而非单次窗口。

### 3.7 沙箱：两套并行、接口只有一个实现

| 抽象 | 位置 | 说明 |
| --- | --- | --- |
| `BaseSandboxClient` | `app/sandbox/client.py` | 7 个抽象方法：`create / run_command / copy_from / copy_to / read_file / write_file / cleanup` |
| `LocalSandboxClient` | 同上 | **唯一实现**，内部持有 `DockerSandbox`——"Local"指本地起 Docker，不是无沙箱 |
| `DockerSandbox` | `app/sandbox/core/sandbox.py` | 容器生命周期、资源限制、文件拷贝 |
| `SANDBOX_CLIENT` | 同上模块级单例 | `create_sandbox_client()` 全局共享 |
| Daytona | `app/daytona/` | 另一套远端沙箱，被 `SandboxManus` 使用，附 VNC/网站预览链接 |
| E2B | **不存在** | `requirements.txt` 无 e2b 依赖，代码无引用 |

切换方式：`[sandbox] use_sandbox=false / image="python:3.12-slim" / work_dir="/workspace" / memory_limit="512m" / cpu_limit=1.0 / timeout=300 / network_enabled=false`；换 Daytona 则整条路线走 `SandboxManus` + `sandbox_main.py`。**没有按工具粒度切换沙箱的机制**，是全局单例的后果。

### 3.8 Prompt 组织：常量文件化，不是模板引擎

`app/prompt/*.py` 每 agent 一个模块，导出 `SYSTEM_PROMPT` / `NEXT_STEP_PROMPT` 常量（planning 多 `PLANNING_SYSTEM_PROMPT`，mcp 多 `TOOL_ERROR_PROMPT` / `MULTIMEDIA_RESPONSE_PROMPT`）。是 Python 字符串而非 `.md`，没有 Jinja，唯一变量替换是 `str.format()`：

```python
# app/prompt/manus.py（全文）
SYSTEM_PROMPT = (
    "You are OpenManus, an all-capable AI assistant, aimed at solving any task presented by the user. ..."
    "The initial directory is: {directory}"
)
NEXT_STEP_PROMPT = """
Based on user needs, proactively select the most appropriate tool or combination of tools. ...
If you want to stop the interaction at any point, use the `terminate` tool/function call.
"""
```

拼装点两处：① `think()` 里 `system_msgs=[Message.system_message(self.system_prompt)]`（每步重拼、不进 memory）；② 子类覆盖 `system_prompt = SYSTEM_PROMPT.format(directory=config.workspace_root)`——**类属性在定义期就 format 完**，workspace 路径运行时改不了。`BrowserContextHelper.format_next_step_prompt()` 是唯一"动态 prompt"：把 URL/标题/像素偏移 format 进去、截图塞 memory，用完还原 `next_step_prompt`。

### 3.9 LLM、配置、日志

- **LLM**：`__new__` 用 `_instances` 按 `config_name` 做单例（agent 初始化传 `config_name=self.name.lower()`，故 `[llm.manus]` 可覆盖）；三入口 `ask` / `ask_with_images` / `ask_tool`（强制 `stream=False`，因为要一次性拿 tool_calls）；`api_type` 三分支 azure → `AsyncAzureOpenAI`、aws → `BedrockClient`、其余 → `AsyncOpenAI`。
- **配置**：`Config` 线程安全单例，`tomllib` 读 `config/config.toml`，缺失回落 `config.example.toml`（开箱即跑但用的是示例 key）；`AppConfig` 聚合 7 组；`llm` 块里所有 dict 值都当"按名字覆盖"合并成 `{"default":..., "vision":{...}}`；MCP 服务器清单不在 TOML，走 `config/mcp.json` 的 `mcpServers`。
- **日志**：loguru，`define_log_level()` 挂两个 sink——stderr `INFO`、`<repo>/logs/<YYYYmmddHHMMSS>.log` `DEBUG`；**无 trace_id、无 span、无结构化字段**，纯时间序文本。

## 4. 关键设计模式总结

| 模式 | 落点 | 作用 |
| --- | --- | --- |
| 模板方法 | `BaseAgent.run` → `step` → `think`/`act` | 循环/预算/状态固定在父类，子类只填两个钩子 |
| 分层继承 | Base → ReAct → ToolCall → Manus | 每层只加一职责，默认值可覆盖（10/30/20） |
| 状态机 + 上下文管理器 | `AgentState` + `state_context` | 状态迁移与异常处理绑定，`finally` 保证复位 |
| 工具即数据 | `PlanningTool` | 计划不进框架，进 function calling 的 CRUD 接口 |
| 代理 | `MCPClientTool` / `MCPClients` | 远端工具伪装成本地工具，集合接口不变 |
| 集合 + 注册表 | `ToolCollection.tool_map` | 按名分发，运行时增删 |
| 工厂 | `FlowFactory` / `Manus.create` | 异步初始化（MCP 连接）藏在工厂里 |
| 单例 | `LLM._instances` / `config` / `SANDBOX_CLIENT` | 省连接省解析，代价是测试与并发隔离差 |
| 哨兵工具 | `special_tool_names` + `_handle_special_tool` | 用工具调用表达控制流（terminate = 结束） |

## 5. 优点 / 局限

**优点**

1. **抽象层次极干净**：四层 Agent 各 ≤ 300 行，一张纸能画完控制流，"可读参考实现"几乎无可替代。
2. **工具协议统一到 OpenAI function calling**：`to_param()` 一处转换，本地工具 / MCP 远端 / 规划工具同构，换供应商不改工具代码。
3. **把"工具集会变"当一等公民**：MCP 扩展成本 = 加一个配置，前缀去重 + instructions 注入 + 每 5 步 diff 刷新，很少见的完整生命周期处理。
4. **规划与执行解耦**：PlanningTool 只存状态、PlanningFlow 只调度、agent 只管一步，三者可独立替换。
5. **防御细节到位**：`max_observe` 截断、stuck 侦测、`TokenLimitExceeded` 优雅收尾、工具异常转文本不崩。

**局限**

1. **完全没有子 agent 对象模型**：无 `add_sub_agent`、无 agent 注册表、无父子会话树；多 agent 只是 Flow 里一个 dict，父子关系丢失、结果只能字符串返回。做真 super agent 必须重写这层。
2. **无并发**：`act()` 顺序 `await`，模型一次给 3 个 tool_call 也串行；Flow 步骤也串行。
3. **无事件溯源、无审计**：除文本日志外无轨迹持久化；`Memory` 与 `PlanningTool.plans` 都在内存，进程一挂全丢，不能回放/续跑/评测。
4. **上下文裁剪粗糙**：三处硬裁剪——`max_messages=100` 从头砍、`max_observe` 按字符截、`next_step_prompt` 每步重复入栈；无摘要、无排序、无 token 预算分配，`max_input_tokens` 超了只能抛异常结束。
5. **全局单例污染隔离**：`LLM` 按名单例（token 累计跨 agent 共享）、`SANDBOX_CLIENT` 全局且在每轮 `run()` 末尾 cleanup、`PlanningTool.plans` 有跨会话串计划风险。
6. **"计划"缺校验与恢复语义，代码卫生一般**：`_execute_step` 只要不抛异常就标 completed，"跑完但没做成"算成功；`blocked` 有定义但全流程无代码会设置；建计划失败静默造假计划；此外 `tool/base.py` 有大段注释旧实现、`agent/mcp.py` 与 `agent/sandbox_agent.py` 近 100 行重复的 MCP 连接逻辑——主干已进入低维护状态。

## 6. 对 Go 自研 Harness 的借鉴点

### 6.1 六层映射

| 用户分层 | OpenManus 实现 | 可抄的 | Go 版本必须改进的 |
| --- | --- | --- | --- |
| 1 执行循环与任务编排 | `BaseAgent.run` while + `ReActAgent.step` + `PlanningFlow` 步骤循环 | `run→step→think/act` 三层接口；`think() bool` 用返回值表达"要不要动手"；`ToolChoice` 三态；`terminate` 显式收尾 | context 取消、步数/时长/费用三重预算、步间 checkpoint；TOT 分支做成 `Attempt` 列表而非原地重试 |
| 2 上下文工程 | `app/prompt/*.py` 常量 + 每步注入 `next_step_prompt` + BrowserContextHelper | system 与对话分离（system 不进 memory）；"下一步提示"与"系统提示"两级；按状态换 prompt 再还原 | 提示词版本化（每次请求记 hash）；next-step prompt 去重合并，别每步追加 user 消息 |
| 3 工具执行与编排 | `BaseTool` + `ToolResult` + `ToolCollection` + `MCPClients` | `to_param()` 单一协议出口；`ToolResult{output,error,base64_image,system}` 四字段；MCP 代理 + 前缀 + schema diff | 工具并行执行；输出结构化截断（头尾+摘要）；工具级超时重试；区分 `ToolError` 与 panic |
| 4 记忆系统 | `Memory` 仅短期 list + 100 条上限，无长期记忆 | 四角色 + `tool_call_id` 强绑定；`add_message/add_messages/clear/get_recent` 最小接口 | 分层记忆（turn/task/session/long-term）；按 token 预算淘汰而非条数；落库可回放 |
| 5 沙箱 | `BaseSandboxClient` 7 方法 + `DockerSandbox` + Daytona | 7 个方法就能覆盖"跑命令+读写文件+清理"；配置驱动镜像/内存/CPU/网络/超时 | 沙箱按 session 而非全局单例；明确 cleanup 生命周期归属（谁创建谁销毁） |
| 6 记录层 | loguru 双 sink 文本日志 | stderr + 文件双 sink，按 agent 名加前缀 | 事件溯源：每 step 一条结构化事件（messages hash、tool_calls、observation、token、耗时），可回放可评测——OpenManus 最大空白，也是差异化重点 |

### 6.2 super agent 可直接抄的 5 个点

1. **计划即工具**：plan 不做成框架内部状态，而做成 `create/update/mark_step/get/list/set_active/delete` 七个命令的函数工具，让主 agent 自己读写。零成本获得"LLM 自主重规划"，且 plan 是可序列化纯数据（Go 里就是 `map[string]*Plan`）。
2. **四态 + 文本标记渲染**：`not_started/in_progress/completed/blocked` 配 `[ ] [→] [✓] [!]`，每次把 plan 渲染成文本回灌 prompt。人可读、模型可读、日志可读，比传 JSON 稳。
3. **子任务上下文用 prompt 注入，不共享 memory**：`CURRENT PLAN STATUS + YOUR CURRENT TASK + 只做这一步` 三段模板，直接就是 `SpawnSubAgent(task, planSnapshot, budget)` 的 prompt 契约；隔离靠新建执行体，回传只走返回值 + 状态标记。
4. **能力挂载放工具层**：MCP 那套"连接 → 拉 schema → 加前缀注册 → 注入 instructions（去重）→ diff 通知模型 → 断开重建"，是运行时扩容能力的完整生命周期，比"动态造子 agent"更可控，也更贴合 Go 并发模型。
5. **步内三段防御**：`max_observe` 截断 + `is_stuck` 重复检测（同内容出现 N 次注入纠偏提示）+ `special_tool_names` 哨兵（terminate 改状态而非抛异常）——三者合起来保证"不打转、不撑爆、能收尾"。

### 6.3 一个反向结论

目标是**真 super agent（主 agent 拆任务、并发调度子 agent、汇总结果）**时，OpenManus 只能给"单 agent 内核 + 串行计划调度"的骨架，**多 agent 部分不可照抄**：串行、无父子会话、无结构化结果、无并发、无失败重试。可抄第 1/2/3 层与计划工具设计；第 4/6 层需自己做；调度器建议用 goroutine + 显式任务 DAG 重新设计。

## 7. 关键源码索引

| 路径 | 一句话 |
| --- | --- |
| `app/agent/base.py` | BaseAgent：状态机、memory、run 主循环、stuck 检测、sandbox 清理 |
| `app/agent/react.py` | ReActAgent：think/act 抽象 + step（全文 30 行） |
| `app/agent/toolcall.py` | ToolCallAgent：ask_tool 解析、顺序分发、max_observe 截断、terminate 哨兵 |
| `app/agent/manus.py` | Manus：默认工具组 + MCP 惰性连接与工具挂载 + `create()` 工厂 |
| `app/agent/mcp.py` | MCPAgent：一个 server 一个 agent，含每 5 步工具集 diff 与失效自终止 |
| `app/agent/sandbox_agent.py` | SandboxManus：Daytona 版 Manus，工具换成 `sb_*` |
| `app/flow/base.py` | BaseFlow：agents 字典 + primary_agent + add_agent |
| `app/flow/planning.py` | PlanningFlow：建计划、按 `[TAG]` 选 executor、逐步 run、标完成、LLM 总结 |
| `app/flow/flow_factory.py` | FlowFactory：只有 `FlowType.PLANNING` |
| `app/tool/planning.py` | PlanningTool：7 命令计划状态机 + `_format_plan` 文本渲染（无持久化） |
| `app/tool/base.py` | BaseTool / ToolResult / ToolFailure / CLIResult，JSON Schema 手写 |
| `app/tool/tool_collection.py` | ToolCollection：tool_map、to_params、execute、add_tool 同名静默跳过 |
| `app/tool/mcp.py` | MCPClientTool 代理 + MCPClients（AsyncExitStack、名字清洗、断开重建） |
| `app/schema.py` | Message / ToolCall / Memory / AgentState / ToolChoice |
| `app/llm.py` | LLM 单例 + TokenCounter（含图片 tile 估算）+ ask/ask_tool + tenacity 重试 |
| `app/config.py` | TOML 单例配置，7 组 Settings（含 Sandbox/Daytona/MCP） |
| `app/sandbox/client.py` | BaseSandboxClient 七方法 + LocalSandboxClient + 全局 SANDBOX_CLIENT |
| `app/mcp/server.py` | 反向能力：FastMCP 把 bash/editor/terminate 暴露成 MCP server |
| `protocol/a2a/app/agent_executor.py` | ManusExecutor：agent 包成 A2A 远程执行体，结果以 TextPart artifact 返回 |

---

**抓取说明**：文件内容经 `https://github.com/FoundationAgents/OpenManus/raw/main/<path>` 读取（`raw.githubusercontent.com` 与 jsDelivr 在当前网络 404，故改用 github.com/raw）；元数据来自 `api.github.com/repos/FoundationAgents/OpenManus` 与 `.../commits`。未验证项已标注；"E2B 沙箱"与"`add_sub_agent`"经代码检索确认**本仓库不存在**。
