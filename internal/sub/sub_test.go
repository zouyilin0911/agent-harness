package sub

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zouyilin0911/agent-harness/internal/event"
	"github.com/zouyilin0911/agent-harness/internal/llm"
	"github.com/zouyilin0911/agent-harness/internal/loop"
	"github.com/zouyilin0911/agent-harness/internal/memory"
	"github.com/zouyilin0911/agent-harness/internal/schema"
	"github.com/zouyilin0911/agent-harness/internal/tools"
)

func testTools(t *testing.T, root string) *tools.Registry {
	t.Helper()
	reg := tools.NewRegistry()
	reg.MustRegister(tools.NewBuiltinSet(root, nil)...)
	return reg
}

func TestRunEventTreeAndMemoryIsolation(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "input.txt"), []byte("child-data"), 0o644); err != nil {
		t.Fatalf("write input: %v", err)
	}
	provider := llm.NewFakeProvider(
		llm.Response{Message: schema.Message{
			Role: schema.RoleAssistant,
			ToolCalls: []schema.ToolCall{
				{ID: "call-1", Name: "read", Arguments: map[string]any{"path": "input.txt"}},
			},
		}},
		llm.Response{Message: schema.Message{
			Role: schema.RoleAssistant,
			ToolCalls: []schema.ToolCall{
				{ID: "call-2", Name: "finish", Arguments: map[string]any{"summary": "child summary"}},
			},
		}},
	)
	bus := event.NewBus()
	sink := event.NewMemorySink()
	bus.AddSink(sink)
	parentStore := memory.NewMemStore()

	result := Run(context.Background(), Config{
		RunID:         "run-sub",
		ParentAgentID: "parent-1",
		SystemPrompt:  "test sub prompt",
		Provider:      provider,
		Bus:           bus,
		Tools:         testTools(t, root),
		MaxSteps:      4,
		MaxTokens:     10000,
	}, "read input")
	if result.Err != nil {
		t.Fatalf("Run: %v", result.Err)
	}
	if result.AgentID == "parent-1" || !strings.HasPrefix(result.AgentID, "parent-1/sub-") {
		t.Fatalf("child agent id = %q", result.AgentID)
	}
	if result.Summary != "child summary" || result.Steps != 2 {
		t.Fatalf("summary = %q steps = %d", result.Summary, result.Steps)
	}
	if len([]rune(result.Summary)) > 2000 {
		t.Fatalf("summary too long: %d runes", len([]rune(result.Summary)))
	}
	if parentStore.Len() != 0 {
		t.Fatalf("parent memory received %d child messages", parentStore.Len())
	}

	childEvents := 0
	started, finished := false, false
	for _, ev := range sink.Events() {
		if ev.AgentID != result.AgentID {
			continue
		}
		childEvents++
		if ev.ParentAgentID != "parent-1" {
			t.Fatalf("child event parent = %q, want parent-1", ev.ParentAgentID)
		}
		switch ev.Kind {
		case schema.KindRunStarted:
			started = true
		case schema.KindRunFinished:
			finished = true
		}
	}
	if childEvents == 0 || !started || !finished {
		t.Fatalf("child events=%d started=%v finished=%v", childEvents, started, finished)
	}
}

