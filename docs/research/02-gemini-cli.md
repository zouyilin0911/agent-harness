# Gemini CLI 架构分析（google-gemini/gemini-cli）

> 分析对象：`https://github.com/google-gemini/gemini-cli`，分支 `main`，tree sha `eecccfcd5aff25de5e78135ca20f7abe3f566955`。
> 数据来源：GitHub REST API（仓库元数据 / contents / trees）、`github.com` 文件正文页、`geminicli.com` 官方文档。抓取时间 2026-11-22。
> 环境限制：本机 pwsh / terminal 不可用，未 clone 仓库；所有结论均来自上述在线抓取，未抓到的部分显式标注“（未验证）”。

---

## 1. 项目概况

| 项目 | 内容 |
| --- | --- |
| 仓库 | `google-gemini/gemini-cli` |
| Stars | **108,977**（GitHub API `stargazers_count`，抓取日期 2026-11-22） |
| Forks / Open Issues | 14,970 / 720 |
| License | Apache-2.0（`license.spdx_id`） |
| 主语言 | TypeScript |
| 最近提交 | `pushed_at` = 2026-11-22T01:20:21Z；`updated_at` = 2026-11-22T04:24:27Z |
| 仓库规模 | `size` = 106,000 KB；创建于 2025-04-17 |
| 定位 | 官方描述：“An open-source AI agent that brings the power of Gemini directly into your terminal.”；topics: `ai-agents`、`cli`、`gemini-api`、`mcp-client`、`mcp-server` |
| 官网 | https://geminicli.com |
| 语言/运行时 | Node.js + TypeScript，pnpm monorepo（`packages/*` 各自有 `package.json`、`tsconfig.json`） |
| 安装方式 | 仓库有 `docs/get-started/installation.mdx`、`docs/npm.md` 与 `packages/cli/package.json`；具体安装命令本次未抓取正文，**（未验证）** |
| 交付形态 | 终端 TUI + headless（`nonInteractiveCli.ts`）+ ACP 编辑器协议（`packages/cli/src/acp`）+ A2A Server（`packages/a2a-server`）+ VS Code 伴生扩展（`packages/vscode-ide-companion`） |

---

## 2. 整体架构

### 2.1 monorepo 分层（以真实目录为准）

`GET /contents/packages` 返回 7 个包：

| 包 | 职责 |
| --- | --- |
| `packages/core` | Agent 内核：会话循环、工具、上下文、策略、遥测、沙箱、MCP、subagent。**所有可复用逻辑都在这里** |
| `packages/cli` | 终端前端：TUI 渲染、slash 命令、ACP 服务器、headless 流程 |
| `packages/a2a-server` | 把 Gemini CLI 以 A2A 协议暴露成 HTTP 服务（`src/http/app.ts`、`src/agent/executor.ts`、`src/persistence/gcs.ts`） |
| `packages/sdk` | 对外 SDK |
| `packages/devtools` | 开发调试工具 |
| `packages/test-utils` | 测试辅助 |
| `packages/vscode-ide-companion` | IDE 伴生扩展 |

`packages/core/src` 一级目录（API 实测）：`agent`、`agents`、`availability`、`billing`、`code_assist`、`commands`、`config`、`confirmation-bus`、`context`、`core`、`fallback`、`hooks`、`ide`、`mcp`、`output`、`policy`、`prompts`、`resources`、`routing`、`safety`、`sandbox`、`scheduler`、`services`、`skills`、`telemetry`、`tools`、`utils`、`voice`。

关键点：**“执行循环”与“工具调度”是分层的**——`core/` 负责一次模型流式调用，`scheduler/` 负责工具调用的状态机、并发、确认、取消。

### 2.2 运行时结构

```mermaid
graph TB
  subgraph FE[前端层]
    TUI[终端 TUI]
    HEADLESS[Headless 非交互]
    ACP[ACP 编辑器协议]
    A2AS[A2A Server]
  end
  subgraph CORE[core 内核]
    CLIENT[GeminiClient]
    TURN[Turn 一次流式调用]
    CHAT[GeminiChat 历史与会话]
    SCHED[Tool Scheduler 状态机]
    EXEC[Tool Executor]
    CONF[Confirmation Bus 消息总线]
    TOOLS[ToolRegistry 工具注册表]
    CTX[Context Manager 上下文流水线]
    POL[Policy Engine 策略引擎]
    SBX[Sandbox 沙箱]
    AG[Agent Registry 子 Agent]
  end
  subgraph EXT[外部能力]
    GEMINI[Gemini API 或 Vertex]
    MCP[MCP Servers]
    REMOTE[Remote Agent A2A]
    EXTENSIONS[Extensions 扩展包]
  end
  TUI --> CLIENT
  HEADLESS --> CLIENT
  ACP --> CLIENT
  A2AS --> CLIENT
  CLIENT --> TURN
  TURN --> CHAT
  TURN --> SCHED
  SCHED --> POL
  SCHED --> CONF
  CONF --> TUI
  SCHED --> EXEC
  EXEC --> TOOLS
  EXEC --> SBX
  TOOLS --> MCP
  TOOLS --> AG
  AG --> REMOTE
  CTX --> CHAT
  CHAT --> GEMINI
  TOOLS --> EXTENSIONS
```

