package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/zouyilin0911/agent-harness/internal/blob"
	"github.com/zouyilin0911/agent-harness/internal/capability"
	"github.com/zouyilin0911/agent-harness/internal/config"
	"github.com/zouyilin0911/agent-harness/internal/event"
	"github.com/zouyilin0911/agent-harness/internal/llm"
	"github.com/zouyilin0911/agent-harness/internal/logx"
	"github.com/zouyilin0911/agent-harness/internal/loop"
	"github.com/zouyilin0911/agent-harness/internal/mcp"
	"github.com/zouyilin0911/agent-harness/internal/memory"
	"github.com/zouyilin0911/agent-harness/internal/policy"
	"github.com/zouyilin0911/agent-harness/internal/sandbox"
	"github.com/zouyilin0911/agent-harness/internal/schema"
	"github.com/zouyilin0911/agent-harness/internal/skills"
	"github.com/zouyilin0911/agent-harness/internal/sub"
	"github.com/zouyilin0911/agent-harness/internal/telemetry"
	"github.com/zouyilin0911/agent-harness/internal/termio"
	"github.com/zouyilin0911/agent-harness/internal/tools"
)

// memoryEnv 是记忆真源（Markdown）+ 派生索引。
type memoryEnv struct {
	factStore *memory.FactStore
	index     *memory.Index
	stats     memory.IndexStats
}

// openMemory 打开记忆目录并重建索引（reindex 时强制全量）。
func openMemory(lay layout, reindex bool) (*memoryEnv, error) {
	factStore, err := memory.NewFactStore(lay.memoryDir)
	if err != nil {
		return nil, fmt.Errorf("init memory store failed: %w", err)
	}
	index, err := memory.NewIndex(lay.dataDir, lay.memoryDir)
	if err != nil {
		return nil, fmt.Errorf("init memory index failed: %w", err)
	}
	stats, err := index.Rebuild(context.Background(), reindex)
	if err != nil {
		return nil, fmt.Errorf("rebuild memory index failed: %w", err)
	}
	return &memoryEnv{factStore: factStore, index: index, stats: stats}, nil
}

// runtime 是日志、事件总线、信号 ctx 与授权链。
type runtimeState struct {
	logCtx     context.Context
	ctx        context.Context
	ir         *interrupts
	bus        *event.Bus
	runID      string
	eventsPath string
	apiKey     string
	auth       *policy.Engine
	closed     bool
}

