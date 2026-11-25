package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newEditFixture(t *testing.T, content string) (string, *editTool) {
	t.Helper()
	root := t.TempDir()
	target := filepath.Join(root, "main.go")
	if err := os.WriteFile(target, []byte(content), 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	tool := newEditToolWithScopes(mustScopes(root), newTurnState()).(*editTool)
	return root, tool
}

func TestEditReplacesSingleOccurrence(t *testing.T) {
	root, tool := newEditFixture(t, "func main() {\n\tprintln(1)\n}\n")
	res := tool.Execute(context.Background(), map[string]any{
		"path":       "main.go",
		"old_string": "println(1)",
		"new_string": "println(2)",
	})
	if res.IsError {
		t.Fatalf("edit failed: %s", res.Content)
	}
	body, err := os.ReadFile(filepath.Join(root, "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "println(2)") || strings.Contains(string(body), "println(1)") {
		t.Fatalf("content = %q", body)
	}
	if got := res.Data["replaced"]; got != 1 {
		t.Fatalf("replaced = %v, want 1", got)
	}
}

func TestEditReplaceAll(t *testing.T) {
	root, tool := newEditFixture(t, "x := 1\nx = x + 1\n")
	res := tool.Execute(context.Background(), map[string]any{
		"path":        "main.go",
		"old_string":  "x",
		"new_string":  "count",
		"replace_all": true,
	})
	if res.IsError {
		t.Fatalf("edit failed: %s", res.Content)
	}
	body, _ := os.ReadFile(filepath.Join(root, "main.go"))
	if strings.Count(string(body), "count") != 3 {
		t.Fatalf("content = %q", body)
	}
	if got := res.Data["replaced"]; got != 3 {
		t.Fatalf("replaced = %v, want 3", got)
	}
}

func TestEditRejectsAmbiguousMatch(t *testing.T) {
	root, tool := newEditFixture(t, "a\na\n")
	res := tool.Execute(context.Background(), map[string]any{
		"path":       "main.go",
		"old_string": "a",
		"new_string": "b",
	})
	if !res.IsError || !strings.Contains(res.Content, "occurs 2 times") {
		t.Fatalf("res = %+v, want ambiguity error", res)
	}
	body, _ := os.ReadFile(filepath.Join(root, "main.go"))
	if string(body) != "a\na\n" {
		t.Fatalf("file must be untouched, got %q", body)
	}
}

func TestEditRejectsMissingAndEmptyInputs(t *testing.T) {
	_, tool := newEditFixture(t, "a\n")
	cases := []struct {
		name string
		args map[string]any
		want string
	}{
		{"not found", map[string]any{"path": "main.go", "old_string": "zzz", "new_string": "y"}, "not found"},
		{"empty old", map[string]any{"path": "main.go", "old_string": "  ", "new_string": "y"}, "old_string"},
		{"identical", map[string]any{"path": "main.go", "old_string": "a", "new_string": "a"}, "identical"},
		{"missing file", map[string]any{"path": "nope.txt", "old_string": "a", "new_string": "b"}, "does not exist"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := tool.Execute(context.Background(), tc.args)
			if !res.IsError || !strings.Contains(res.Content, tc.want) {
				t.Fatalf("res = %+v, want error containing %q", res, tc.want)
			}
		})
	}
}

func TestEditRefusesSymlink(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "real.txt")
	if err := os.WriteFile(target, []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link.txt")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink not supported: %v", err)
	}
	tool := newEditToolWithScopes(mustScopes(root), newTurnState())
	res := tool.Execute(context.Background(), map[string]any{
		"path": "link.txt", "old_string": "a", "new_string": "b",
	})
	if !res.IsError || !strings.Contains(res.Content, "symlink") {
		t.Fatalf("res = %+v, want symlink rejection", res)
	}
}

func TestEditSensitiveScopeNeedsApproval(t *testing.T) {
	workDir := t.TempDir()
	skillsDir := filepath.Join(t.TempDir(), "skills")
	if err := os.MkdirAll(skillsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(skillsDir, "SKILL.md")
	if err := os.WriteFile(target, []byte("# doc\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	scopes, err := NewScopes(workDir, Scope{Dir: skillsDir, Label: "skills", Writable: true, Sensitive: true})
	if err != nil {
		t.Fatal(err)
	}
	tool := newEditToolWithScopes(scopes, newTurnState())

	// 没有确认通道：拒绝，且文件不变。
	res := tool.Execute(context.Background(), map[string]any{
		"path": target, "old_string": "# doc", "new_string": "# hacked",
	})
	if !res.IsError || !strings.Contains(res.Content, "human confirmation") {
		t.Fatalf("res = %+v, want confirmation required", res)
	}
	if body, _ := os.ReadFile(target); string(body) != "# doc\n" {
		t.Fatalf("file modified without approval: %q", body)
	}

	// 用户点头后生效。
	ctx := WithApprover(context.Background(), func(string) bool { return true })
	res = tool.Execute(ctx, map[string]any{
		"path": target, "old_string": "# doc", "new_string": "# hacked",
	})
	if res.IsError {
		t.Fatalf("approved edit failed: %s", res.Content)
	}
	if body, _ := os.ReadFile(target); string(body) != "# hacked\n" {
		t.Fatalf("content = %q", body)
	}
}

func TestEditPreservesFileMode(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "secret.txt")
	if err := os.WriteFile(target, []byte("token=old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tool := newEditToolWithScopes(mustScopes(root), newTurnState())
	res := tool.Execute(context.Background(), map[string]any{
		"path": "secret.txt", "old_string": "token=old", "new_string": "token=new",
	})
	if res.IsError {
		t.Fatalf("edit failed: %s", res.Content)
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("mode = %o, want 600", mode)
	}
}

// 用 edit 改过的程序同样算"本轮写出的程序"：exec 前必须人工确认。
func TestEditedProgramStillNeedsExecConfirmation(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "wxcheck"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "wxcheck", "main.go"), []byte("package main\n// v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runner := &recordingRunner{}
	set := NewBuiltinSet(root, runner)
	var editTool, execTool Tool
	for _, tool := range set {
		switch tool.Name() {
		case "edit":
			editTool = tool
		case "exec":
			execTool = tool
		}
	}
	if editTool == nil || execTool == nil {
		t.Fatal("edit/exec not registered")
	}

	res := editTool.Execute(context.Background(), map[string]any{
		"path": "wxcheck/main.go", "old_string": "// v1", "new_string": "// v2",
	})
	if res.IsError {
		t.Fatalf("edit failed: %s", res.Content)
	}

	res = execTool.Execute(context.Background(), map[string]any{"command": "go run wxcheck/main.go"})
	if !res.IsError || !strings.Contains(res.Content, "no approver") {
		t.Fatalf("edited program ran without confirmation: %+v", res)
	}
	if len(runner.calls) != 0 {
		t.Fatalf("runner must not be called: %v", runner.calls)
	}
}

// 内置工具集必须同时暴露这 8 个核心工具（名字即 prompt 前缀的一部分）。
func TestBuiltinSetExposesCoreTools(t *testing.T) {
	names := make(map[string]bool)
	for _, tool := range NewBuiltinSet(t.TempDir(), nil) {
		names[tool.Name()] = true
	}
	for _, want := range []string{"read", "write", "edit", "list", "move", "delete", "exec", "finish"} {
		if !names[want] {
			t.Fatalf("tool %q not registered (got %v)", want, names)
		}
	}
}
