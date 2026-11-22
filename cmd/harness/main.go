// Command harness 是最小 AI Agent Harness 的命令行入口。
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/zouyilin0911/ai_agent/internal/config"
	"github.com/zouyilin0911/ai_agent/internal/event"
	"github.com/zouyilin0911/ai_agent/internal/llm"
	"github.com/zouyilin0911/ai_agent/internal/logx"
	"github.com/zouyilin0911/ai_agent/internal/loop"
	"github.com/zouyilin0911/ai_agent/internal/memory"
	"github.com/zouyilin0911/ai_agent/internal/sandbox"
	"github.com/zouyilin0911/ai_agent/internal/schema"
	"github.com/zouyilin0911/ai_agent/internal/skills"
	"github.com/zouyilin0911/ai_agent/internal/sub"
	"github.com/zouyilin0911/ai_agent/internal/tools"
)

func main() {
	os.Exit(run())
}

func run() int {
	var (
		task          string
		fake          bool
		workDir       string
		dataDir       string
		skillsDir     string
		configPath    string
		envFile       string
		modelOverride string
		learn         bool
		dagDemo       bool
		dag           bool
		interactive   bool
		maxParallel   int
		maxSteps      int
		maxTokens     int
		verbose       bool
	)
	flag.StringVar(&task, "task", "", "required task description")
	flag.BoolVar(&fake, "fake", false, "use the offline fake provider")
	flag.StringVar(&workDir, "dir", "var/sandboxes/demo", "agent working directory")
	flag.StringVar(&dataDir, "data-dir", "var", "runtime data directory")
	flag.StringVar(&skillsDir, "skills-dir", "skills", "learned tools directory")
	flag.StringVar(&configPath, "config", "", "path to config.json")
	flag.StringVar(&envFile, "env-file", "", "extra dotenv file to read the API key from")
	flag.StringVar(&modelOverride, "model", "", "override the configured model")
	flag.BoolVar(&learn, "learn", false, "enable the create_tool builtin")
	flag.BoolVar(&dagDemo, "dag-demo", false, "run the DAG scheduler demo")
	flag.BoolVar(&dag, "dag", false, "run the planner + scheduler + sub-agent pipeline")
	flag.BoolVar(&interactive, "interactive", false, "enter an interactive chat loop")
	flag.BoolVar(&interactive, "i", false, "alias for -interactive")
	flag.IntVar(&maxParallel, "max-parallel", 4, "maximum parallel DAG tasks")
	flag.IntVar(&maxSteps, "max-steps", 16, "maximum agent steps")
	flag.IntVar(&maxTokens, "max-tokens", 500000, "maximum cumulative tokens")
	flag.BoolVar(&verbose, "verbose", false, "print one-line event summaries to stderr")
	flag.Parse()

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
	if explicit["data-dir"] {
		override.Harness.DataDir = dataDir
	}
	if explicit["skills-dir"] {
		override.Harness.SkillsDir = skillsDir
	}
	cfg = config.Merge(cfg, override)
	maxSteps = cfg.Harness.MaxSteps
	maxTokens = cfg.Harness.MaxTokens
	dataDir = cfg.Harness.DataDir
	skillsDir = cfg.Harness.SkillsDir

	if strings.TrimSpace(task) == "" && !interactive && !dagDemo {
		fmt.Fprintln(os.Stderr, "task is required (or use -interactive / -i)")
		return 1
	}

	resolvedDataDir, err := resolveDataDir(dataDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "invalid data-dir: %v\n", err)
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
	if err := os.MkdirAll(resolvedWorkDir, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "create work directory failed: %v\n", err)
		return 1
	}

	if err := logx.Init(resolvedDataDir, verbose); err != nil {
		fmt.Fprintf(os.Stderr, "init logger failed: %v\n", err)
		return 1
	}
	defer logx.Close()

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
	if verbose {
		bus.AddSink(&verboseSink{})
	}
	defer bus.Close()

	ctx, stop := signal.NotifyContext(logCtx, os.Interrupt, syscall.SIGTERM)
	defer stop()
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

	policy := sandbox.DefaultPolicy()
	policy.WorkDir = resolvedWorkDir
	runner, err := sandbox.NewLocalRunner(policy)
	if err != nil {
		fmt.Fprintf(os.Stderr, "init sandbox failed: %v\n", err)
		return 1
	}
	registry := tools.NewRegistry()
	for _, tool := range tools.NewBuiltinSet(resolvedWorkDir, runner) {
		if err := registry.Register(tool); err != nil {
			fmt.Fprintf(os.Stderr, "register tool failed: %v\n", err)
			return 1
		}
	}

	learned, err := skills.LoadDirWithRunner(resolvedSkillsDir, resolvedWorkDir, runner)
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
	if learn {
		createTool := skills.NewCreateTool(resolvedSkillsDir, runner, "run:"+runID)
		if err := registry.Register(createTool); err != nil {
			fmt.Fprintf(os.Stderr, "register create_tool failed: %v\n", err)
			return 1
		}
		logx.Infof(logCtx, "create_tool enabled: skills_dir=%s", resolvedSkillsDir)
	}

	if dag {
		summary, err := runDAGMode(ctx, bus, runID, task, model, resolvedWorkDir, provider, registry, maxSteps, maxTokens, fake, logCtx)
		if err != nil {
			logx.Errorf(logCtx, "dag run failed: %v", err)
			fmt.Fprintf(os.Stderr, "dag run failed: %v\n", err)
			return 1
		}
		fmt.Println(summary)
		return 0
	}

	systemPrompt := fmt.Sprintf("you are a minimal ai agent harness running in %s. use the provided tools to complete the task; when finished, call finish with a concise summary. all file paths are relative to the working directory and must not escape it.", resolvedWorkDir)
	engine, err := loop.New(loop.Options{
		RunID:        runID,
		AgentID:      "main",
		Model:        model,
		SystemPrompt: systemPrompt,
		Provider:     provider,
		Tools:        registry,
		Memory:       store,
		Bus:          bus,
		MaxSteps:     maxSteps,
		MaxTokens:    maxTokens,
		Temperature:  cfg.LLM.Temperature,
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
		childPrompt := fmt.Sprintf("you are a sub-agent with role %s running in %s. you have an isolated context; use the provided tools, then call finish with a concise summary. all file paths are relative to the working directory and must not escape it.", roleName, resolvedWorkDir)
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
			RunID:         runID,
			ParentAgentID: "main",
			AgentID:       childID,
			SystemPrompt:  childPrompt,
			Provider:      provider,
			Bus:           bus,
			Tools:         childTools,
			Temperature:   cfg.LLM.Temperature,
			MaxSteps:      steps,
			MaxTokens:     childTokens,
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

	logx.Infof(logCtx, "harness starting: model=%s workdir=%s max_steps=%d max_tokens=%d", model, resolvedWorkDir, maxSteps, maxTokens)

	if interactive {
		err := runInteractive(ctx, func(ctx context.Context, line string) (string, error) {
			result, runErr := engine.Run(ctx, line)
			if runErr != nil {
				return "", runErr
			}
			if result == nil {
				return "", fmt.Errorf("agent returned no result")
			}
			return result.Output, nil
		}, os.Stdin, os.Stdout, resolvedWorkDir, model)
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

func printSummary(runID, model, dataDir, eventsPath, messagesPath string, result *loop.Result) {
	fmt.Printf("run id: %s\n", runID)
	fmt.Printf("model: %s\n", model)
	if result != nil {
		fmt.Printf("steps: %d\n", result.Steps)
		fmt.Printf("tool calls: %s\n", strings.Join(result.ToolCalls, ", "))
		fmt.Printf("tokens: prompt=%d completion=%d total=%d\n", result.Usage.PromptTokens, result.Usage.CompletionTokens, result.Usage.TotalTokens)
		if result.Output != "" {
			fmt.Printf("summary: %s\n", result.Output)
		}
	}
	fmt.Printf("events: %s\n", eventsPath)
	fmt.Printf("messages: %s\n", messagesPath)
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
	fmt.Fprintf(os.Stderr, "event seq=%d kind=%s data=%s\n", ev.Seq, ev.Kind, data)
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