// openRuntime 初始化日志、事件总线、信号上下文与授权链。
func openRuntime(o options, cfg config.Config, lay layout) (*runtimeState, error) {
	if err := logx.Init(lay.dataDir, o.verbose); err != nil {
		return nil, fmt.Errorf("init logger failed: %w", err)
	}
	logx.Infof(context.Background(), "terminal: %s", termio.DebugInfo())

	runID := newRunID()
	logCtx := logx.With(context.Background(), "run_id", runID, "agent_id", "main")
	apiKey, keySource := cfg.ResolveAPIKeyWithFiles(envFileCandidates(o.envFile)...)
	logx.Infof(logCtx, "config: base_url=%s model=%s key_source=%s", cfg.LLM.BaseURL, cfg.LLM.Model, keySource)

	eventSink, err := event.NewRunJSONLSink(lay.dataDir, runID)
	if err != nil {
		return nil, fmt.Errorf("init event sink failed: %w", err)
	}
	bus := event.NewBus()
	bus.AddSink(eventSink)

	callsSink, err := event.NewCallLogSink(filepath.Join(lay.dataDir, "logs", "calls.jsonl"))
	if err != nil {
		return nil, fmt.Errorf("init call log sink failed: %w", err)
	}
	bus.AddSink(callsSink)
	// 可选 Langfuse/OTLP 出口：默认关闭；启用后导出失败只警告，不影响主流程。
	if sink, err := telemetry.NewLangfuseSink(cfg.Telemetry, runID, ""); err != nil {
		logx.Warnf(logCtx, "telemetry: init langfuse sink failed (continuing): %v", err)
	} else if sink != nil {
		bus.AddSink(sink)
	}
	// 默认把「每一步」压成一行打到 stderr：工具调用与关键大模型参数。
	// -quiet 关掉（脚本/CI），-verbose 额外叠加原始事件行（调试）。
	if !o.quiet {
		bus.AddSink(newTraceSink(os.Stderr))
	}
	if o.verbose {
		bus.AddSink(&verboseSink{})
	}

	// Ctrl+C：交互模式下第一次只取消当前轮，第二次退出；空闲时直接退出。
	ir := newInterrupts(logCtx, os.Stderr)
	ctx := ir.ctx

	// 授权链：策略 → 已授权（会话/持久）→ 自动（-auto）→ 人工确认。
	// 工具只调用 tools.Authorize，不关心决策来自哪一环；每次决策都进 calls.jsonl。
	grants, err := policy.OpenGrantStore(lay.approvalsPath)
	if err != nil {
		ir.Close()
		bus.Close()
		return nil, fmt.Errorf("init approvals failed: %w", err)
	}
	rules, err := policy.LoadRules(lay.policyPath)
	if err != nil {
		ir.Close()
		bus.Close()
		return nil, fmt.Errorf("load policy failed: %w", err)
	}
	if len(rules) > 0 {
		logx.Infof(logCtx, "policy: %d rules from %s", len(rules), lay.policyPath)
	}

	authEngine := &policy.Engine{
		Rules:  rules,
		Grants: grants,
		Auto:   o.autoApprove,
		Audit: func(ev policy.AuditEvent) {
			reason := ""
			if ev.Reason != "" {
				reason = " reason=" + ev.Reason
			}
			logx.Infof(logCtx, "approval: tool=%s category=%s level=%s scope=%s allow=%t by=%s grant=%s%s",
				ev.Tool, ev.Category, ev.Level, ev.Scope, ev.Allow, ev.DecidedBy, ev.Grant, reason)
			_ = bus.Emit(schema.Event{
				RunID:   runID,
				AgentID: "main",
				Kind:    schema.KindApprovalDecision,
				Data:    schema.MarshalData(ev),
			})
		},
	}
	ctx = policy.WithAuthorizer(ctx, authEngine)
	logx.Infof(logCtx, "approvals: store=%s auto=%t", grants.Path(), o.autoApprove)

	return &runtimeState{
		logCtx:     logCtx,
		ctx:        ctx,
		ir:         ir,
		bus:        bus,
		runID:      runID,
		eventsPath: eventSink.Path(),
		apiKey:     apiKey,
		auth:       authEngine,
	}, nil
}

// close 按 SIG → 事件总线 → 日志的顺序收尾（与旧 defer 顺序一致）。
func (r *runtimeState) close() {
	if r == nil || r.closed {
		return
	}
	r.closed = true
	r.ir.Close()
	r.bus.Close()
	_ = logx.Close()
}

// toolset 是内置工具 + 能力提供方 + 作用域。
type toolset struct {
	registry     *tools.Registry
	builtins     []tools.Tool
	scopes       *tools.Scopes
	providers    []capability.Provider
	promptExtras string
	// closeRunner 用于释放持有外部资源的执行后端（microVM 需要 Stop/Remove），
	// local/jail 不实现 io.Closer，这里为 nil。
	closeRunner func()
}