### 2.3 真实目录结构（节选）

```
packages/
├── core/src/
│   ├── core/            client.ts turn.ts geminiChat.ts contentGenerator.ts
│   │                    loggingContentGenerator.ts recordingContentGenerator.ts
│   │                    tokenLimits.ts logger.ts prompts.ts
│   ├── scheduler/       scheduler.ts tool-executor.ts confirmation.ts
│   │                    state-manager.ts policy.ts tool-modifier.ts types.ts
│   ├── tools/           tool-registry.ts tools.ts edit.ts write-file.ts shell.ts
│   │                    web-fetch.ts web-search.ts ask-user.ts activate-skill.ts
│   │                    enter-plan-mode.ts exit-plan-mode.ts write-todos.ts
│   │                    trackerTools.ts shellBackgroundTools.ts tool-error.ts
│   ├── context/         contextManager.ts pipeline.ts chatCompressionService.ts
│   │                    contextCompressionService.ts toolOutputMaskingService.ts
│   │                    toolDistillationService.ts truncation.ts memoryContextManager.ts
│   ├── agents/          registry.ts agentLoader.ts agent-tool.ts local-executor.ts
│   │                    local-invocation.ts remote-invocation.ts agent-scheduler.ts
│   │                    types.ts browser/ auth-provider/
│   ├── policy/  confirmation-bus/  hooks/  mcp/  sandbox/  telemetry/
│   └── config/  services/  skills/  routing/  fallback/  ide/  voice/  safety/
├── cli/src/             index.ts acp/ commands/ （列表被抓取截断，ui 目录未逐项验证）
├── a2a-server/src/      agent/ commands/ config/ http/ persistence/ utils/
├── sdk/  devtools/  test-utils/  vscode-ide-companion/
docs/                    cli/ core/ reference/ tools/ extensions/ hooks/ get-started/
integration-tests/       ~100 个端到端用例（hooks、并发、压缩、rewind、policy 等）
.gemini/                 commands/*.toml  skills/*/SKILL.md  settings.json  policies
```

---

## 3. 核心模块逐个拆解

### 3.1 Turn 执行循环与流式输出

**职责**：`Turn` 封装“一次模型调用”的流式消费，把 `GenerateContentResponse` 的 raw chunk 翻译成上层可消费的判别联合事件（discriminated union）。

**关键文件**：`packages/core/src/core/turn.ts`（`class Turn`、`enum GeminiEventType`、`type ServerGeminiStreamEvent`）、`packages/core/src/core/geminiChat.ts`（`sendMessageStream`）、`packages/core/src/core/client.ts`（`GeminiClient`）。

```ts
// packages/core/src/core/turn.ts  （节选：Turn.run 的流式事件循环）
async *run(
  modelConfigKey: ModelConfigKey,
  req: PartListUnion,
  signal: AbortSignal,
  options: { displayContent?: PartListUnion; role?: LlmRole;
    apiHistoryOverride?: Content[] } = {},
): AsyncGenerator<ServerGeminiStreamEvent> {
  const { displayContent, role = LlmRole.MAIN, apiHistoryOverride } = options;
  try {
    const responseStream = await this.chat.sendMessageStream(
      modelConfigKey, req, this.prompt_id, signal, role,
      displayContent, apiHistoryOverride,
    );
    for await (const streamEvent of responseStream) {
      if (signal?.aborted) {
        yield { type: GeminiEventType.UserCancelled };
        return;
      }
      if (streamEvent.type === 'retry') {
        this.debugResponses = [];
        this.pendingToolCalls.length = 0;
        yield { type: GeminiEventType.Retry };
        continue;
      }
      ...
```

**事件类型（真实枚举，节选）**：`Content`、`ToolCallRequest`、`ToolCallResponse`、`ToolCallConfirmation`、`UserCancelled`、`Error`、`ChatCompressed`、`Thought`、`MaxSessionTurns`、`Finished`、`LoopDetected`、`Citation`、`Retry`、`ContextWindowWillOverflow`、`InvalidStream`、`ModelInfo`、`AgentExecutionStopped`、`AgentExecutionBlocked`。

**turn 何时结束**（源码可验证的四个出口）：
1. 收到 `finishReason` → 先补发 `Citation`，再发 `Finished`（携带 `usageMetadata`），随后迭代结束；
2. `signal.aborted` → `UserCancelled`；
3. 流式解析失败抛 `InvalidStreamError` → `InvalidStream`（细分 `NO_FINISH_REASON` / `MALFORMED_FUNCTION_CALL` / `MAX_TOKENS_EXCEEDED` / `SAFETY_BLOCKED` / `THINKING_ONLY_RESPONSE` 等）；
4. 其它异常 → `reportError` 后发 `Error`（401 会透传 `UnauthorizedError`）。

