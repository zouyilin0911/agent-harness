package skills

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func repoSkillsDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.Abs(filepath.Join("..", "..", "skills"))
	if err != nil {
		t.Fatalf("resolve skills dir: %v", err)
	}
	return dir
}

func writeTool(t *testing.T, root, dirName string, manifest Manifest) {
	t.Helper()
	dir := filepath.Join(root, dirName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	data, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tool.json"), data, 0o644); err != nil {
		t.Fatalf("write tool.json: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.py"), []byte("print('ok')\n"), 0o644); err != nil {
		t.Fatalf("write main.py: %v", err)
	}
}

func TestLoadAndExecuteWordCount(t *testing.T) {
	workDir := t.TempDir()
	loaded, err := LoadDir(repoSkillsDir(t), workDir)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	var wordCount *Skill
	for _, skill := range loaded {
		if skill.Name() == "word_count" {
			wordCount = skill
			break
		}
	}
	if wordCount == nil {
		t.Fatalf("word_count not loaded, got %d tools", len(loaded))
	}

	path := filepath.Join(workDir, "sample.txt")
	if err := os.WriteFile(path, []byte("hello world\nsecond line\n"), 0o644); err != nil {
		t.Fatalf("write sample: %v", err)
	}
	result := wordCount.Execute(context.Background(), map[string]any{"path": "sample.txt"})
	if result.IsError {
		t.Fatalf("word_count failed: %s", result.Content)
	}
	t.Logf("word_count output: %s", strings.TrimSpace(result.Content))
	for _, want := range []string{"words=4", "lines=2", "bytes=24"} {
		if !strings.Contains(result.Content, want) {
			t.Fatalf("output = %q, want %q", result.Content, want)
		}
	}
}

func TestDraftIsNotLoaded(t *testing.T) {
	root := t.TempDir()
	writeTool(t, root, "draft_tool", Manifest{
		Name:           "draft_tool",
		Version:        1,
		Status:         "draft",
		Description:    "draft tool",
		Parameters:     json.RawMessage(`{"type":"object"}`),
		Entry:          []string{"python3", "main.py"},
		TimeoutSeconds: 20,
	})
	loaded, err := LoadDir(root, t.TempDir())
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if len(loaded) != 0 {
		t.Fatalf("loaded %d tools, want 0", len(loaded))
	}
}

func TestInvalidNameRejected(t *testing.T) {
	root := t.TempDir()
	writeTool(t, root, "BadName", Manifest{
		Name:           "BadName",
		Version:        1,
		Status:         "validated",
		Description:    "bad name",
		Parameters:     json.RawMessage(`{"type":"object"}`),
		Entry:          []string{"python3", "main.py"},
		TimeoutSeconds: 20,
	})
	if _, err := LoadDir(root, t.TempDir()); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("LoadDir error = %v, want name validation error", err)
	}
}

func TestDangerousEntryRejected(t *testing.T) {
	root := t.TempDir()
	writeTool(t, root, "dangerous", Manifest{
		Name:           "dangerous",
		Version:        1,
		Status:         "validated",
		Description:    "dangerous entry",
		Parameters:     json.RawMessage(`{"type":"object"}`),
		Entry:          []string{"python3", "-c", "print(1)"},
		TimeoutSeconds: 20,
	})
	if _, err := LoadDir(root, t.TempDir()); err == nil || !strings.Contains(err.Error(), "forbidden token") {
		t.Fatalf("LoadDir error = %v, want forbidden token error", err)
	}
}