// buildToolset 装配内置工具、技能与 MCP，并拼出 prompt 附加段。
func buildToolset(ctx context.Context, o options, cfg config.Config, lay layout, rt *runtimeState) (*toolset, error) {
	policyCfg := sandbox.DefaultPolicy()
	policyCfg.WorkDir = lay.workDir
	runner, isolation, err := buildRunner(rt.logCtx, cfg.Sandbox, policyCfg)
	if err != nil {
		return nil, fmt.Errorf("init sandbox failed: %w", err)
	}
	logx.Infof(rt.logCtx, "sandbox: backend=%s timeout=%s max_output=%dB", isolation, policyCfg.Timeout, policyCfg.MaxOutputBytes)
	var closeRunner func()
	if closer, ok := runner.(interface{ Close() error }); ok {
		closeRunner = func() {
			if cerr := closer.Close(); cerr != nil {
				logx.Warnf(rt.logCtx, "sandbox: close runner failed: %v", cerr)
			}
		}
	}

	// 软件自己的运行目录单独放行：技能与记忆可读写（覆盖/移动/删除要人工确认），
	// 日志与事件目录只读——agent 不该篡改自己的审计轨迹。
	appScopes := []tools.Scope{
		{Dir: lay.skillsHome, Label: "skills", Writable: true, Sensitive: true},
		{Dir: lay.memoryDir, Label: "memory", Writable: true, Sensitive: true},
		{Dir: lay.dataDir, Label: "data"},
	}
	scopes, err := tools.NewScopes(lay.workDir, appScopes...)
	if err != nil {
		return nil, fmt.Errorf("init file scopes failed: %w", err)
	}
	logx.Infof(rt.logCtx, "file scopes: %s", scopes.Describe())

	builtins := tools.NewBuiltinSetWithScopes(lay.workDir, appScopes, runner)
	registry := tools.NewRegistry()
	for _, tool := range builtins {
		if err := registry.Register(tool); err != nil {
			return nil, fmt.Errorf("register tool failed: %w", err)
		}
	}

	// 能力提供方：技能（加载 + read_skill）与 MCP（握手 + 工具适配）。
	// 统一契约后，组合根只做「收集 → 注册 → prompt 段 → 关闭」四步。
	skillsProvider, err := skills.NewProvider(rt.logCtx,
		skillRoots(lay.skillsDir, lay.skillsHome), lay.workDir, runner)
	if err != nil {
		return nil, fmt.Errorf("load skills failed: %w", err)
	}

	mcpServers, err := mcp.LoadServers(mcpRoots(lay.mcpDir, lay.mcpHome))
	if err != nil {
		return nil, fmt.Errorf("load mcp servers failed: %w", err)
	}
	mcpProvider := mcp.NewProvider(ctx, mcpServers, lay.workDir)

	providers := []capability.Provider{skillsProvider, mcpProvider}
	registered := capability.Register(rt.logCtx, registry, providers)
	logx.Infof(rt.logCtx, "capabilities: %d providers, %d tools registered", len(providers), registered)

	if o.learn {
		// create_tool 也写到软件安装目录：学到的能力不该绑在某次 run 的工作目录上。
		createTool := skills.NewCreateTool(lay.skillsHome, runner, "run:"+rt.runID)
		if err := registry.Register(createTool); err != nil {
			capability.CloseAll(rt.logCtx, providers)
			return nil, fmt.Errorf("register create_tool failed: %w", err)
		}
		logx.Infof(rt.logCtx, "create_tool enabled: skills_home=%s", lay.skillsHome)
	}

	extras := append([]string{scopes.Prompt()}, capability.PromptSections(providers)...)
	return &toolset{
		registry:     registry,
		builtins:     builtins,
		scopes:       scopes,
		providers:    providers,
		closeRunner:  closeRunner,
		promptExtras: joinPromptExtras(extras...),
	}, nil
}

// close 关闭各能力提供方（逆序），最后释放执行后端（microVM）。
func (t *toolset) close(ctx context.Context) {
	if t == nil {
		return
	}
	capability.CloseAll(ctx, t.providers)
	if t.closeRunner != nil {
		t.closeRunner()
	}
}

// agentEnv 是跑任务需要的一组对象。
type agentEnv struct {
	engine      *loop.Engine
	model       string
	provider    llm.Provider
	store       *memory.JSONLStore
	serverTools []llm.ServerTool
}