**注意一个关键取舍**：`Turn` **不执行工具**，只把 `functionCalls` 转成 `ToolCallRequest` 事件塞进 `pendingToolCalls`。真正的“思考-行动-观察”循环由上层（CLI/Agent 循环）驱动：工具执行完把 `ToolCallResponseInfo.responseParts` 回填成下一轮 `Content`，再启动新的 `Turn`。因此“一个 turn = 一次模型流式调用”，而不是“一次用户提问”。

### 3.2 工具系统

**关键文件**：
- `packages/core/src/tools/tools.ts`：`AnyDeclarativeTool`、`AnyToolInvocation`、`ToolCallConfirmationDetails`、`ToolResultDisplay` 等类型基座；
- `packages/core/src/tools/tool-registry.ts`：注册、发现（内置 + MCP + 扩展 + subagent 暴露的“虚拟工具”）；
- `packages/core/src/scheduler/scheduler.ts`（33KB）：批量调度、并发上限、状态推进；
- `packages/core/src/scheduler/tool-executor.ts`：单次调用执行（校验 → 准备 → 执行 → 结果处理）；
- `packages/core/src/scheduler/state-manager.ts`：内存态工具调用表；
- `packages/core/src/scheduler/confirmation.ts`：用户确认；
- `packages/core/src/scheduler/policy.ts` + `policy/`：allow / deny / ask_user 决策。

**注册与声明**：工具是“声明式对象 + invocation 工厂”。模型侧只看到 `FunctionDeclaration`，运行时通过 `tool.build(args)` 得到强类型 invocation（`build` 抛错会被吞掉，仅影响展示，见 3.1 代码）。

**工具调用状态机**（真实枚举，`packages/core/src/scheduler/types.ts`）：

```ts
// packages/core/src/scheduler/types.ts  （节选）
export const ROOT_SCHEDULER_ID = 'root';

export enum CoreToolCallStatus {
  Validating = 'validating',
  Scheduled = 'scheduled',
  Error = 'error',
  Success = 'success',
  Executing = 'executing',
  Cancelled = 'cancelled',
  AwaitingApproval = 'awaiting_approval',
}

export interface ToolCallRequestInfo {
  callId: string;
  name: string;
  args: Record<string, unknown>;
  display?: ToolDisplay;
  isClientInitiated: boolean;
  prompt_id: string;
  checkpoint?: string;
  traceId?: string;
  parentCallId?: string;
  schedulerId?: string;
  groupId?: string;          // 相邻 subagent 调用共享，成组呈现
  inputModifiedByHook?: boolean;
  forcedAsk?: boolean;
  isUserConfirmed?: boolean;
}
```

`ToolCall` 是 7 个状态的联合类型（`ValidatingToolCall | ScheduledToolCall | ErroredToolCall | SuccessfulToolCall | ExecutingToolCall | CancelledToolCall | WaitingToolCall`），`CompletedToolCall` 是其中“终态三兄弟”。这是整个仓库最值得抄的一个数据结构：**状态即类型，非法组合无法构造**。

**function calling 解析**：在 `Turn.handlePendingFunctionCall`，实现了一个很重要的细节——callId 规范化与就地改写：

```ts
// packages/core/src/core/turn.ts  （节选）
private handlePendingFunctionCall(
  fnCall: FunctionCall, traceId?: string,
): ServerGeminiStreamEvent | null {
  const name = fnCall.name?.trim() || 'generic_tool';
  const args = (fnCall.args as Record<string, unknown>) || {};
  const rawCallId = fnCall.id ??
    (this.chat.context.config.isContextManagementEnabled()
      ? `synth_${this.prompt_id}_${Date.now()}_${this.callCounter++}`
      : `${name}_${Date.now()}_${this.callCounter++}`);
  const callId = rawCallId.startsWith(`${name}__`)
    ? rawCallId
    : `${name}__${rawCallId}`;
  fnCall.id = callId;   // 就地改写，使历史合并后仍能对上 ID
  ...
  this.pendingToolCalls.push(toolCallRequest);
  return { type: GeminiEventType.ToolCallRequest, value: toolCallRequest };
}
```

**并发**：`scheduler_parallel.test.ts` + `concurrency-limit.test.ts` 证明存在并发上限与并行批处理；模型一次返回多个 `functionCalls` 时按批分发，只读工具可并行，写类工具按策略串行与确认。

**用户确认（confirm）**：不在 core 里直接弹 UI，而是走 `confirmation-bus` 消息总线 + `correlationId` 关联，UI 与 IDE 双侧竞争：

