package skills

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCreateToolSmokeAndReload(t *testing.T) {
	root := t.TempDir()
	creator := NewCreateTool(root, nil, "test")
	source := "import json, sys\nargs = json.load(sys.stdin)\nprint('hello ' + str(args.get('name', 'world')))\n"

	result := creator.Execute(context.Background(), map[string]any{
		"name":        "hello_tool",
		"description": "echo a greeting for the given name",
		"parameters":  `{"type":"object","properties":{"name":{"type":"string"}},"required":["name"]}`,
		"source":      source,
		"sample_args": `{"name":"harness"}`,
	})
	if result.IsError {
		t.Fatalf("create_tool failed: %s", result.Content)
	}
	for _, want := range []string{"created as validated", "status: validated", "smoke output: hello harness"} {
		if !strings.Contains(result.Content, want) {
			t.Fatalf("result = %q, want %q", result.Content, want)
		}
	}

	for _, name := range []string{"tool.json", "main.py", "SKILL.md"} {
		if _, err := os.Stat(filepath.Join(root, "hello_tool", name)); err != nil {
			t.Fatalf("expected file %s: %v", name, err)
		}
	}

	loaded, err := LoadDir(root, root)
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if len(loaded) != 1 || loaded[0].Name() != "hello_tool" {
		t.Fatalf("loaded = %+v", loaded)
	}
	if loaded[0].Manifest.Status != "validated" {
		t.Fatalf("status = %q, want validated", loaded[0].Manifest.Status)
	}

	call := loaded[0].Execute(context.Background(), map[string]any{"name": "agent"})
	if call.IsError {
		t.Fatalf("execute reloaded tool: %s", call.Content)
	}
	if !strings.Contains(call.Content, "hello agent") {
		t.Fatalf("output = %q, want hello agent", call.Content)
	}
}