// buildAgent 装配 provider、system prompt、记忆工具与 ReAct 引擎。
func buildAgent(o options, s settings, cfg config.Config, lay layout, rt *runtimeState, mem *memoryEnv, ts *toolset) (*agentEnv, error) {
	store, err := memory.NewRunJSONLStore(lay.dataDir, rt.runID)
	if err != nil {
		return nil, fmt.Errorf("init memory failed: %w", err)
	}

	provider, model, err := buildProvider(o.fake, cfg, rt.apiKey)
	if err != nil {
		return nil, fmt.Errorf("init provider failed: %w", err)
	}
	// 多模型路由：把上下文硬边界收紧到「候选池里最小的模型窗口」。
	// 切换后可能落到窗口更小的模型，若仍沿用主模型的全局阈值，会「塞不下」。
	// 取 min(全局, 最小候选窗口) 是最保守且低风险的兜底。
	if router, ok := provider.(*llm.ModelRouter); ok {
		if minLimit := router.ContextLimit(); minLimit > 0 && (s.contextLimit == 0 || minLimit < s.contextLimit) {
			logx.Infof(rt.logCtx, "context limit clamped to %d (min of model router candidates)", minLimit)
			// 压缩水位按同一比例收紧，否则下游 loop 会再次 clamp 并打 warn。
			if s.compactTokens > 0 && s.contextLimit > 0 {
				s.compactTokens = int(float64(s.compactTokens) * float64(minLimit) / float64(s.contextLimit))
			}
			s.contextLimit = minLimit
		}
	}
	serverTools, err := resolveServerTools(cfg.LLM.WebSearch, o.fake)
	if err != nil {
		return nil, fmt.Errorf("invalid web-search config: %w", err)
	}
	if len(serverTools) > 0 {
		logx.Infof(rt.logCtx, "server-side web tools enabled: deepseek_web_search + deepseek_read_url (tool calls are free, only tokens are billed)")
	}

	systemPrompt, injectedChars, err := buildSystemPrompt(mem.factStore, s.memoryBudget, ts.promptExtras, serverTools)
	if err != nil {
		return nil, err
	}
	envNotice := envNotice(lay.workDir)
	logx.Infof(rt.logCtx, "memory: root=%s data_index=%s injected_chars=%d index_scanned=%d",
		mem.factStore.Root(), mem.index.Dir(), injectedChars, mem.stats.Scanned)

	// 大工具结果外置：store 与 run 绑定，read_blob 必须一开始就注册（中途加工具会毁前缀缓存）。
	blobs, err := blob.New(lay.dataDir, rt.runID)
	if err != nil {
		return nil, fmt.Errorf("init blob store failed: %w", err)
	}
	if err := ts.registry.Register(tools.NewReadBlobTool(blobs)); err != nil {
		return nil, fmt.Errorf("register read_blob failed: %w", err)
	}

	if err := ts.registry.Register(memory.NewNoteTool(mem.factStore, rt.runID)); err != nil {
		return nil, fmt.Errorf("register memory_note failed: %w", err)
	}
	if err := ts.registry.Register(memory.NewRecallTool(mem.index)); err != nil {
		return nil, fmt.Errorf("register memory_recall failed: %w", err)
	}

	engine, err := loop.New(loop.Options{
		RunID:             rt.runID,
		AgentID:           "main",
		Model:             model,
		SystemPrompt:      systemPrompt,
		EnvNotice:         envNotice,
		Provider:          provider,
		Tools:             ts.registry,
		Memory:            store,
		Bus:               rt.bus,
		MaxSteps:          s.maxSteps,
		MaxTokens:         s.maxTokens,
		ContextLimit:      s.contextLimit,
		CompactAtTokens:   s.compactTokens,
		CompactKeepRecent: cfg.Harness.CompactKeepRecent,
		ToolResultChars:   s.toolResultLen,
		ServerTools:       serverTools,
		Temperature:       cfg.LLM.Temperature,
		Blobs:             blobs,
		RecordAssistant:   o.record,
	})
	if err != nil {
		return nil, fmt.Errorf("init engine failed: %w", err)
	}

	if err := ts.registry.Register(newSpawnTool(o, s, cfg, lay, rt, ts, engine, provider, serverTools)); err != nil {
		return nil, fmt.Errorf("register spawn_agent failed: %w", err)
	}

	logx.Infof(rt.logCtx, "harness starting: model=%s workdir=%s max_steps=%d max_tokens=%d context_limit=%d compact_at=%d",
		model, lay.workDir, s.maxSteps, s.maxTokens, s.contextLimit, s.compactTokens)

	return &agentEnv{engine: engine, model: model, provider: provider, store: store, serverTools: serverTools}, nil
}