```ts
// packages/core/src/scheduler/confirmation.ts  （节选：确认—修改—再确认循环）
while (outcome === ToolConfirmationOutcome.ModifyWithEditor) {
  if (signal.aborted) throw new Error('Operation cancelled by user');
  const currentCall = state.getToolCall(callId);
  ...
  const details = await currentInvocation.shouldConfirmExecute(signal, deps.forcedDecision);
  if (!details) { outcome = ToolConfirmationOutcome.ProceedOnce; break; }
  const correlationId = randomUUID();
  state.updateStatus(callId, CoreToolCallStatus.AwaitingApproval, {
    confirmationDetails: serializableDetails, correlationId,
  });
  onWaitingForConfirmation?.(true);
  const response = await waitForConfirmation(deps.messageBus, correlationId, signal, ideConfirmation);
  onWaitingForConfirmation?.(false);
  outcome = response.outcome;
  ...
}
```

`waitForConfirmation` 用 `Promise.race([busPromise, idePromise])`，并在 `finally` 里 abort 竞速信号，避免“IDE 崩溃后监听器泄漏”。

**结果回填**：`ToolCallResponseInfo` 携带 `responseParts: Part[]`、`resultDisplay`、`errorType`、`outputFile`、`contentLength`、`data`；`responseParts` 直接拼进下一轮请求，`resultDisplay` 只给 UI，二者分离是防止展示细节污染模型上下文的关键。

### 3.3 上下文工程

**(a) GEMINI.md 分层加载**（官方文档 `docs/cli/gemini-md.md` + `geminicli.com/docs/cli/gemini-md`）：
1. 全局：`~/.gemini/GEMINI.md`；
2. 工作区：workspace 目录及其**父目录链**上的 `GEMINI.md`；
3. JIT（just-in-time）：当某个工具访问文件/目录时，即时扫描该目录及其祖先（到 trusted root）的 `GEMINI.md`。

所有文件**拼接**后随每次请求发送；footer 显示已加载文件数；`/memory show` 可查看拼接结果、`/memory reload` 强制重扫；`GEMINI.md` 内可用 `@file.md` 引入其它文件（相对/绝对路径）；文件名可用 `settings.json` 的 `context.fileName` 改写。

**(b) 上下文压缩与 token 预算**：`packages/core/src/context/` 是专门的压缩子系统：
- `chatCompressionService.ts`（29KB）：LLM 摘要式压缩，状态机明确：

```ts
// packages/core/src/core/turn.ts  （节选：压缩结果枚举）
export enum CompressionStatus {
  COMPRESSED = 1,
  COMPRESSION_FAILED_INFLATED_TOKEN_COUNT,   // 压缩后反而更大
  COMPRESSION_FAILED_TOKEN_COUNT_ERROR,
  COMPRESSION_FAILED_EMPTY_SUMMARY,
  NOOP,                                       // 不必要
  CONTENT_TRUNCATED,                          // 压缩失败，退化为截断
}
```
- `contextCompressionService.ts`、`truncation.ts`：预算内硬截断；
- `toolOutputMaskingService.ts`（13KB）：工具输出掩码/剪枝（遥测里有 `gemini_cli.tool_output_masked` 事件，字段 `tokens_before/tokens_after/masked_count/total_prunable_tokens`）；
- `toolDistillationService.ts`：把冗长工具输出蒸馏为摘要；
- `memoryContextManager.ts`：把记忆文件注入初始上下文；
- `pipeline.ts` + `processors/`：上下文处理流水线（可插拔 processor）；
- `tokenLimits.ts`：模型 token 上限表；超限前会先发 `ContextWindowWillOverflow` 事件让 UI 决策。

**(c) checkpoint & rewind**（`docs/cli/checkpointing.md`、`docs/cli/rewind.md`）：
- checkpoint：在**写类工具执行前**自动创建，包含 ① 影子 Git 仓库快照（`~/.gemini/history/<project_hash>`，不污染用户工程仓库）② 当时的完整会话历史 ③即将执行的工具调用；历史与工具调用以 JSON 存 `~/.gemini/tmp/<project_hash>/checkpoints`；默认关闭，需在 `settings.json` 开启；`/restore <checkpoint>` 回滚文件 + 会话，并**重新提出**原来的工具调用让用户再决定。
- rewind：`/rewind` 或连按两次 `Esc`，可选“回滚会话 + 回滚代码”“只回滚会话”“只回滚代码”；只覆盖 AI 编辑工具的改动，不管用户手改与 `!` shell 副作用；**能跨越压缩点**（从持久化会话数据重建历史）。

**(d) file discovery / @ 引用**：`packages/core/src/tools/` 下有 `at-reference-resolution.test.ts`，说明 `@path` 解析在工具层实现（具体分词与匹配算法本次未读源码，**（未验证）**）；另有 `docs/cli/gemini-ignore.md` 控制文件过滤。

### 3.4 多 agent / subagent 能力现状

**结论：不仅有，而且是重点能力**（`packages/core/src/agents/` 全量存在，文档 `docs/core/subagents.md` 完整）。

