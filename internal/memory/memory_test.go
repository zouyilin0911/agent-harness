package memory

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/zouyilin0911/ai_agent/internal/schema"
)

func TestJSONLStoreRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "runs", "run-1", "messages.jsonl")
	store, err := NewJSONLStore(path)
	if err != nil {
		t.Fatalf("NewJSONLStore: %v", err)
	}
	messages := []schema.Message{
		{Role: schema.RoleUser, Content: "hello harness"},
		{Role: schema.RoleAssistant, ToolCalls: []schema.ToolCall{
			{ID: "call-1", Name: "list_dir", Arguments: map[string]any{"path": "."}},
		}},
		{Role: schema.RoleTool, ToolCallID: "call-1", Name: "list_dir", Content: "hello.txt"},
	}
	ctx := context.Background()
	for _, msg := range messages {
		if err := store.Append(ctx, msg); err != nil {
			t.Fatalf("Append: %v", err)
		}
	}
	if store.Len() != 3 {
		t.Fatalf("Len = %d, want 3", store.Len())
	}
	if store.EstimateTokens() <= 0 {
		t.Fatal("EstimateTokens should be positive")
	}

	reopened, err := NewJSONLStore(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	got, err := reopened.Messages(ctx)
	if err != nil {
		t.Fatalf("Messages: %v", err)
	}
	if !reflect.DeepEqual(got, messages) {
		t.Fatalf("messages = %#v, want %#v", got, messages)
	}
}

func TestMemStore(t *testing.T) {
	ctx := context.Background()
	store := NewMemStore()
	if err := store.Append(ctx, schema.Message{Role: schema.RoleUser, Content: "one"}); err != nil {
		t.Fatalf("Append: %v", err)
	}
	if err := store.Append(ctx, schema.Message{Role: schema.RoleAssistant, Content: "two"}); err != nil {
		t.Fatalf("Append: %v", err)
	}
	if store.Len() != 2 {
		t.Fatalf("Len = %d, want 2", store.Len())
	}
	msgs, err := store.Messages(ctx)
	if err != nil {
		t.Fatalf("Messages: %v", err)
	}
	if len(msgs) != 2 || msgs[0].Content != "one" || msgs[1].Content != "two" {
		t.Fatalf("unexpected messages: %#v", msgs)
	}
}
