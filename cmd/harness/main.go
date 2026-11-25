// Command harness 是最小 AI Agent Harness 的命令行入口。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/zouyilin0911/ai_agent/internal/config"
	"github.com/zouyilin0911/ai_agent/internal/event"
	"github.com/zouyilin0911/ai_agent/internal/llm"
	"github.com/zouyilin0911/ai_agent/internal/logx"
	"github.com/zouyilin0911/ai_agent/internal/loop"
	"github.com/zouyilin0911/ai_agent/internal/mcp"
	"github.com/zouyilin0911/ai_agent/internal/memory"
	"github.com/zouyilin0911/ai_agent/internal/policy"
	"github.com/zouyilin0911/ai_agent/internal/sandbox"
	"github.com/zouyilin0911/ai_agent/internal/schema"
	"github.com/zouyilin0911/ai_agent/internal/skills"
	"github.com/zouyilin0911/ai_agent/internal/sub"
	"github.com/zouyilin0911/ai_agent/internal/termio"
	"github.com/zouyilin0911/ai_agent/internal/tools"
)

func main() {
	os.Exit(run())
}

func run() int {
	var (
		task            string
		fake            bool
		workDir         string
		dataDir         string
		memoryDir       string
		memoryBudget    int
		reindex         bool
		recall          string
		skillsDir       string
		skillsHome      string
		skillsInstall   string
		skillsRemove    string
		skillsStatus    string
		skillsSmoke     string
		skillsList      bool
		skillsForce     bool
		mcpDir          string
		mcpHome         string
		mcpInstall      string
		mcpAdd          string
		mcpRemove       string
		mcpList         bool
		mcpTest         bool
		mcpForce        bool
		autoApprove     bool
		approvalsList   bool
		approvalsRevoke string
		configPath      string
		envFile         string
		modelOverride   string
		learn           bool
		dagDemo         bool
		dag             bool
		interactive     bool
		maxParallel     int
		maxSteps        int
		maxTokens       int
		contextLimit    int
		compactTokens   int
		toolResultLen   int
		webSearch       string
		colorMode       string
		verbose         bool
	)
	flag.StringVar(&task, "task", "", "required task description")
	flag.BoolVar(&fake, "fake", false, "use the offline fake provider")
	flag.StringVar(&workDir, "dir", "var/sandboxes/demo", "agent working directory")
	flag.StringVar(&dataDir, "data-dir", "var", "runtime data directory (events, logs, derived index)")
	flag.StringVar(&memoryDir, "memory-dir", "memory", "Markdown memory root (user/, project/, session/)")
	flag.IntVar(&memoryBudget, "memory-budget", 0, "char budget for injected long-term memory (0 = config/default)")
	flag.BoolVar(&reindex, "reindex", false, "rebuild the derived memory index and exit")
	flag.StringVar(&recall, "recall", "", "search long-term memory and exit")
	flag.StringVar(&skillsDir, "skills-dir", "skills", "project skills directory (highest precedence)")
	flag.StringVar(&skillsHome, "skills-home", "", "installed skills directory (default ~/.ai_agent/skills)")
	flag.StringVar(&skillsInstall, "skills-install", "", "install a skill from a directory, .zip/.tar.gz, http(s) URL or git repo, then exit")
	flag.StringVar(&skillsRemove, "skills-remove", "", "remove an installed skill by name, then exit")
	flag.StringVar(&skillsStatus, "skills-status", "", "override installed status: draft|validated|trusted")
	flag.StringVar(&skillsSmoke, "skills-smoke", "", "JSON arguments for a smoke test after install (draft becomes validated)")
	flag.BoolVar(&skillsList, "skills-list", false, "list skills in the project and installed directories, then exit")
	flag.BoolVar(&skillsForce, "skills-force", false, "overwrite an existing skill when installing")
	flag.StringVar(&mcpDir, "mcp-dir", ".mcp", "project mcp servers directory (highest precedence)")
	flag.StringVar(&mcpHome, "mcp-home", "", "installed mcp directory (default ~/.ai_agent/mcp)")
	flag.StringVar(&mcpInstall, "mcp-install", "", "install mcp server(s) from a directory or .json config, then exit")
	flag.StringVar(&mcpAdd, "mcp-add", "", "register an mcp server from inline JSON, then exit")
	flag.StringVar(&mcpRemove, "mcp-remove", "", "remove an installed mcp server by name, then exit")
	flag.BoolVar(&mcpList, "mcp-list", false, "list configured mcp servers, then exit")
	flag.BoolVar(&mcpTest, "mcp-test", false, "connect to every mcp server and print its tools, then exit")
	flag.BoolVar(&mcpForce, "mcp-force", false, "overwrite an existing mcp server when installing")
	flag.BoolVar(&autoApprove, "auto", false, "auto-approve low-risk reversible actions (workspace writes); deletes/exec/software-dir writes still ask")
	flag.BoolVar(&approvalsList, "approvals-list", false, "list granted approvals (session + persisted), then exit")
	flag.StringVar(&approvalsRevoke, "approvals-revoke", "", "revoke approvals by key, tool name or target path, then exit")
	flag.StringVar(&configPath, "config", "", "path to config.json")
	flag.StringVar(&envFile, "env-file", "", "extra dotenv file to read the API key from")
	flag.StringVar(&modelOverride, "model", "", "override the configured model")
	flag.BoolVar(&learn, "learn", false, "enable the create_tool builtin")
	flag.BoolVar(&dagDemo, "dag-demo", false, "run the DAG scheduler demo")
	flag.BoolVar(&dag, "dag", false, "run the planner + scheduler + sub-agent pipeline")
	flag.BoolVar(&interactive, "interactive", false, "enter an interactive chat loop")
	flag.BoolVar(&interactive, "i", false, "alias for -interactive")
	flag.IntVar(&maxParallel, "max-parallel", 4, "maximum parallel DAG tasks")
	flag.IntVar(&maxSteps, "max-steps", 0, "maximum agent steps (0 = config/default)")
	flag.IntVar(&maxTokens, "max-tokens", 0, "cumulative token budget for the whole run, 0 = unlimited")
	flag.IntVar(&contextLimit, "context-limit", 0, "per-request context token limit (0 = config/default)")
	flag.IntVar(&compactTokens, "compact-tokens", 0, "compact history once a request would exceed this many tokens (0 = config/default)")
	flag.IntVar(&toolResultLen, "tool-result-chars", 0, "clip a single tool result before storing it (0 = config/default)")
	flag.StringVar(&webSearch, "web-search", "", "server-side web search: deepseek|off (default from config)")
	flag.StringVar(&colorMode, "color", "auto", "terminal colors: auto|always|never (auto respects TTY and NO_COLOR)")
	flag.BoolVar(&verbose, "verbose", false, "print one-line event summaries to stderr")
	flag.Parse()

	switch strings.ToLower(colorMode) {
	case "auto":
		// termio 已按 TTY / NO_COLOR 自动判断
	case "always":
		termio.SetEnabled(true)
	case "never":
		termio.SetEnabled(false)
	default:
		fmt.Fprintf(os.Stderr, "invalid -color %q: use auto, always or never\n", colorMode)
		return 2
	}

	explicit := make(map[string]bool)
	flag.Visit(func(f *flag.Flag) { explicit[f.Name] = true })

	cfgPtr, err := config.Load(configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "load config failed: %v\n", err)
		return 1
	}
	cfg := config.ApplyEnv(*cfgPtr)
	override := config.Config{}
	if explicit["model"] {
		override.LLM.Model = modelOverride
	}
	if explicit["max-steps"] {
		override.Harness.MaxSteps = maxSteps
	}
	if explicit["max-tokens"] {
		override.Harness.MaxTokens = maxTokens
	}
	if explicit["context-limit"] {
		override.Harness.ContextLimit = contextLimit
	}
	if explicit["compact-tokens"] {
		override.Harness.CompactAtTokens = compactTokens
	}
	if explicit["tool-result-chars"] {
		override.Harness.ToolResultChars = toolResultLen
	}
	if explicit["web-search"] {
		override.LLM.WebSearch = webSearch
	}
	if explicit["data-dir"] {
		override.Harness.DataDir = dataDir
	}
	if explicit["memory-dir"] {
		override.Harness.MemoryDir = memoryDir
	}
	if explicit["memory-budget"] {
		override.Harness.MemoryBudgetChars = memoryBudget
	}
	if explicit["skills-dir"] {
		override.Harness.SkillsDir = skillsDir
	}
	if explicit["skills-home"] {
		override.Harness.SkillsHome = skillsHome
	}
	if explicit["mcp-dir"] {
		override.Harness.MCPDir = mcpDir
	}
	if explicit["mcp-home"] {
		override.Harness.MCPHome = mcpHome
	}
	cfg = config.Merge(cfg, override)
	maxSteps = cfg.Harness.MaxSteps
	maxTokens = cfg.Harness.MaxTokens
	contextLimit = cfg.Harness.ContextLimit
	compactTokens = cfg.Harness.CompactAtTokens
	toolResultLen = cfg.Harness.ToolResultChars
	dataDir = cfg.Harness.DataDir
	memoryDir = cfg.Harness.MemoryDir
	memoryBudget = cfg.Harness.MemoryBudgetChars
	skillsDir = cfg.Harness.SkillsDir
	skillsHome = cfg.Harness.SkillsHome
	mcpDir = cfg.Harness.MCPDir
	mcpHome = cfg.Harness.MCPHome

	if strings.TrimSpace(task) == "" && !interactive && !dagDemo && !reindex && recall == "" &&
		!skillsList && skillsInstall == "" && skillsRemove == "" &&
		!mcpList && !mcpTest && mcpInstall == "" && mcpAdd == "" && mcpRemove == "" &&
		!approvalsList && approvalsRevoke == "" {
		fmt.Fprintln(os.Stderr, "task is required (or use -interactive / -i; skill management: -skills-install / -skills-list; mcp: -mcp-add / -mcp-list / -mcp-test)")
		return 1
	}

	resolvedDataDir, err := resolveDataDir(dataDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "invalid data-dir: %v\n", err)
		return 1
	}
	resolvedMemoryDir, err := resolveMemoryDir(memoryDir, resolvedDataDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "invalid memory-dir: %v\n", err)
		return 1
	}
	resolvedWorkDir, err := filepath.Abs(workDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "invalid dir: %v\n", err)
		return 1
	}
	resolvedSkillsDir, err := filepath.Abs(skillsDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "invalid skills-dir: %v\n", err)
		return 1
	}
	resolvedSkillsHome, err := resolveSkillsHome(skillsHome, explicit["skills-home"])
	if err != nil {
		fmt.Fprintf(os.Stderr, "invalid skills-home: %v\n", err)
		return 1
	}
	resolvedMCPDir, err := filepath.Abs(mcpDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "invalid mcp-dir: %v\n", err)
		return 1
	}
	resolvedMCPHome, err := resolveMCPHome(mcpHome, explicit["mcp-home"])
	if err != nil {
		fmt.Fprintf(os.Stderr, "invalid mcp-home: %v\n", err)
		return 1
	}
	resolvedApprovalsPath, err := resolveApprovalsPath()
	if err != nil {
		fmt.Fprintf(os.Stderr, "invalid approvals path: %v\n", err)
		return 1
	}

	if approvalsList || approvalsRevoke != "" {
		return runApprovalsCommand(approvalsList, approvalsRevoke, resolvedApprovalsPath)
	}

	// MCP 管理同样是纯本地动作：不拉起 LLM、事件总线或记忆索引。
	if mcpInstall != "" || mcpAdd != "" || mcpRemove != "" || mcpList || mcpTest {
		return runMCPCommand(mcpCommand{
			Install: mcpInstall,
			Add:     mcpAdd,
			Remove:  mcpRemove,
			List:    mcpList,
			Test:    mcpTest,
			Force:   mcpForce,
			Home:    resolvedMCPHome,
			Project: resolvedMCPDir,
			WorkDir: resolvedWorkDir,
		})
	}

	// 技能管理是纯本地动作：安装 / 删除 / 列举都不该拉起 LLM、事件总线或记忆索引。
	if skillsInstall != "" || skillsRemove != "" || skillsList {
		return runSkillsCommand(skillsCommand{
			Install: skillsInstall,
			Remove:  skillsRemove,
			List:    skillsList,
			Force:   skillsForce,
			Status:  skillsStatus,
			Smoke:   skillsSmoke,
			Home:    resolvedSkillsHome,
			Project: resolvedSkillsDir,
		})
	}

	if err := os.MkdirAll(resolvedWorkDir, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "create work directory failed: %v\n", err)
		return 1
	}

	if err := logx.Init(resolvedDataDir, verbose); err != nil {
		fmt.Fprintf(os.Stderr, "init logger failed: %v\n", err)
		return 1
	}
	defer logx.Close()
	logx.Infof(context.Background(), "terminal: %s", termio.DebugInfo())

	factStore, err := memory.NewFactStore(resolvedMemoryDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "init memory store failed: %v\n", err)
		return 1
	}
	memIndex, err := memory.NewIndex(resolvedDataDir, resolvedMemoryDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "init memory index failed: %v\n", err)
		return 1
	}
	indexStats, err := memIndex.Rebuild(context.Background(), reindex)
	if err != nil {
		fmt.Fprintf(os.Stderr, "rebuild memory index failed: %v\n", err)
		return 1
	}
	if reindex {
		fmt.Printf("index rebuilt: %s\n", memIndex.Dir())
		fmt.Printf("scanned=%d added=%d updated=%d unchanged=%d removed=%d forced=%t\n",
			indexStats.Scanned, indexStats.Added, indexStats.Updated, indexStats.Unchanged, indexStats.Removed, indexStats.Forced)
		return 0
	}
	if recall != "" {
		hits, err := memIndex.Recall(context.Background(), recall, 10)
		if err != nil {
			fmt.Fprintf(os.Stderr, "recall failed: %v\n", err)
			return 1
		}
		if len(hits) == 0 {
			fmt.Println("no matching long-term memory")
		}
		for i, hit := range hits {
			fmt.Printf("%d. [%s/%s] %s (score %.2f)\n   %s\n", i+1, hit.Kind, hit.Subject, hit.Path, hit.Score, hit.Snippet)
		}
		return 0
	}

	runID := newRunID()
	logCtx := logx.With(context.Background(), "run_id", runID, "agent_id", "main")
	apiKey, keySource := cfg.ResolveAPIKeyWithFiles(envFileCandidates(envFile)...)
	logx.Infof(logCtx, "config: base_url=%s model=%s key_source=%s", cfg.LLM.BaseURL, cfg.LLM.Model, keySource)

	eventSink, err := event.NewRunJSONLSink(resolvedDataDir, runID)
	if err != nil {
		fmt.Fprintf(os.Stderr, "init event sink failed: %v\n", err)
		return 1
	}
	bus := event.NewBus()
	bus.AddSink(eventSink)
	callsPath := filepath.Join(resolvedDataDir, "logs", "calls.jsonl")
	callsSink, err := event.NewCallLogSink(callsPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "init call log sink failed: %v\n", err)
		return 1
	}
	bus.AddSink(callsSink)
	if verbose {
		bus.AddSink(&verboseSink{})
	}
	defer bus.Close()

	ctx, stop := signal.NotifyContext(logCtx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	// 授权链：策略 → 已授权（会话/持久）→ 自动（-auto）→ 人工确认。
	// 工具只调用 tools.authorize，不关心决策来自哪一环；每次决策都进 calls.jsonl。
	grants, err := policy.OpenGrantStore(resolvedApprovalsPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "init approvals failed: %v\n", err)
		return 1
	}
	authEngine := &policy.Engine{
		Grants: grants,
		Auto:   autoApprove,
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
	logx.Infof(logCtx, "approvals: store=%s auto=%t", grants.Path(), autoApprove)
	if dagDemo {
		if err := runDAGDemo(ctx, bus, runID, maxParallel); err != nil {
			logx.Errorf(logCtx, "dag demo failed: %v", err)
			fmt.Fprintf(os.Stderr, "dag demo failed: %v\n", err)
			return 1
		}
		return 0
	}

	store, err := memory.NewRunJSONLStore(resolvedDataDir, runID)
	if err != nil {
		fmt.Fprintf(os.Stderr, "init memory failed: %v\n", err)
		return 1
	}

	provider, model, err := buildProvider(fake, cfg, apiKey)
	if err != nil {
		fmt.Fprintf(os.Stderr, "init provider failed: %v\n", err)
		return 1
	}
	serverTools, err := resolveServerTools(cfg.LLM.WebSearch, fake)
	if err != nil {
		fmt.Fprintf(os.Stderr, "invalid web-search config: %v\n", err)
		return 1
	}
	if len(serverTools) > 0 {
		logx.Infof(logCtx, "server-side web tools enabled: deepseek_web_search + deepseek_read_url (tool calls are free, only tokens are billed)")
	}

	policy := sandbox.DefaultPolicy()
	policy.WorkDir = resolvedWorkDir
	runner, err := sandbox.NewLocalRunner(policy)
	if err != nil {
		fmt.Fprintf(os.Stderr, "init sandbox failed: %v\n", err)
		return 1
	}
	// 软件自己的运行目录单独放行：技能与记忆可读写（覆盖/移动/删除要人工确认），
	// 日志与事件目录只读——agent 不该篡改自己的审计轨迹。
	appScopes := []tools.Scope{
		{Dir: resolvedSkillsHome, Label: "skills", Writable: true, Sensitive: true},
		{Dir: resolvedMemoryDir, Label: "memory", Writable: true, Sensitive: true},
		{Dir: resolvedDataDir, Label: "data"},
	}
	scopeSet, err := tools.NewScopes(resolvedWorkDir, appScopes...)
	if err != nil {
		fmt.Fprintf(os.Stderr, "init file scopes failed: %v\n", err)
		return 1
	}
	logx.Infof(logCtx, "file scopes: %s", scopeSet.Describe())

	builtins := tools.NewBuiltinSetWithScopes(resolvedWorkDir, appScopes, runner)
	registry := tools.NewRegistry()
	for _, tool := range builtins {
		if err := registry.Register(tool); err != nil {
			fmt.Fprintf(os.Stderr, "register tool failed: %v\n", err)
			return 1
		}
	}

	// 加载顺序：项目目录 skills/（开发期覆盖）→ 软件安装目录 ~/.ai_agent/skills。
	roots := skillRoots(resolvedSkillsDir, resolvedSkillsHome)
	for _, root := range roots {
		logx.Infof(logCtx, "skills root: %s (%s)", root.Dir, root.Label)
	}
	learned, err := skills.LoadRoots(roots, resolvedWorkDir, runner)
	if err != nil {
		fmt.Fprintf(os.Stderr, "load learned tools failed: %v\n", err)
		return 1
	}
	learnedNames := make([]string, 0, len(learned))
	for _, skill := range learned {
		if err := registry.Register(skill); err != nil {
			fmt.Fprintf(os.Stderr, "register learned tool failed: %v\n", err)
			return 1
		}
		learnedNames = append(learnedNames, skill.Name())
	}
	logx.Infof(logCtx, "loaded %d learned tools: %v", len(learnedNames), learnedNames)

	// 已加载技能建索引：system prompt 里列出来，read_skill 按名字读 SKILL.md。
	// 文件类内置工具只放行了软件运行目录，但技能文档仍然需要按名字定位，
	// 有 read_skill 就不必让模型自己拼绝对路径。
	catalog := skills.NewCatalog(learned)
	if catalog.Len() > 0 {
		if err := registry.Register(skills.NewReadSkillTool(catalog)); err != nil {
			fmt.Fprintf(os.Stderr, "register read_skill failed: %v\n", err)
			return 1
		}
		logx.Infof(logCtx, "read_skill enabled: %d skills readable", catalog.Len())
	}

	// MCP 服务器：启动时逐个拉起 + 握手，把 tools/list 注册成 mcp_<server>_<tool>。
	// 单个服务器失败只记日志，不阻塞整个 run。
	mcpServers, err := mcp.LoadServers(mcpRoots(resolvedMCPDir, resolvedMCPHome))
	if err != nil {
		fmt.Fprintf(os.Stderr, "load mcp servers failed: %v\n", err)
		return 1
	}
	connected, mcpFailures := mcp.Connect(ctx, mcpServers, resolvedWorkDir)
	defer mcp.CloseAll(connected)
	for _, failure := range mcpFailures {
		logx.Errorf(logCtx, "mcp: %s unavailable: %v", failure.Server.Name, failure.Err)
	}
	mcpToolCount := 0
	for _, entry := range connected {
		for _, tool := range entry.Tools {
			if err := registry.Register(tool); err != nil {
				logx.Errorf(logCtx, "mcp: register %s failed: %v", tool.Name(), err)
				continue
			}
			mcpToolCount++
		}
	}
	if len(connected) > 0 || len(mcpFailures) > 0 {
		logx.Infof(logCtx, "mcp: %d servers connected, %d tools registered, %d failed",
			len(connected), mcpToolCount, len(mcpFailures))
	}
	if learn {
		// create_tool 也写到软件安装目录：学到的能力不该绑在某次 run 的工作目录上。
		createTool := skills.NewCreateTool(resolvedSkillsHome, runner, "run:"+runID)
		if err := registry.Register(createTool); err != nil {
			fmt.Fprintf(os.Stderr, "register create_tool failed: %v\n", err)
			return 1
		}
		logx.Infof(logCtx, "create_tool enabled: skills_home=%s", resolvedSkillsHome)
	}

	// prompt 附加段：可访问目录 + 已安装技能索引 + MCP 服务器索引（空的段会被丢掉）。
	promptExtras := joinPromptExtras(scopeSet.Prompt(), catalog.PromptSection(), mcp.PromptSection(connected))

	if dag {
		summary, err := runDAGMode(ctx, bus, runID, task, model, resolvedWorkDir, provider, registry, maxSteps, maxTokens, fake, logCtx, promptExtras)
		if err != nil {
			logx.Errorf(logCtx, "dag run failed: %v", err)
			fmt.Fprintf(os.Stderr, "dag run failed: %v\n", err)
			return 1
		}
		fmt.Println(summary)
		return 0
	}

	// 分层顺序即缓存顺序：越靠前越稳定，改动点之后的前缀全部失效。
	// 身份/规则（跨会话常量）→ 记忆快照（同项目稳定）→ 技能与 MCP 目录
	// （装/卸载技能或连上新的 MCP 就会变，压在最靠后的位置，少波及前面的段）。
	// 工作目录、平台、日期不进 system prompt：它们随会话变化，放进第一条
	// user 消息（EnvNotice）即可，否则跨会话永远无法命中缓存。
	systemPrompt := "you are a minimal ai agent harness. use the provided tools to complete the task; when finished, call finish with a concise summary. all file paths are relative to the working directory shown in the <environment> block of the first user message and must not escape it." + networkGuidance(serverTools)
	memorySnapshot, err := factStore.Snapshot(context.Background(), memoryBudget)
	if err != nil {
		fmt.Fprintf(os.Stderr, "load memory snapshot failed: %v\n", err)
		return 1
	}
	if memorySnapshot != "" {
		systemPrompt += "\n\n" + memorySnapshot
	}
	if promptExtras != "" {
		systemPrompt += "\n\n" + promptExtras
	}
	// 会话级环境信息：只在第一条 user 消息里出现一次。
	envNotice := fmt.Sprintf("<environment>\ncwd: %s\nplatform: %s\ndate: %s\n</environment>",
		resolvedWorkDir, runtime.GOOS, time.Now().Format("2006-01-02"))
	logx.Infof(logCtx, "memory: root=%s data_index=%s injected_chars=%d index_scanned=%d",
		factStore.Root(), memIndex.Dir(), len(memorySnapshot), indexStats.Scanned)
	if err := registry.Register(memory.NewNoteTool(factStore, runID)); err != nil {
		fmt.Fprintf(os.Stderr, "register memory_note failed: %v\n", err)
		return 1
	}
	if err := registry.Register(memory.NewRecallTool(memIndex)); err != nil {
		fmt.Fprintf(os.Stderr, "register memory_recall failed: %v\n", err)
		return 1
	}
	engine, err := loop.New(loop.Options{
		RunID:             runID,
		AgentID:           "main",
		Model:             model,
		SystemPrompt:      systemPrompt,
		EnvNotice:         envNotice,
		Provider:          provider,
		Tools:             registry,
		Memory:            store,
		Bus:               bus,
		MaxSteps:          maxSteps,
		MaxTokens:         maxTokens,
		ContextLimit:      contextLimit,
		CompactAtTokens:   compactTokens,
		CompactKeepRecent: cfg.Harness.CompactKeepRecent,
		ToolResultChars:   toolResultLen,
		ServerTools:       serverTools,
		Temperature:       cfg.LLM.Temperature,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "init engine failed: %v\n", err)
		return 1
	}

	spawnTool := tools.NewSpawnTool(func(spawnCtx context.Context, spawnTask, role string, budgetSteps int) (string, error) {
		remaining := engine.RemainingTokens()
		childTokens := remaining / 2
		if childTokens <= 0 {
			return "", fmt.Errorf("no remaining token budget for sub-agent")
		}
		steps := budgetSteps
		if steps <= 0 {
			steps = maxSteps / 2
		}
		if steps <= 0 {
			steps = 1
		}
		roleName := strings.TrimSpace(role)
		if roleName == "" {
			roleName = "generalist"
		}
		childID := sub.NextAgentID("main")
		childPrompt := fmt.Sprintf("you are a sub-agent with role %s running in %s. you have an isolated context; use the provided tools, then call finish with a concise summary. all file paths are relative to the working directory and must not escape it.%s", roleName, resolvedWorkDir, networkGuidance(serverTools))
		emitAgentEvent := func(kind schema.EventKind, data map[string]any) {
			if err := bus.Emit(schema.Event{
				RunID:   runID,
				AgentID: "main",
				Kind:    kind,
				Data:    schema.MarshalData(data),
			}); err != nil {
				logx.Errorf(logCtx, "emit %s failed: %v", kind, err)
			}
		}
		emitAgentEvent(schema.KindAgentSpawned, map[string]any{
			"child_agent_id": childID,
			"role":           roleName,
			"task":           spawnTask,
			"max_steps":      steps,
			"max_tokens":     childTokens,
		})
		childTools := registry.Without(tools.SpawnAgentToolName)
		childResult := sub.Run(spawnCtx, sub.Config{
			RunID:             runID,
			ParentAgentID:     "main",
			AgentID:           childID,
			SystemPrompt:      childPrompt,
			Provider:          provider,
			Bus:               bus,
			Tools:             childTools,
			Temperature:       cfg.LLM.Temperature,
			MaxSteps:          steps,
			MaxTokens:         childTokens,
			ContextLimit:      contextLimit,
			CompactAtTokens:   compactTokens,
			CompactKeepRecent: cfg.Harness.CompactKeepRecent,
			ToolResultChars:   toolResultLen,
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
	if err := registry.Register(spawnTool); err != nil {
		fmt.Fprintf(os.Stderr, "register spawn_agent failed: %v\n", err)
		return 1
	}

	logx.Infof(logCtx, "harness starting: model=%s workdir=%s max_steps=%d max_tokens=%d context_limit=%d compact_at=%d",
		model, resolvedWorkDir, maxSteps, maxTokens, contextLimit, compactTokens)

	if interactive {
		err := runInteractive(ctx, func(ctx context.Context, line string) (string, error) {
			resetTurnTools(builtins)       // 只重置本轮状态（write_file/exec 关联）
			grantDeletions(builtins, line) // 用户明确再提路径才解除会话级删除拒绝
			result, runErr := engine.Run(ctx, line)
			if runErr != nil {
				return "", runErr
			}
			if result == nil {
				return "", fmt.Errorf("agent returned no result")
			}
			// 每一轮结束都回显一行当前上下文使用量。
			footer := fmt.Sprintf("\n[context %d/%d tokens (%.1f%%) | cumulative %d]",
				result.ContextTokens, result.ContextLimit, result.ContextPercent(), result.Usage.TotalTokens)
			return strings.TrimRight(result.Output, "\n") + footer, nil
		}, os.Stdin, os.Stdout, resolvedWorkDir, model, authEngine)
		if err != nil {
			logx.Errorf(logCtx, "interactive failed: %v", err)
			fmt.Fprintf(os.Stderr, "interactive failed: %v\n", err)
			return 1
		}
		return 0
	}

	result, runErr := engine.Run(ctx, task)
	printSummary(runID, model, resolvedDataDir, eventSink.Path(), store.Path(), result)

	if runErr != nil {
		logx.Errorf(logCtx, "run failed: %v", runErr)
		fmt.Fprintf(os.Stderr, "run failed: %v\n", runErr)
		return 1
	}
	logx.Infof(logCtx, "run succeeded: steps=%d tool_calls=%d total_tokens=%d", result.Steps, len(result.ToolCalls), result.Usage.TotalTokens)
	return 0
}

func newRunID() string {
	now := time.Now().UTC()
	return fmt.Sprintf("%s-%06d", now.Format("20060102-150405"), now.UnixNano()%1000000)
}

// resolveMemoryDir 校验记忆根目录：不得落在 data-dir 或内部代码目录里。
// 记忆是"真源"，运行时数据是"派生"，两者物理隔离，避免互相覆盖。
func resolveMemoryDir(raw, dataDir string) (string, error) {
	abs, err := filepath.Abs(raw)
	if err != nil {
		return "", fmt.Errorf("resolve path failed: %w", err)
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("get working directory failed: %w", err)
	}
	for _, name := range []string{"internal"} {
		forbidden := filepath.Join(cwd, name)
		if abs == forbidden || strings.HasPrefix(abs, forbidden+string(os.PathSeparator)) {
			return "", fmt.Errorf("memory-dir must not be inside %s/", name)
		}
	}
	if abs == dataDir || strings.HasPrefix(abs, dataDir+string(os.PathSeparator)) {
		return "", errors.New("memory-dir must not be inside data-dir (truth source vs derived data)")
	}
	if dataDir == abs || strings.HasPrefix(dataDir, abs+string(os.PathSeparator)) {
		return "", errors.New("data-dir must not be inside memory-dir (truth source vs derived data)")
	}
	return abs, nil
}

func resolveDataDir(raw string) (string, error) {
	abs, err := filepath.Abs(raw)
	if err != nil {
		return "", fmt.Errorf("resolve path failed: %w", err)
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("get working directory failed: %w", err)
	}
	for _, name := range []string{"internal", "memory"} {
		forbidden := filepath.Join(cwd, name)
		if abs == forbidden || strings.HasPrefix(abs, forbidden+string(os.PathSeparator)) {
			return "", fmt.Errorf("data-dir must not be inside %s/", name)
		}
	}
	return abs, nil
}

func buildProvider(fake bool, cfg config.Config, apiKey string) (llm.Provider, string, error) {
	if fake {
		return llm.NewDefaultFakeProvider(), "fake", nil
	}
	if strings.TrimSpace(cfg.LLM.Model) == "" {
		return nil, "", fmt.Errorf("llm: model must not be empty")
	}
	provider := llm.NewOpenAI(cfg.LLM.BaseURL, apiKey, cfg.LLM.Model)
	if cfg.LLM.TimeoutSeconds > 0 {
		timeout := time.Duration(cfg.LLM.TimeoutSeconds) * time.Second
		provider.Timeout = timeout
		provider.Client.Timeout = timeout
	}
	return provider, provider.Model, nil
}

// resolveServerTools 把配置里的 web_search 模式翻译成 provider 需要的服务端工具声明。
//
// 只有走服务端工具（模型自己决定搜不搜）时 DeepSeek 才免收工具调用费；
// 直连 /v1/tools/search 仍按次计费，所以这里默认用 deepseek 模式。
func resolveServerTools(mode string, fake bool) ([]llm.ServerTool, error) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "", "deepseek", "server", "on", "true":
		if fake {
			return nil, nil
		}
		return llm.DeepSeekWebSearch(), nil
	case "off", "none", "disabled", "false":
		return nil, nil
	default:
		return nil, fmt.Errorf("unknown web-search mode %q: use deepseek or off", mode)
	}
}

// networkGuidance 把服务端搜索工具的可用性明确写进 system prompt。
// 之前模型误判"没有联网工具"，改而写临时 Go 程序抓网页，既浪费步骤又留下待清理文件。
func networkGuidance(serverTools []llm.ServerTool) string {
	if len(serverTools) == 0 {
		return " No web search or URL fetch tool is available in this run; do not attempt network access through exec or temporary programs."
	}
	return " Web search and URL fetch use the built-in server-side tools deepseek_web_search and deepseek_read_url. They are enabled and free to call: use them for any up-to-date information instead of exec/curl or temporary programs. Avoid creating temporary files just to fetch data; if you must create one, say so first, and never retry a deletion the user has declined."
}

// resetTurnTools 在每轮对话开始前重置"本轮状态"（write_file/exec 的关联状态）。
// 删除拒绝名单不在这里重置——它是会话级的，不随聊天轮次清除。
func resetTurnTools(list []tools.Tool) {
	for _, tool := range list {
		if r, ok := tool.(tools.Resettable); ok {
			r.Reset()
		}
	}
}

// grantDeletions 把用户输入交给删除工具：只有用户明确再次提到某个被拒路径时
// 才解除该路径的拒绝，普通闲聊不会让 agent 又拿到删除许可。
func grantDeletions(list []tools.Tool, input string) {
	for _, tool := range list {
		if g, ok := tool.(interface{ GrantDeletions(string) }); ok {
			g.GrantDeletions(input)
		}
	}
}

func printSummary(runID, model, dataDir, eventsPath, messagesPath string, result *loop.Result) {
	fmt.Printf("run id: %s\n", runID)
	fmt.Printf("model: %s\n", model)
	if result != nil {
		fmt.Printf("steps: %d\n", result.Steps)
		fmt.Printf("tool calls: %s\n", strings.Join(result.ToolCalls, ", "))
		fmt.Printf("tokens: prompt=%d completion=%d total=%d\n", result.Usage.PromptTokens, result.Usage.CompletionTokens, result.Usage.TotalTokens)
		// 命中率是唯一能直接反映"省了多少输入成本"的指标，放在汇总里一眼能看到。
		fmt.Printf("cache: hit=%d miss=%d rate=%.1f%%\n",
			result.Usage.CachedTokens, result.Usage.UncachedPromptTokens(), result.Usage.CacheHitRate()*100)
		fmt.Printf("context: %d/%d tokens (%.1f%%)\n", result.ContextTokens, result.ContextLimit, result.ContextPercent())
		if result.Output != "" {
			fmt.Printf("summary: %s\n", result.Output)
		}
	}
	fmt.Printf("events: %s\n", eventsPath)
	fmt.Printf("messages: %s\n", messagesPath)
	fmt.Printf("calls: %s\n", filepath.Join(dataDir, "logs", "calls.jsonl"))
	fmt.Printf("logs: %s\n", filepath.Join(dataDir, "logs", "app.log"))
}

// verboseSink 把事件摘要打印到 stderr，便于调试每一步。
type verboseSink struct {
	mu sync.Mutex
}

func (s *verboseSink) Emit(ev schema.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	data := strings.ReplaceAll(string(ev.Data), "\n", " ")
	if len(data) > 240 {
		data = data[:240] + "..."
	}
	kind := string(ev.Kind)
	coloredKind := kind
	switch {
	case ev.Kind == schema.KindRunError || ev.Kind == schema.KindTaskFailed:
		coloredKind = termio.Error(kind)
		coloredKind = termio.Bold(coloredKind)
	case ev.Kind == schema.KindToolCall || ev.Kind == schema.KindToolResult:
		coloredKind = termio.Tool(kind)
	case ev.Kind == schema.KindLLMRequest || ev.Kind == schema.KindLLMResponse:
		coloredKind = termio.LLM(kind)
	case ev.Kind == schema.KindMemoryCompacted:
		coloredKind = termio.Warn(kind)
	case ev.Kind == schema.KindRunFinished || ev.Kind == schema.KindTaskFinished:
		coloredKind = termio.Success(kind)
	default:
		coloredKind = termio.Dim(kind)
	}
	fmt.Fprintf(os.Stderr, "event seq=%d kind=%s data=%s\n", ev.Seq, coloredKind, termio.Dim(data))
	return nil
}

func (*verboseSink) Close() error { return nil }

// envFileCandidates 返回 API key 的 dotenv 候选：
// 显式 -env-file 优先，其次 ~/.config/ai-agent/env、~/.zsh_profile、~/.profile。
// 这样在新开的 WSL 窗口里直接跑（非登录 shell）也能拿到 key。
func envFileCandidates(explicit string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		if p == "" || seen[p] {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	add(explicit)
	for _, p := range config.DefaultEnvFiles() {
		add(p)
	}
	return out
}

// joinPromptExtras 把若干 prompt 附加段拼起来，空的段直接丢掉。
func joinPromptExtras(parts ...string) string {
	kept := make([]string, 0, len(parts))
	for _, part := range parts {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			kept = append(kept, trimmed)
		}
	}
	return strings.Join(kept, "\n\n")
}
