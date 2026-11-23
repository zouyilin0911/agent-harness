package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zouyilin0911/ai_agent/internal/memory"
)

func TestMemoryNoteWritesCandidateOnly(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	store, err := memory.NewFactStore(root)
	if err != nil {
		t.Fatal(err)
	}
	tool := NewMemoryNoteTool(store, "run-42")
	res := tool.Execute(ctx, map[string]any{"text": "user prefers terse summaries"})
	if res.IsError {
		t.Fatalf("execute failed: %s", res.Content)
	}
	path := filepath.Join(root, "session", "run-42", "candidates.md")
	data, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), "terse summaries") {
		t.Fatalf("candidate = %q err = %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(root, "user")); err == nil {
		// 目录本身由 FactStore 创建，但里面不应出现任何事实文件。
		entries, _ := os.ReadDir(filepath.Join(root, "user"))
		if len(entries) != 0 {
			t.Fatalf("agent wrote directly to user/: %v", entries)
		}
	}
	if res := tool.Execute(ctx, map[string]any{"text": "TOKEN_HUB_APIKEY=sk-abc123"}); !res.IsError {
		t.Fatal("credential candidate was accepted")
	}
}

func TestMemoryRecallTool(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	dataDir := t.TempDir()
	store, err := memory.NewFactStore(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Put(ctx, memory.FactProject, memory.Fact{
		Subject: "arch/index",
		Body:    "## 决策\n派生索引放在 var/index，删除后重建。",
	}); err != nil {
		t.Fatal(err)
	}
	idx, err := memory.NewIndex(dataDir, root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := idx.Rebuild(ctx, false); err != nil {
		t.Fatal(err)
	}
	tool := NewMemoryRecallTool(idx)
	res := tool.Execute(ctx, map[string]any{"query": "索引", "k": float64(3)})
	if res.IsError || !strings.Contains(res.Content, "arch/index") {
		t.Fatalf("recall result = %+v", res)
	}
}
