package eval

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zouyilin0911/agent-harness/internal/event"
	"github.com/zouyilin0911/agent-harness/internal/llm"
	"github.com/zouyilin0911/agent-harness/internal/loop"
	"github.com/zouyilin0911/agent-harness/internal/memory"
	"github.com/zouyilin0911/agent-harness/internal/policy"
	"github.com/zouyilin0911/agent-harness/internal/sandbox"
	"github.com/zouyilin0911/agent-harness/internal/schema"
	"github.com/zouyilin0911/agent-harness/internal/tools"
)

// scriptedProvider 模拟一次"写文件然后收尾"的模型行为。
type scriptedProvider struct {
	step  int
	usage schema.Usage
}

func (*scriptedProvider) Name() string { return "scripted" }

func (p *scriptedProvider) Chat(_ context.Context, _ llm.Request) (*llm.Response, error) {
	p.step++
	p.usage = schema.Usage{PromptTokens: 100 * p.step, CompletionTokens: 10, TotalTokens: 110 * p.step, CachedTokens: 80 * p.step}
	var call schema.ToolCall
	if p.step == 1 {
		call = schema.ToolCall{ID: "c1", Name: "write", Arguments: map[string]any{"path": "out.txt", "content": "hello"}}
	} else {
		call = schema.ToolCall{ID: "c2", Name: "finish", Arguments: map[string]any{"summary": "done"}}
	}
	return &llm.Response{
		Message: schema.Message{Role: schema.RoleAssistant, ToolCalls: []schema.ToolCall{call}},
		Usage:   p.usage,
	}, nil
}

// recordRun 用当前 loop 真跑一遍，把事件写成 events.jsonl，返回录制的 trace。
func recordRun(t *testing.T, dir, task string) Trace {
	t.Helper()
	workDir := t.TempDir()
	policyCfg := sandbox.DefaultPolicy()
	policyCfg.WorkDir = workDir
	runner, err := sandbox.NewLocalRunner(policyCfg)
	if err != nil {
		t.Fatalf("NewLocalRunner: %v", err)
	}
	registry := tools.NewRegistry()
	for _, tool := range tools.NewBuiltinSet(workDir, runner) {
		if err := registry.Register(tool); err != nil {
			t.Fatalf("register: %v", err)
		}
	}

	bus := event.NewBus()
	sink := event.NewMemorySink()
	bus.AddSink(sink)

	engine, err := loop.New(loop.Options{
		RunID:           "run-recorded",
		AgentID:         "main",
		Model:           "scripted",
		SystemPrompt:    "recorded",
		Provider:        &scriptedProvider{},
		Tools:           registry,
		Memory:          memory.NewMemStore(),
		Bus:             bus,
		MaxSteps:        4,
		RecordAssistant: true,
	})
	if err != nil {
		t.Fatalf("loop.New: %v", err)
	}
	ctx := policy.WithAuthorizer(context.Background(), &policy.Engine{Auto: true})
	if _, err := engine.Run(ctx, task); err != nil {
		t.Fatalf("Run: %v", err)
	}

	events := sink.Events()
	var lines []string
	for _, ev := range events {
		data, err := json.Marshal(ev)
		if err != nil {
			t.Fatalf("marshal event: %v", err)
		}
		lines = append(lines, string(data))
	}
	if err := os.WriteFile(filepath.Join(dir, "events.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatalf("write events: %v", err)
	}
	trace, err := TraceFromEvents(events)
	if err != nil {
		t.Fatalf("TraceFromEvents: %v", err)
	}
	return trace
}

// 端到端：录制 → 写用例 → 重放 → 与金标准比对。
func TestCaseReplayMatchesRecordedTrace(t *testing.T) {
	dir := t.TempDir()
	recorded := recordRun(t, dir, "write a file then finish")

	caseJSON, _ := json.Marshal(Case{Name: "write-then-finish", Task: "write a file then finish"})
	if err := os.WriteFile(filepath.Join(dir, "case.json"), caseJSON, 0o644); err != nil {
		t.Fatalf("write case.json: %v", err)
	}

	c, err := LoadCase(dir)
	if err != nil {
		t.Fatalf("LoadCase: %v", err)
	}
	if c.Events != "events.jsonl" || c.Golden != "golden.json" {
		t.Fatalf("defaults not applied: %+v", c)
	}

	res, err := c.Run(context.Background(), dir)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Err != nil {
		t.Fatalf("replay failed: %v", res.Err)
	}
	if diff := Failed(Compare(recorded, res.Trace, c.Tolerance)); len(diff) != 0 {
		t.Fatalf("replay should match the recording, diffs = %+v\nrecorded=%+v\nreplay=%+v", diff, recorded, res.Trace)
	}
	if names := res.Trace.ToolNames(); len(names) != 2 || names[0] != "write" || names[1] != "finish" {
		t.Fatalf("replay tool sequence = %v", names)
	}
}

// 重放必须写临时目录：不能污染用例目录，也不能依赖上一次的残留。
func TestCaseReplayUsesIsolatedWorkdir(t *testing.T) {
	dir := t.TempDir()
	recordRun(t, dir, "write a file then finish")
	caseJSON, _ := json.Marshal(Case{Name: "isolated", Task: "write a file then finish"})
	os.WriteFile(filepath.Join(dir, "case.json"), caseJSON, 0o644)

	c, err := LoadCase(dir)
	if err != nil {
		t.Fatalf("LoadCase: %v", err)
	}
	if _, err := c.Run(context.Background(), dir); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "out.txt")); err == nil {
		t.Fatal("replay wrote into the case directory; it must use a temp workdir")
	}
}

// 金标准能存取，且被人为改动后比对会失败（防止"永远绿的评测"）。
func TestGoldenRoundTripAndRegression(t *testing.T) {
	dir := t.TempDir()
	recorded := recordRun(t, dir, "write a file then finish")

	goldenPath := filepath.Join(dir, "golden.json")
	if err := SaveTrace(goldenPath, recorded); err != nil {
		t.Fatalf("SaveTrace: %v", err)
	}
	loaded, err := LoadGolden(goldenPath)
	if err != nil {
		t.Fatalf("LoadGolden: %v", err)
	}
	if loaded.Steps != recorded.Steps || len(loaded.Tools) != len(recorded.Tools) {
		t.Fatalf("golden roundtrip lost data: %+v", loaded)
	}

	loaded.Steps += 5
	if diff := Failed(Compare(loaded, recorded, DefaultTolerance())); len(diff) == 0 {
		t.Fatal("step regression must be detected")
	}
}