// newSpawnTool 装配 spawn_agent：子 agent 用独立上下文与预算，工具集去掉 spawn 自身。
func newSpawnTool(o options, s settings, cfg config.Config, lay layout, rt *runtimeState, ts *toolset, engine *loop.Engine, provider llm.Provider, serverTools []llm.ServerTool) tools.Tool {
	return tools.NewSpawnTool(func(spawnCtx context.Context, spawnTask, role string, budgetSteps int) (string, error) {
		remaining := engine.RemainingTokens()
		childTokens := remaining / 2
		if childTokens <= 0 {
			return "", fmt.Errorf("no remaining token budget for sub-agent")
		}
		steps := budgetSteps
		if steps <= 0 {
			steps = s.maxSteps / 2
		}
		if steps <= 0 {
			steps = 1
		}
		roleName := strings.TrimSpace(role)
		if roleName == "" {
			roleName = "generalist"
		}
		childID := sub.NextAgentID("main")
		childPrompt := spawnChildPrompt(roleName, networkGuidance(serverTools))
		emitAgentEvent := func(kind schema.EventKind, data map[string]any) {
			if err := rt.bus.Emit(schema.Event{
				RunID:   rt.runID,
				AgentID: "main",
				Kind:    kind,
				Data:    schema.MarshalData(data),
			}); err != nil {
				logx.Errorf(rt.logCtx, "emit %s failed: %v", kind, err)
			}
		}
		emitAgentEvent(schema.KindAgentSpawned, map[string]any{
			"child_agent_id": childID,
			"role":           roleName,
			"task":           spawnTask,
			"max_steps":      steps,
			"max_tokens":     childTokens,
		})

		childResult := sub.Run(spawnCtx, sub.Config{
			RunID:             rt.runID,
			ParentAgentID:     "main",
			AgentID:           childID,
			SystemPrompt:      childPrompt,
			EnvNotice:         envNotice(lay.workDir),
			Provider:          provider,
			Bus:               rt.bus,
			Tools:             ts.registry.Without(tools.SpawnAgentToolName),
			Temperature:       cfg.LLM.Temperature,
			MaxSteps:          steps,
			MaxTokens:         childTokens,
			ContextLimit:      s.contextLimit,
			CompactAtTokens:   s.compactTokens,
			CompactKeepRecent: cfg.Harness.CompactKeepRecent,
			ToolResultChars:   s.toolResultLen,
			ServerTools:       serverTools,
		}, spawnTask)

		finishedData := map[string]any{
			"child_agent_id": childID,
			"steps":          childResult.Steps,
			"usage":          childResult.Usage,
			"finish_reason":  childResult.FinishReason,
		}
		if childResult.Err != nil {
			finishedData["error"] = childResult.Err.Error()
		}
		emitAgentEvent(schema.KindAgentFinished, finishedData)
		if childResult.Err != nil {
			return "", fmt.Errorf("sub-agent %s failed: %w", childID, childResult.Err)
		}
		if strings.TrimSpace(childResult.Summary) == "" {
			return "sub-agent completed without a summary", nil
		}
		return childResult.Summary, nil
	})
}
