package loop

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/zouyilin0911/agent-harness/internal/event"
	"github.com/zouyilin0911/agent-harness/internal/llm"
	"github.com/zouyilin0911/agent-harness/internal/memory"
	"github.com/zouyilin0911/agent-harness/internal/schema"
	"github.com/zouyilin0911/agent-harness/internal/tools"
)

func newTestEngine(t *testing.T, provider llm.Provider, root string) (*Engine, *memory.MemStore, *event.MemorySink) {
	t.Helper()
	bus := event.NewBus()
	sink := event.NewMemorySink()
	bus.AddSink(sink)
	store := memory.NewMemStore()
	registry := tools.NewRegistry()
	registry.MustRegister(tools.NewBuiltinSet(root, nil)...)

	engine, err := New(Options{
		RunID:        "run-test",
		AgentID:      "main",
		Model:        "fake",
		SystemPrompt: "test system prompt",
		Provider:     provider,
		Tools:        registry,
		Memory:       store,
		Bus:          bus,
		MaxSteps:     8,
		MaxTokens:    200000,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return engine, store, sink
}

func TestEngineFakeThreeTurns(t *testing.T) {
	root := t.TempDir()
	engine, store, sink := newTestEngine(t, llm.NewDefaultFakeProvider(), root)
	ctx := context.Background()

	result, err := engine.Run(ctx, "list the workspace and write hello.txt")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.Output != "listed workspace and wrote hello.txt" {
		t.Fatalf("summary = %q", result.Output)
	}
	if result.Steps != 3 {
		t.Fatalf("steps = %d, want 3", result.Steps)
	}
	wantTools := []string{"list", "write", "finish"}
	if !reflect.DeepEqual(result.ToolCalls, wantTools) {
		t.Fatalf("tool calls = %v, want %v", result.ToolCalls, wantTools)
	}
	if result.Usage.TotalTokens != 480 {
		t.Fatalf("total tokens = %d, want 480", result.Usage.TotalTokens)
	}

	wantKinds := []schema.EventKind{
		schema.KindRunStarted,
		schema.KindLLMRequest, schema.KindLLMResponse, schema.KindToolCall, schema.KindToolResult,
		schema.KindLLMRequest, schema.KindLLMResponse, schema.KindToolCall, schema.KindToolResult,
		schema.KindLLMRequest, schema.KindLLMResponse, schema.KindToolCall, schema.KindToolResult,
		schema.KindRunFinished,
	}
	if got := sink.Kinds(); !reflect.DeepEqual(got, wantKinds) {
		t.Fatalf("event kinds = %v, want %v", got, wantKinds)
	}
	for i, ev := range sink.Events() {
		if ev.Seq != int64(i+1) {
			t.Fatalf("event %d seq = %d, want %d", i, ev.Seq, i+1)
		}
		if ev.RunID != "run-test" || ev.AgentID != "main" {
			t.Fatalf("event %d has wrong identity: %+v", i, ev)
		}
	}

	msgs, err := store.Messages(ctx)
	if err != nil {
		t.Fatalf("Messages: %v", err)
	}
	if len(msgs) != 7 {
		t.Fatalf("memory messages = %d, want 7", len(msgs))
	}
	wantRoles := []schema.Role{
		schema.RoleUser,
		schema.RoleAssistant, schema.RoleTool,
		schema.RoleAssistant, schema.RoleTool,
		schema.RoleAssistant, schema.RoleTool,
	}
	for i, msg := range msgs {
		if msg.Role != wantRoles[i] {
			t.Fatalf("message %d role = %s, want %s", i, msg.Role, wantRoles[i])
		}
	}
	if got := msgs[len(msgs)-1].Content; got != "listed workspace and wrote hello.txt" {
		t.Fatalf("last tool content = %q", got)
	}

	data, err := os.ReadFile(filepath.Join(root, "hello.txt"))
	if err != nil {
		t.Fatalf("read hello.txt: %v", err)
	}
	if string(data) != "hello harness\n" {
		t.Fatalf("hello.txt = %q", string(data))
	}
}

func TestEngineFailsWhenEventStoreFails(t *testing.T) {
	bus := event.NewBus()
	bus.AddSink(&failFirstSink{})
	store := memory.NewMemStore()
	registry := tools.NewRegistry()
	registry.MustRegister(tools.NewBuiltinSet(t.TempDir(), nil)...)
	engine, err := New(Options{
		RunID:     "run-emit",
		AgentID:   "main",
		Model:     "fake",
		Provider:  llm.NewDefaultFakeProvider(),
		Tools:     registry,
		Memory:    store,
		Bus:       bus,
		MaxSteps:  3,
		MaxTokens: 1000,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	result, err := engine.Run(context.Background(), "trigger emit failure")
	if err == nil {
		t.Fatal("expected event store error")
	}
	if result.FinishReason != "event store failed" {
		t.Fatalf("finish reason = %q, want event store failed", result.FinishReason)
	}
}

type failFirstSink struct {
	calls int
}

func (s *failFirstSink) Emit(schema.Event) error {
	s.calls++
	if s.calls == 1 {
		return errors.New("disk full")
	}
	return nil
}

func (*failFirstSink) Close() error { return nil }

type recordingTool struct {
	calls int
}

func (*recordingTool) Name() string        { return "record" }
func (*recordingTool) Description() string { return "record a tool call for assertions" }
func (*recordingTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object"}`)
}
func (t *recordingTool) Execute(context.Context, map[string]any) tools.Result {
	t.calls++
	return tools.Result{Content: "recorded"}
}

func TestBudgetStopsBeforeToolExecution(t *testing.T) {
	bus := event.NewBus()
	sink := event.NewMemorySink()
	bus.AddSink(sink)
	store := memory.NewMemStore()
	registry := tools.NewRegistry()
	recorder := &recordingTool{}
	registry.MustRegister(recorder)

	provider := llm.NewFakeProvider(llm.Response{
		Message: schema.Message{
			Role: schema.RoleAssistant,
			ToolCalls: []schema.ToolCall{
				{ID: "call-1", Name: "record", Arguments: map[string]any{}},
			},
		},
		Usage: schema.Usage{PromptTokens: 100, CompletionTokens: 50, TotalTokens: 150},
	})
	engine, err := New(Options{
		RunID:     "run-budget",
		AgentID:   "main",
		Model:     "fake",
		Provider:  provider,
		Tools:     registry,
		Memory:    store,
		Bus:       bus,
		MaxSteps:  3,
		MaxTokens: 100,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	result, err := engine.Run(context.Background(), "over budget")
	if err == nil || !strings.Contains(err.Error(), "token budget exceeded") {
		t.Fatalf("Run error = %v, want token budget exceeded", err)
	}
	if result.FinishReason != "token budget exceeded" {
		t.Fatalf("finish reason = %q, want token budget exceeded", result.FinishReason)
	}
	if recorder.calls != 0 {
		t.Fatalf("tool was called %d times, want 0", recorder.calls)
	}
	for _, kind := range sink.Kinds() {
		if kind == schema.KindToolCall {
			t.Fatal("tool.call event should not be emitted after budget failure")
		}
	}
}

func TestEngineDetectsStuckLoop(t *testing.T) {
	root := t.TempDir()
	makeStep := func() llm.Response {
		return llm.Response{Message: schema.Message{
			Role: schema.RoleAssistant,
			ToolCalls: []schema.ToolCall{
				{Name: "list", Arguments: map[string]any{"path": "."}},
			},
		}}
	}
	provider := llm.NewFakeProvider(makeStep(), makeStep(), makeStep())
	engine, _, sink := newTestEngine(t, provider, root)

	result, err := engine.Run(context.Background(), "loop forever")
	if err == nil {
		t.Fatal("expected stuck detection error")
	}
	if !strings.Contains(err.Error(), "stuck detected") {
		t.Fatalf("error = %q, want stuck detected", err.Error())
	}
	if result.Steps != 3 {
		t.Fatalf("steps = %d, want 3", result.Steps)
	}
	if len(result.ToolCalls) != 2 {
		t.Fatalf("executed tool calls = %d, want 2", len(result.ToolCalls))
	}
	kinds := sink.Kinds()
	if len(kinds) == 0 || kinds[len(kinds)-1] != schema.KindRunError {
		t.Fatalf("last event = %v, want %s", kinds, schema.KindRunError)
	}
}

// EnvNotice 必须只出现在会话的第一条 user 消息里。
// 放进 system prompt 会让它随 cwd 变化，跨会话前缀就永远对不上；
// 每条消息都注入则白烧 token。
func TestEnvNoticeInjectedOnceAtSessionStart(t *testing.T) {
	root := t.TempDir()
	finish := func(summary string) llm.Response {
		return llm.Response{
			Message: schema.Message{
				Role:      schema.RoleAssistant,
				ToolCalls: []schema.ToolCall{{Name: tools.FinishToolName, Arguments: map[string]any{"summary": summary}}},
			},
			Usage: schema.Usage{PromptTokens: 100, CompletionTokens: 10, TotalTokens: 110},
		}
	}
	engine, store, _ := newTestEngine(t, llm.NewFakeProvider(finish("one"), finish("two")), root)

	env := "<environment>\ncwd: /tmp/ws\ndate: 2026-11-24\n</environment>"
	engine.envNotice = env
	ctx := context.Background()

	if _, err := engine.Run(ctx, "first task"); err != nil {
		t.Fatalf("Run: %v", err)
	}
	msgs, err := store.Messages(ctx)
	if err != nil {
		t.Fatalf("messages: %v", err)
	}
	if len(msgs) == 0 || !strings.HasPrefix(msgs[0].Content, env) {
		t.Fatalf("first message missing env notice: %+v", msgs[0])
	}
	if !strings.Contains(msgs[0].Content, "first task") {
		t.Fatalf("task text lost: %q", msgs[0].Content)
	}
	if strings.Contains(engine.systemPrompt, "cwd:") {
		t.Fatalf("system prompt must stay session-independent: %q", engine.systemPrompt)
	}

	// 第二轮：历史已存在，不应再次注入。
	before := len(msgs)
	if _, err := engine.Run(ctx, "second task"); err != nil {
		t.Fatalf("second Run: %v", err)
	}
	msgs, err = store.Messages(ctx)
	if err != nil {
		t.Fatalf("messages: %v", err)
	}
	for _, msg := range msgs[before:] {
		if strings.Contains(msg.Content, "<environment>") {
			t.Fatalf("env notice injected twice: %q", msg.Content)
		}
	}
}