- **定义模型**：`AgentDefinition = LocalAgentDefinition | RemoteAgentDefinition`；用户在 `.gemini/agents/*.md`（项目级）或 `~/.gemini/agents/*.md`（用户级）用 YAML frontmatter 定义，正文即 system prompt。
- **暴露方式**：subagent 被包装成**与自身同名的工具**（`agent-tool.ts`），主 agent 像调普通工具一样“雇人”；policy 里把 subagent 名当作虚拟工具名匹配（统一入口 `invoke_agent`）。
- **触发**：① 主 agent 依 `description` 自主委派；② 用户 `@agent-name` 显式强制。
- **隔离**：独立上下文循环（不污染主历史）、`tools` 白名单（支持 `*` / `mcp_*` / `mcp_server_*`）、`mcpServers` 内联 MCP、`workspaceDirectories` 限定工作区、`memoryInboxAccess` / `autoMemoryExtractionWriteAccess` 细粒度权限；**递归保护：subagent 不能再调 subagent**。
- **硬约束**（源码常量）：默认 `maxTurns = 30`、`maxTimeMinutes = 10`。
- **远端**：`remote-invocation.ts` / `remote-subagent-protocol.ts` 通过 A2A（`@a2a-js/sdk` 的 `AgentCard`）调用远程 agent，独立 `a2a-server` 包可把本机 CLI 变成 A2A 服务端。
- **内置 agent**：`codebase_investigator`、`cli_help`、`generalist`、`browser_agent`（Chrome DevTools MCP，默认关闭，有域名白名单/操作数上限/上传阻断）。

```ts
// packages/core/src/agents/types.ts  （节选）
export enum AgentTerminateMode {
  ERROR = 'ERROR',
  TIMEOUT = 'TIMEOUT',
  GOAL = 'GOAL',
  MAX_TURNS = 'MAX_TURNS',
  ABORTED = 'ABORTED',
  ERROR_NO_COMPLETE_TASK_CALL = 'ERROR_NO_COMPLETE_TASK_CALL',
}

export const DEFAULT_QUERY_STRING = 'Get Started!';
export const DEFAULT_MAX_TURNS = 30;
export const DEFAULT_MAX_TIME_MINUTES = 10;

export interface LocalAgentDefinition<TOutput extends z.ZodTypeAny = z.ZodUnknown>
  extends BaseAgentDefinition<TOutput> {
  kind: 'local';
  promptConfig: PromptConfig;
  modelConfig: ModelConfig;
  runConfig: RunConfig;
  toolConfig?: ToolConfig;
  workspaceDirectories?: string[];
  mcpServers?: Record<string, MCPServerConfig>;
  processOutput?: (output: z.infer<TOutput>) => string;
  onBeforeTurn?: (chat: GeminiChat, signal?: AbortSignal) => Promise<void> | void;
}
```

注意 `AgentTerminateMode` 里专门有 `ERROR_NO_COMPLETE_TASK_CALL`：子 agent 必须通过 `complete_task` 工具提交结构化结果（`outputConfig.outputName` / `schema`），否则算失败。这是“super agent”设计里非常实用的一条硬约束。

### 3.5 MCP、extensions、hooks、自定义命令

- **MCP**：`packages/core/src/mcp/`；配置进 `config.ts` 的 `MCPServerConfig`；工具名做 FQN 化（`mcp_<server>_<tool>`），policy 侧推荐用 `mcpName` 字段匹配；支持 MCP resources（`docs/tools/mcp-resources.md`、`integration-tests/mcp-resources.test.ts`）；`/mcp` 相关命令在 `cli/src/commands/`。
- **Extensions**：`gemini-extension.json` 为清单，可打包 `mcpServers`、`commands/*.toml`、`hooks/hooks.json`、`agents/`、`skills/`；安装/启停命令在 `cli/src/commands/extensions/{configure,enable,disable}.ts`；扩展也可携带 policy（Tier=Extension）。
- **Hooks**：`packages/core/src/hooks/` + `core/src/core/coreToolHookTriggers.ts`；由 `Config.getHookSystem()` 注入，`fireToolNotificationEvent` 在确认阶段触发。从 `integration-tests/hooks-system.*.test.ts` 的文件名可证实的钩子点：`before-agent`、`after-agent`、`before-model`、`after-model`、`before-tool-selection`、`after-tool-context`、`tail-tool-call`、`allow-tool`、`block-tool`、`notification`、`session-startup`、`session-clear`、`compress-auto`。
- **自定义命令**：`.gemini/commands/**/*.toml`（仓库自带 `code-guide.toml`、`core.toml`、`review-and-fix.toml` 等），由 `cli/src/commands/` 加载；扩展也可提供同名机制的 commands。

### 3.6 错误处理、重试、取消、配额

