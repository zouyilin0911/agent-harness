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

	"github.com/zouyilin0911/ai_agent/internal/event"
	"github.com/zouyilin0911/ai_agent/internal/llm"
	"github.com/zouyilin0911/ai_agent/internal/logx"
	"github.com/zouyilin0911/ai_agent/internal/loop"
	"github.com/zouyilin0911/ai_agent/internal/memory"
	"github.com/zouyilin0911/ai_agent/internal/sandbox"
	"github.com/zouyilin0911/ai_agent/internal/schema"
	"github.com/zouyilin0911/ai_agent/internal/skills"
	"github.com/zouyilin0911/ai_agent/internal/tools"
)

func main() {
	os.Exit(run())
}

func run() int {
	var (
		task      string
		fake      bool
		workDir   string
		dataDir   string
		skillsDir string
		learn     bool
		maxSteps  int
		maxTokens int
		verbose   bool
	)
	flag.StringVar(&task, "task", "", "required task description")
	flag.BoolVar(&fake, "fake", false, "use the offline fake provider")
	flag.StringVar(&workDir, "dir", "var/sandboxes/demo", "agent working directory")
	flag.StringVar(&dataDir, "data-dir", "var", "runtime data directory")
	flag.StringVar(&skillsDir, "skills-dir", "skills", "learned tools directory")
	flag.BoolVar(&learn, "learn", false, "enable the create_tool builtin")
	flag.IntVar(&maxSteps, "max-steps", 12, "maximum agent steps")
	flag.IntVar(&maxTokens, "max-tokens", 200000, "maximum cumulative tokens")
	flag.BoolVar(&verbose, "verbose", false, "print one-line event summaries to stderr")
	flag.Parse()

	if strings.TrimSpace(task) == "" {
		fmt.Fprintln(os.Stderr, "task is required")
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

	store, err := memory.NewRunJSONLStore(resolvedDataDir, runID)
	if err != nil {
		fmt.Fprintf(os.Stderr, "init memory failed: %v\n", err)
		return 1
	}

	provider, model, err := buildProvider(fake)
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

	learned, err := skills.LoadDirWithRunner(resolvedSkillsDir, runner)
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
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "init engine failed: %v\n", err)
		return 1
	}

	logx.Infof(logCtx, "harness starting: model=%s workdir=%s max_steps=%d max_tokens=%d", model, resolvedWorkDir, maxSteps, maxTokens)
	ctx, stop := signal.NotifyContext(logCtx, os.Interrupt, syscall.SIGTERM)
	defer stop()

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

func buildProvider(fake bool) (llm.Provider, string, error) {
	if fake {
		return llm.NewDefaultFakeProvider(), "fake", nil
	}
	provider, err := llm.NewOpenAIFromEnv()
	if err != nil {
		return nil, "", err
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
