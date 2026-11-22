package loop

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/zouyilin0911/ai_agent/internal/event"
	"github.com/zouyilin0911/ai_agent/internal/llm"
	"github.com/zouyilin0911/ai_agent/internal/memory"
	"github.com/zouyilin0911/ai_agent/internal/schema"
	"github.com/zouyilin0911/ai_agent/internal/tools"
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
	wantTools := []string{"list_dir", "write_file", "finish"}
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

func TestEngineDetectsStuckLoop(t *testing.T) {
	root := t.TempDir()
	makeStep := func() llm.Response {
		return llm.Response{Message: schema.Message{
			Role: schema.RoleAssistant,
			ToolCalls: []schema.ToolCall{
				{Name: "list_dir", Arguments: map[string]any{"path": "."}},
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