- **错误分类**：`utils/errors.ts` 的 `toFriendlyError`、`UnauthorizedError`、`getErrorMessage`；工具侧 `tools/tool-error.ts` 定义 `ToolErrorType`，进入 `ToolCallResponseInfo.errorType`。
- **重试**：`Turn` 消费 `retry` 事件并**清空本轮累积状态**（debugResponses / pendingToolCalls / citations / finishReason）后重放；`geminiChat_network_retry.test.ts` 覆盖网络重试；`fallback/` 目录 + 遥测 `gemini_cli.fallback` 表明会回落到 flash 模型；`web-fetch` 有 private_ip / primary_failed 两类回退。
- **取消**：`AbortSignal` 从入口一路透传（`Turn.run(..., signal, ...)` → `sendMessageStream` → 确认等待 → 工具执行），任一处 abort 都归一为 `UserCancelled` 或 `Operation cancelled`。
- **循环与预算保护**：`LoopDetected`、`MaxSessionTurns`、`ContextWindowWillOverflow` 三类事件；subagent 侧 `maxTurns` / `maxTimeMinutes` / `maxActionsPerTask`。
- **配额**：有 `docs/resources/quota-and-pricing.md` 与 `billing/` 目录；配额与限流的**具体实现细节本次未抓取（未验证）**。

### 3.7 可观测与日志

- **OpenTelemetry 三支柱**（`core/src/telemetry/`，文档 `docs/cli/telemetry`）：默认关闭，`telemetry.{enabled,traces,target,otlpEndpoint,otlpProtocol,outfile,logPrompts}` 配置，env 前缀 `GEMINI_TELEMETRY_*`，`target=local` 时写 `~/.gemini/telemetry.log`。
- **公共属性**：`session.id`、`installation.id`、`active_approval_mode`、`user.email`。
- **事件族**：`gemini_cli.session.*`、`gemini_cli.user_prompt`、`gemini_cli.tool_call`（含 `decision=accept/reject/auto_accept/modify`、`tool_type=native/mcp`、`mcp_server_name`）、`tool_output_truncated`、`tool_output_masked`、`chat.compressed`（`tokens_before/after`）、`chat.content_retry*`、`api.request/response/error`、`agent.start/finish`、`hook_call`、`rewind`、`extension.*`、`conversation_finished`。
- **指标**：`gemini_cli.tool.call.count/latency`、`api.request.count/latency`、`token.usage`、`chat.compression.count`、`agent.run.count/duration`、`tool.execution.queue.depth`、`tool.execution.breakdown{validation,preparation,execution,result_processing}`。
- **装饰器式埋点**：`loggingContentGenerator.ts`（19KB）与 `recordingContentGenerator.ts` 包在 `contentGenerator` 外层，实现“请求/响应落盘 + 指标”，不改业务逻辑。
- **本地日志**：`core/src/core/logger.ts`；另有会话录制装饰器 `recordingContentGenerator.ts`，录制目录沿用 `~/.gemini/tmp/<project_hash>/` 前缀（`chats` 子目录名本次未直接抓到，**（未验证）**）。

### 3.8 配置层级与信任模型

- **settings 层级**：系统 / 用户 `~/.gemini/settings.json` / 项目 `.gemini/settings.json`（仓库根即有 `.gemini/settings.json`），env 可覆盖；`docs/reference/configuration.md` 为总表。
- **Policy Engine**（`docs/reference/policy-engine`）：`.toml` 规则 = 条件（`toolName` 通配、`argsPattern` 正则、`mcpName`、`interactive`、`modes`、`subagent`）+ 决策（`allow` / `deny` / `ask_user`）+ 优先级。
  最终优先级公式：`final_priority = tier_base + toml_priority / 1000`，tier：Default 1、Extension 2、Workspace 3（当前禁用）、User 4、Admin 5。
  Admin 目录有安全护栏：Linux/macOS 需 root 拥有且组/其他不可写；Windows 必须在 `C:\ProgramData` 且普通用户无写权限；若标准系统目录已有 `.toml`，`--admin-policy` 补充路径会被忽略（防绕过）。
- **approval mode**：`default` / `autoEdit` / `plan`（只读）/ `yolo`；持久批准的“信任流”只向更宽松模式传播（plan < default < autoEdit < yolo）。
- **deny 的额外语义**：全局 deny 的工具会从模型可见工具列表中**彻底移除**，既省 token 又更安全。
- **trusted folders**：`docs/cli/trusted-folders.md` 存在，细节**（未验证）**。

---

## 4. 关键设计模式总结

1. **AsyncGenerator 事件流**：`Turn.run` 返回 `AsyncGenerator<ServerGeminiStreamEvent>`，上层 `for await` 消费。相比回调或 EventEmitter，天然支持背压与取消，且事件是可穷举的判别联合。
2. **状态即类型的状态机**：`ToolCall` 七态联合 + `CoreToolCallStatus` 字符串枚举，`state.transition` 而非布尔标志位堆叠。
3. **ContentGenerator 装饰器链**：`logging` → `recording` → `modelMapping` → `fallback` 逐层包裹，可观测性与容错不侵入主流程。
4. **MessageBus 解耦确认**：core 只发“我需要确认（correlationId）”，UI / IDE / A2A 客户端都可以成为应答方，core 不认识 UI。
5. **注册表 + 分层策略**：`ToolRegistry` 管“有什么”，`PolicyEngine` 管“能不能”，两者正交，subagent 通过“虚拟工具名”复用同一套策略。
6. **上下文流水线**：`context/pipeline.ts` + `processors/` + 多个 `*Service`（压缩、截断、掩码、蒸馏）组合成可插拔的处理链。
7. **多前端端口/适配器**：TUI、headless、ACP、A2A 共享同一 `core`，差异只在入口与渲染。