func TestParentMemoryContainsOnlySummary(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "input.txt"), []byte("child-data"), 0o644); err != nil {
		t.Fatalf("write input: %v", err)
	}
	childProvider := llm.NewFakeProvider(
		llm.Response{Message: schema.Message{
			Role: schema.RoleAssistant,
			ToolCalls: []schema.ToolCall{
				{ID: "child-1", Name: "read", Arguments: map[string]any{"path": "input.txt"}},
			},
		}},
		llm.Response{Message: schema.Message{
			Role: schema.RoleAssistant,
			ToolCalls: []schema.ToolCall{
				{ID: "child-2", Name: "finish", Arguments: map[string]any{"summary": "child summary"}},
			},
		}},
	)
	childTools := testTools(t, root)
	spawn := tools.NewSpawnTool(func(ctx context.Context, task, role string, steps int) (string, error) {
		result := Run(ctx, Config{
			RunID:         "run-parent",
			ParentAgentID: "main",
			Provider:      childProvider,
			Bus:           event.NewBus(),
			Tools:         childTools,
			MaxSteps:      4,
			MaxTokens:     10000,
		}, task)
		if result.Err != nil {
			return "", result.Err
		}
		return result.Summary, nil
	})
	parentRegistry := testTools(t, root)
	parentRegistry.MustRegister(spawn)
	parentStore := memory.NewMemStore()
	parentProvider := llm.NewFakeProvider(
		llm.Response{Message: schema.Message{
			Role: schema.RoleAssistant,
			ToolCalls: []schema.ToolCall{
				{ID: "parent-1", Name: tools.SpawnAgentToolName, Arguments: map[string]any{"task": "child task"}},
			},
		}},
		llm.Response{Message: schema.Message{
			Role: schema.RoleAssistant,
			ToolCalls: []schema.ToolCall{
				{ID: "parent-2", Name: "finish", Arguments: map[string]any{"summary": "parent done"}},
			},
		}},
	)
	engine, err := loop.New(loop.Options{
		RunID:     "run-parent",
		AgentID:   "main",
		Model:     "fake",
		Provider:  parentProvider,
		Tools:     parentRegistry,
		Memory:    parentStore,
		Bus:       event.NewBus(),
		MaxSteps:  4,
		MaxTokens: 10000,
	})
	if err != nil {
		t.Fatalf("loop.New: %v", err)
	}
	if _, err := engine.Run(context.Background(), "delegate"); err != nil {
		t.Fatalf("parent Run: %v", err)
	}
	msgs, err := parentStore.Messages(context.Background())
	if err != nil {
		t.Fatalf("parent messages: %v", err)
	}
	if len(msgs) != 5 {
		t.Fatalf("parent memory has %d messages, want 5", len(msgs))
	}
	foundSummary := false
	for _, msg := range msgs {
		if strings.Contains(msg.Content, "child-data") {
			t.Fatalf("parent memory leaked child content: %q", msg.Content)
		}
		if msg.Role == schema.RoleTool && msg.Name == "read" {
			t.Fatal("parent memory leaked child tool message")
		}
		if msg.Role == schema.RoleTool && msg.Name == tools.SpawnAgentToolName {
			foundSummary = msg.Content == "child summary"
		}
	}
	if !foundSummary {
		t.Fatal("parent memory did not receive child summary")
	}
}

func TestRejectsSpawnAgentInChildTools(t *testing.T) {
	reg := testTools(t, t.TempDir())
	reg.MustRegister(tools.NewSpawnTool(nil))
	result := Run(context.Background(), Config{
		RunID:         "run-recursive",
		ParentAgentID: "parent",
		Provider:      llm.NewFakeProvider(),
		Bus:           event.NewBus(),
		Tools:         reg,
		MaxSteps:      2,
		MaxTokens:     1000,
	}, "try to recurse")
	if result.Err == nil || !strings.Contains(result.Err.Error(), "must not expose spawn_agent") {
		t.Fatalf("Err = %v, want recursive guard error", result.Err)
	}
	if result.FinishReason != "config error" {
		t.Fatalf("FinishReason = %q, want config error", result.FinishReason)
	}
	if result.Summary == "" {
		t.Fatal("config error result should include a summary")
	}
}

func TestRunTruncatesSummary(t *testing.T) {
	summary := strings.Repeat("x", 2500)
	provider := llm.NewFakeProvider(llm.Response{Message: schema.Message{
		Role: schema.RoleAssistant,
		ToolCalls: []schema.ToolCall{
			{ID: "call-1", Name: "finish", Arguments: map[string]any{"summary": summary}},
		},
	}})
	result := Run(context.Background(), Config{
		RunID:         "run-truncate",
		ParentAgentID: "parent-2",
		Provider:      provider,
		Bus:           event.NewBus(),
		Tools:         testTools(t, t.TempDir()),
		MaxSteps:      2,
		MaxTokens:     10000,
	}, "finish with long summary")
	if result.Err != nil {
		t.Fatalf("Run: %v", result.Err)
	}
	if got := len([]rune(result.Summary)); got != 2000 {
		t.Fatalf("summary runes = %d, want 2000", got)
	}
}

func TestRunMaxStepsBudget(t *testing.T) {
	step := llm.Response{Message: schema.Message{
		Role: schema.RoleAssistant,
		ToolCalls: []schema.ToolCall{
			{ID: "call-1", Name: "list", Arguments: map[string]any{"path": "."}},
		},
	}}
	provider := llm.NewFakeProvider(step, step, step)
	result := Run(context.Background(), Config{
		RunID:         "run-budget",
		ParentAgentID: "parent-3",
		Provider:      provider,
		Bus:           event.NewBus(),
		Tools:         testTools(t, t.TempDir()),
		MaxSteps:      2,
		MaxTokens:     10000,
	}, "run until max steps")
	if result.Err == nil {
		t.Fatal("expected max steps error")
	}
	if result.FinishReason != "max steps" {
		t.Fatalf("finish reason = %q, want max steps", result.FinishReason)
	}
	if result.Steps != 2 {
		t.Fatalf("steps = %d, want 2", result.Steps)
	}
}
