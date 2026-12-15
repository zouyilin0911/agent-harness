package loop

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zouyilin0911/agent-harness/internal/blob"
	"github.com/zouyilin0911/agent-harness/internal/event"
	"github.com/zouyilin0911/agent-harness/internal/llm"
	"github.com/zouyilin0911/agent-harness/internal/memory"
	"github.com/zouyilin0911/agent-harness/internal/schema"
	"github.com/zouyilin0911/agent-harness/internal/tools"
)

// scriptedProvider 第一轮读大文件，第二轮收尾。
type scriptedProvider struct{ step int }

func (p *scriptedProvider) Name() string { return "scripted" }

func (p *scriptedProvider) Chat(_ context.Context, _ llm.Request) (*llm.Response, error) {
	p.step++
	call := schema.ToolCall{ID: "c1", Name: "read", Arguments: map[string]any{"path": "big.txt"}}
	if p.step > 1 {
		call = schema.ToolCall{ID: "c2", Name: "finish", Arguments: map[string]any{"summary": "done"}}
	}
	return &llm.Response{Message: schema.Message{Role: schema.RoleAssistant, ToolCalls: []schema.ToolCall{call}}}, nil
}

// 超阈值的工具结果应落 blob，上下文只留 head + 指针 + tail，且能用 read_blob 读回原文。
func TestEngineSpillsLargeToolResults(t *testing.T) {
	root := t.TempDir()
	big := strings.Repeat("0123456789abcdef", 1500) // 24KB
	if err := os.WriteFile(filepath.Join(root, "big.txt"), []byte(big), 0o644); err != nil {
		t.Fatal(err)
	}

	dataDir := t.TempDir()
	blobs, err := blob.New(dataDir, "run-spill")
	if err != nil {
		t.Fatalf("blob.New: %v", err)
	}

	bus := event.NewBus()
	bus.AddSink(event.NewMemorySink())
	store := memory.NewMemStore()
	registry := tools.NewRegistry()
	registry.MustRegister(tools.NewBuiltinSet(root, nil)...)
	registry.MustRegister(tools.NewReadBlobTool(blobs))

	engine, err := New(Options{
		RunID:           "run-spill",
		AgentID:         "main",
		Model:           "scripted",
		SystemPrompt:    "test",
		Provider:        &scriptedProvider{},
		Tools:           registry,
		Memory:          store,
		Bus:             bus,
		MaxSteps:        4,
		MaxTokens:       200000,
		ToolResultChars: 6000,
		Blobs:           blobs,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := engine.Run(context.Background(), "read big.txt"); err != nil {
		t.Fatalf("Run: %v", err)
	}

	msgs, err := store.Messages(context.Background())
	if err != nil {
		t.Fatalf("Messages: %v", err)
	}
	var toolContent string
	for _, msg := range msgs {
		if msg.Role == schema.RoleTool && strings.Contains(msg.Content, "read_blob id=") {
			toolContent = msg.Content
		}
	}
	if toolContent == "" {
		t.Fatal("no spilled tool message recorded")
	}
	if len(toolContent) > 6000+300 {
		t.Fatalf("tool result not spilled: %d bytes", len(toolContent))
	}
	id := memory.SpillMarkerID(toolContent)
	if id == "" {
		t.Fatalf("missing blob marker: %q", toolContent)
	}
	if !strings.Contains(toolContent, "0123456789abcdef") {
		t.Fatalf("head missing from preview")
	}

	data, err := blobs.Get(id)
	if err != nil || string(data) != big {
		t.Fatalf("blob mismatch: len=%d err=%v", len(data), err)
	}

	// read_blob 能按 id 读回。
	res := tools.NewReadBlobTool(blobs).Execute(context.Background(), map[string]any{"id": id, "limit": float64(10)})
	if res.IsError {
		t.Fatalf("read_blob failed: %s", res.Content)
	}
	if !strings.HasPrefix(res.Content, "0123456789abcdef") {
		t.Fatalf("read_blob content = %q", res.Content[:20])
	}
}