---

## 5. 优点 / 局限

**优点**
1. **事件流契约清晰**：`GeminiEventType` 覆盖内容/思考/工具/压缩/取消/重试/溢出，宿主可以做任何 UI，也能做非交互自动化。
2. **工具调用治理成熟**：状态机 + 每调用 `callId` + 分批并发 + 确认总线 + policy 分层，工业级细节（`correlationId`、`ModifyWithEditor` 循环、IDE 竞速）都补齐了。
3. **上下文治理多档位**：LLM 摘要压缩失败会显式降级为“截断”，并有工具输出掩码/蒸馏；压缩状态是枚举而不是布尔，可观测。
4. **subagent 设计可直接抄**：同名工具暴露、独立上下文、工具白名单、**禁止递归**、必须 `complete_task` 交结构化结果、`maxTurns/maxTime` 双限。
5. **可恢复性**：影子 Git 仓库 checkpoint + `/restore` + `/rewind` 跨压缩点重建历史，工程上比“只存聊天记录”扎实得多。
6. **可观测性一步到位**：OTel 语义约定 + 全量事件/指标 + 装饰器埋点，直接对接 GCP/Jaeger/Prometheus。

**局限**
1. **超大单文件**：`core/geminiChat.ts` 78KB、`core/client.ts` 45KB、`agents/local-executor.ts` 55KB，阅读与并发修改成本高。
2. **循环控制散落在前端**：`Turn` 只跑一次模型调用，“何时再来一轮 / 何时停”在 CLI/Agent 层，导致 TUI、headless、A2A 各有一份近似循环，行为一致性依赖测试而非结构。
3. **状态全在内存**：`SchedulerStateManager`（`scheduler/state-manager.ts`）是内存状态表，未见持久化代码，进程崩溃只能靠 checkpoint 回退，不能“接着跑”。
4. **策略与工具知识的耦合**：policy 的 `argsPattern` 需要人肉了解每个工具的参数结构（文档要求对照 Tools reference），易写错且不易校验。
5. **MCP 工具的 FQN/通配/`mcpName` 三套匹配并存**，向后兼容代价是概念负担。
6. **TypeScript 生态绑定**：`@google/genai` 的 `Content/Part/FunctionCall` 类型渗透到几乎每层，换模型厂商需要一层适配（`contentGenerator.ts` 可做，但类型污染已存在）。

---

## 6. 对 Go 自研 Harness 的借鉴点

| 用户分层 | Gemini CLI 对应机制 | 借鉴结论 | Go 实现建议 |
| --- | --- | --- | --- |
| ① 执行循环与任务编排（TOT / 思考-行动-思考 / COT） | `Turn.run` 单轮流式 + 上层驱动多轮；`AgentTerminateMode`、`LoopDetected`、`MaxSessionTurns` | **直接借鉴** | `type Turn struct` 只做“一次 LLM 流式调用”，返回 `<-chan Event`；`Event` 用 interface + 具体 struct（`ContentEvent`/`ThoughtEvent`/`ToolCallEvent`/`FinishedEvent`），不要用 `map[string]any`；把“多轮编排”做成独立 `Loop`，双限 `MaxTurns` + `MaxDuration` |
| ② 上下文工程（提示词、信息管理） | `GEMINI.md` 三级加载（全局/父目录链/JIT）、`context.fileName`、`@file.md` 导入、`prompts.ts` | **直接借鉴** | 启动时构建 `ContextFile{Path, Scope, Content, Hash}` 有序切片；JIT 用 `map[dir]loaded` 去重，加载点统一走 `ContextProvider` 接口；父目录链扫描注意 Windows 盘符边界 |
| ③ 工具执行与编排（工具、压缩、输入） | `ToolRegistry` + `scheduler` 七态状态机 + `confirmation-bus` + policy 三决策；压缩/截断/掩码/蒸馏 | **改造借鉴** | 工具定义 `interface Tool { Name() string; Schema() json.RawMessage; Build(args) (Invocation, error) }`；状态机用 `type ToolCall struct{ Status Status }` + `switch` 穷举，禁止布尔组合；确认用 `chan Result` + `ctx.Done()` 取代 MessageBus（Go 里 channel 即总线）；压缩做成 `Compressor` 接口链，返回值带 `Status` 枚举而非 error |
| ④ 记忆系统（短期/长期/回话） | `memoryContextManager.ts`、`/memory show|reload`、`auto-memory` 抽取子 agent、session 录制到 `~/.gemini/tmp/<hash>/chats` | **改造借鉴** | 短期=会话 JSONL 追加写（便于 `/rewind` 重放）；长期=`MEMORY.md`+按项目 hash 分目录；抽取交给独立后台 agent，写权限收紧到 inbox patch 文件（照抄 `memoryInboxAccess` 思路） |
| ⑤ 沙箱 | `sandbox/` + Docker/Podman、macOS seatbelt profile 六档、Windows icacls Low IL、gVisor runsc、LXC；**sandbox expansion** 动态申请权限 | **直接借鉴（策略层）/ 不借鉴（实现层）** | 不要自己实现容器运行时：Go 里定义 `Sandbox` 接口（`Run(ctx, cmd, perms) (Result, error)`），实现 docker/podman 两种；重点抄“**拒绝后弹扩权请求**”的交互，而不是抄具体 profile |
| ⑥ 记录层（审计、日志） | OTel 三支柱 + `gemini_cli.tool_call{decision,tool_type}` 等事件族 + `loggingContentGenerator` 装饰器 + telemetry.log | **直接借鉴** | 用 `go.opentelemetry.io/otel`；把 tool_call 的 `decision`（accept/reject/auto_accept/modify）作为一等审计字段；用 `middleware` 包一层 `LLMClient` 做请求/响应落盘，业务代码零侵入；审计日志与调试日志分文件，前者不可关闭 |

