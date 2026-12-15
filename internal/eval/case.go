package eval

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/zouyilin0911/agent-harness/internal/event"
	"github.com/zouyilin0911/agent-harness/internal/loop"
	"github.com/zouyilin0911/agent-harness/internal/memory"
	"github.com/zouyilin0911/agent-harness/internal/policy"
	"github.com/zouyilin0911/agent-harness/internal/sandbox"
	"github.com/zouyilin0911/agent-harness/internal/tools"
)

// Case 是一个重放用例：一份录制事件 + 期望指标 + 可选的种子文件。
//
// 目录布局：
//
//	cases/<name>/
//	  case.json      # 本结构（name/task/tolerance/...）
//	  events.jsonl   # 录制时带 -record 的事件流
//	  golden.json    # 金标准（-eval -update 生成）
//	  seed/          # 可选：重放前复制进临时工作区的初始文件
type Case struct {
	Name string `json:"name"`
	Task string `json:"task"`
	// Events 是事件文件名，默认 events.jsonl。
	Events string `json:"events"`
	// Golden 是金标准文件名，默认 golden.json。
	Golden string `json:"golden"`

	Tolerance Tolerance `json:"tolerance"`
	// SystemPrompt 钉住重放时使用的系统提示词。
	//
	// 不填时用内置占位串——回放本来就不看 prompt（模型输出固定），
	// 但 context_tokens 会因此与录制时不同；要让这个指标可判定，就得把
	// 录制时的 prompt 原样放进来。
	SystemPrompt string `json:"system_prompt"`

	// 以下覆盖 loop 的默认值，零值表示用默认。
	MaxSteps        int `json:"max_steps"`
	ContextLimit    int `json:"context_limit"`
	CompactAtTokens int `json:"compact_at_tokens"`
	ToolResultChars int `json:"tool_result_chars"`
}

// LoadCase 读目录下的 case.json 并补齐默认值。
func LoadCase(dir string) (Case, error) {
	data, err := os.ReadFile(filepath.Join(dir, "case.json"))
	if err != nil {
		return Case{}, fmt.Errorf("eval: read case.json in %s failed: %w", dir, err)
	}
	var c Case
	if err := json.Unmarshal(data, &c); err != nil {
		return Case{}, fmt.Errorf("eval: parse %s failed: %w", dir, err)
	}
	if c.Name == "" {
		c.Name = filepath.Base(dir)
	}
	if c.Events == "" {
		c.Events = "events.jsonl"
	}
	if c.Golden == "" {
		c.Golden = "golden.json"
	}
	if c.Tolerance == (Tolerance{}) {
		c.Tolerance = DefaultTolerance()
	}
	if c.Task == "" {
		return Case{}, fmt.Errorf("eval: %s: task is required", dir)
	}
	return c, nil
}

// EventsPath / GoldenPath 返回目录内的实际路径。
func (c Case) EventsPath(dir string) string { return filepath.Join(dir, c.Events) }
func (c Case) GoldenPath(dir string) string { return filepath.Join(dir, c.Golden) }

// Result 是一次重放的结果：即使 Run 报错也尽量返回已产生的 trace。
type Result struct {
	Trace    Trace
	Err      error
	Duration time.Duration
}

// Run 在临时工作区里重放这个用例。
//
// 为什么必然用临时目录：录制时工具可能写过文件，重放再写会污染真实工作区，
// 而且第二次跑的结果取决于第一次的残留——那就不叫可重复了。
func (c Case) Run(ctx context.Context, dir string) (Result, error) {
	events, err := event.Replay(c.EventsPath(dir))
	if err != nil {
		return Result{}, err
	}
	turns, err := RecordedTurns(events)
	if err != nil {
		return Result{}, err
	}

	workDir, err := os.MkdirTemp("", "eval-"+sanitize(c.Name)+"-")
	if err != nil {
		return Result{}, fmt.Errorf("eval: create workdir failed: %w", err)
	}
	defer os.RemoveAll(workDir)

	// 种子文件：让 read/list 类用例有确定的输入。
	if err := copySeed(dir, workDir); err != nil {
		return Result{}, err
	}

	policyCfg := sandbox.DefaultPolicy()
	policyCfg.WorkDir = workDir
	runner, err := sandbox.NewLocalRunner(policyCfg)
	if err != nil {
		return Result{}, err
	}
	registry := tools.NewRegistry()
	for _, tool := range tools.NewBuiltinSet(workDir, runner) {
		if err := registry.Register(tool); err != nil {
			return Result{}, err
		}
	}

	bus := event.NewBus()
	sink := event.NewMemorySink()
	bus.AddSink(sink)

	provider := NewReplayProvider(turns)
	engine, err := loop.New(loop.Options{
		RunID:           "eval-" + sanitize(c.Name),
		AgentID:         "main",
		Model:           provider.Name(),
		SystemPrompt:    c.systemPrompt(),
		Provider:        provider,
		Tools:           registry,
		Memory:          memory.NewMemStore(),
		Bus:             bus,
		MaxSteps:        c.MaxSteps,
		ContextLimit:    c.ContextLimit,
		CompactAtTokens: c.CompactAtTokens,
		ToolResultChars: c.ToolResultChars,
	})
	if err != nil {
		return Result{}, err
	}

	// 评测不该弹授权：重放的是已经跑过的动作，用 auto 让策略自己放行。
	runCtx := policy.WithAuthorizer(ctx, &policy.Engine{Auto: true})
	start := time.Now()
	_, runErr := engine.Run(runCtx, c.Task)
	result := Result{Err: runErr, Duration: time.Since(start)}

	trace, terr := TraceFromEvents(sink.Events())
	if terr != nil {
		return result, terr
	}
	result.Trace = trace
	return result, nil
}

func copySeed(caseDir, workDir string) error {
	seedDir := filepath.Join(caseDir, "seed")
	info, err := os.Stat(seedDir)
	if err != nil || !info.IsDir() {
		return nil
	}
	return filepath.Walk(seedDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(seedDir, path)
		if err != nil {
			return err
		}
		target := filepath.Join(workDir, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		src, err := os.Open(path)
		if err != nil {
			return err
		}
		defer src.Close()
		dst, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm())
		if err != nil {
			return err
		}
		if _, err := io.Copy(dst, src); err != nil {
			dst.Close()
			return err
		}
		return dst.Close()
	})
}

// systemPrompt 返回重放用的系统提示词。
func (c Case) systemPrompt() string {
	if strings.TrimSpace(c.SystemPrompt) != "" {
		return c.SystemPrompt
	}
	return "you are a replay fixture; the model output is fixed"
}

func sanitize(name string) string {
	out := make([]rune, 0, len(name))
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			out = append(out, r)
		default:
			out = append(out, '-')
		}
	}
	if len(out) == 0 {
		return "case"
	}
	return string(out)
}