补充两条跨层建议：
- **对 super agent 的硬约束**：subagent 必须“不能递归 + 必须提交结构化结果 + 双限（轮次/时长）+ 工具白名单”，这四点 Gemini CLI 全有，直接用，能省掉大量失控排查。
- **对 aborted 的统一语义**：全链路 `context.Context`（Go 天然），任何一处取消都返回同一个 sentinel error，由上层翻译成 `UserCancelled` 事件，避免“有的是 error 有的是事件”。

**明确不借鉴**：① 单文件 50KB+ 的写法；② policy 用正则匹配 JSON 序列化参数（Go 里建议改成结构化 matcher：`ToolMatcher{Name, MCP, Args map[string]any}` 用 `CUE`/显式谓词而非 regex）；③ 前端各自实现循环。

---

## 7. 关键源码索引

| 路径 | 一句话 |
| --- | --- |
| `packages/core/src/core/turn.ts` | Turn 类、`GeminiEventType`、`CompressionStatus`，一次流式调用的全部事件出口 |
| `packages/core/src/core/client.ts` | `GeminiClient`，会话级入口，串起 chat / tools / context |
| `packages/core/src/core/geminiChat.ts` | 会话历史、`sendMessageStream`、重试与压缩触发点（78KB 巨石） |
| `packages/core/src/core/contentGenerator.ts` | 模型客户端抽象，装饰器链的底座 |
| `packages/core/src/core/loggingContentGenerator.ts` / `recordingContentGenerator.ts` | 埋点与会话录制装饰器，业务代码零侵入的横切面 |
| `packages/core/src/scheduler/scheduler.ts` | 工具批量调度、并发控制、状态推进 |
| `packages/core/src/scheduler/tool-executor.ts` | 单次工具执行：校验→准备→执行→结果处理 |
| `packages/core/src/scheduler/confirmation.ts` | 确认总线 + ModifyWithEditor 循环 + IDE 竞速 |
| `packages/core/src/scheduler/types.ts` | `CoreToolCallStatus`、7 态 `ToolCall`、`ToolCallRequestInfo` |
| `packages/core/src/tools/tool-registry.ts` | 工具注册与发现，内置/MCP/扩展统一入口 |
| `packages/core/src/context/chatCompressionService.ts` | LLM 摘要压缩 + 六态结果 |
| `packages/core/src/context/toolOutputMaskingService.ts` | 工具输出掩码/剪枝，回收上下文窗口 |
| `packages/core/src/agents/agent-tool.ts` | 把 subagent 包装成同名工具暴露给主 agent |
| `packages/core/src/agents/local-executor.ts` | 本地 subagent 执行循环（独立上下文、轮次/时长限制） |
| `packages/core/src/agents/types.ts` | `AgentTerminateMode`、`LocalAgentDefinition`、默认 30 轮/10 分钟 |
| `packages/core/src/policy/` + `docs/reference/policy-engine.md` | 五层 tier 的 allow/deny/ask_user 策略引擎 |
| `packages/a2a-server/src/agent/executor.ts` | 把 agent 执行暴露为 A2A 任务的服务端实现 |
| `docs/cli/checkpointing.md` / `docs/cli/rewind.md` | 影子 Git 快照与三种回滚粒度 |
| `docs/core/subagents.md` | subagent 定义、工具隔离、递归保护、A2A 远端 |
| `integration-tests/hooks-system.*.test.ts` | 钩子点清单（before/after agent、before/after model、tail-tool-call 等）的可执行证据 |
