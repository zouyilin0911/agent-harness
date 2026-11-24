package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// allowAll 是测试用 Approver：记录提示并一律允许。
func allowAll(prompts *[]string) Approver {
	return func(prompt string) bool {
		*prompts = append(*prompts, prompt)
		return true
	}
}

func scopeFixture(t *testing.T) (workDir, skillsDir, memoryDir, dataDir string) {
	t.Helper()
	workDir = t.TempDir()
	skillsDir = filepath.Join(t.TempDir(), "skills")
	memoryDir = filepath.Join(t.TempDir(), "memory")
	dataDir = filepath.Join(t.TempDir(), "data")
	for _, dir := range []string{skillsDir, memoryDir, dataDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	return workDir, skillsDir, memoryDir, dataDir
}

func appScopes(skillsDir, memoryDir, dataDir string) []Scope {
	return []Scope{
		{Dir: skillsDir, Label: "skills", Writable: true, Sensitive: true},
		{Dir: memoryDir, Label: "memory", Writable: true, Sensitive: true},
		{Dir: dataDir, Label: "data"},
	}
}

func TestScopesResolveAllowsSoftwareDirs(t *testing.T) {
	workDir, skillsDir, memoryDir, dataDir := scopeFixture(t)
	scopes, err := NewScopes(workDir, appScopes(skillsDir, memoryDir, dataDir)...)
	if err != nil {
		t.Fatalf("NewScopes: %v", err)
	}

	// 相对路径只在工作区解释。
	target, scope, err := scopes.Resolve("a.txt")
	if err != nil {
		t.Fatalf("Resolve relative: %v", err)
	}
	if scope.Label != "workspace" || target != filepath.Join(workDir, "a.txt") {
		t.Fatalf("relative resolved to %q in %q", target, scope.Label)
	}

	// 绝对路径落在软件目录里放行。
	abs := filepath.Join(skillsDir, "word_count", "SKILL.md")
	target, scope, err = scopes.Resolve(abs)
	if err != nil {
		t.Fatalf("Resolve absolute in skills: %v", err)
	}
	if scope.Label != "skills" || target != abs {
		t.Fatalf("absolute resolved to %q in %q", target, scope.Label)
	}

	// 范围外一律拒绝。
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if _, _, err := scopes.Resolve(outside); err == nil || !strings.Contains(err.Error(), "outside the allowed directories") {
		t.Fatalf("Resolve outside error = %v, want rejection", err)
	}
	if _, _, err := scopes.Resolve(filepath.Join(workDir, "..", "escape.txt")); err == nil {
		t.Fatal("relative escape was accepted")
	}
}

func TestScopesDedupeAndCreate(t *testing.T) {
	workDir := t.TempDir()
	missing := filepath.Join(t.TempDir(), "new", "skills")
	scopes, err := NewScopes(workDir, []Scope{
		{Dir: workDir, Label: "duplicate", Writable: true},
		{Dir: missing, Label: "skills", Writable: true},
	}...)
	if err != nil {
		t.Fatalf("NewScopes: %v", err)
	}
	if got := len(scopes.All()); got != 2 {
		t.Fatalf("got %d scopes, want 2 (workspace + skills): %+v", got, scopes.All())
	}
	if info, err := os.Stat(missing); err != nil || !info.IsDir() {
		t.Fatalf("extra scope directory was not created: %v", err)
	}
}

func TestBuiltinScopesReadAndWrite(t *testing.T) {
	workDir, skillsDir, memoryDir, dataDir := scopeFixture(t)
	registry := NewRegistry()
	for _, tool := range NewBuiltinSetWithScopes(workDir, appScopes(skillsDir, memoryDir, dataDir), nil) {
		registry.MustRegister(tool)
	}
	ctx := context.Background()

	// 1) 软件目录里的文件可以读（不受工作区限制）。
	doc := filepath.Join(skillsDir, "demo", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(doc), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(doc, []byte("skill doc"), 0o644); err != nil {
		t.Fatalf("write doc: %v", err)
	}
	readTool, _ := registry.Get("read_file")
	result := readTool.Execute(ctx, map[string]any{"path": doc})
	if result.IsError || !strings.Contains(result.Content, "skill doc") {
		t.Fatalf("read_file = %q (error=%v)", result.Content, result.IsError)
	}

	// 2) 在技能目录里新建文件：允许，且不需要授权。
	writeTool, _ := registry.Get("write_file")
	newFile := filepath.Join(skillsDir, "demo", "notes.md")
	result = writeTool.Execute(ctx, map[string]any{"path": newFile, "content": "notes"})
	if result.IsError {
		t.Fatalf("write new file in skills failed: %s", result.Content)
	}

	// 3) 覆盖已有文件：没有 Approver 时 fail closed。
	result = writeTool.Execute(ctx, map[string]any{"path": doc, "content": "hacked"})
	if !result.IsError || !strings.Contains(result.Content, "human confirmation") {
		t.Fatalf("overwrite = %q (error=%v), want confirmation required", result.Content, result.IsError)
	}
	body, err := os.ReadFile(doc)
	if err != nil {
		t.Fatalf("read doc: %v", err)
	}
	if string(body) != "skill doc" {
		t.Fatalf("doc was modified without confirmation: %q", body)
	}

	// 4) 有 Approver 且同意时放行。
	var prompts []string
	approved := WithApprover(ctx, allowAll(&prompts))
	result = writeTool.Execute(approved, map[string]any{"path": doc, "content": "updated"})
	if result.IsError {
		t.Fatalf("approved overwrite failed: %s", result.Content)
	}
	if len(prompts) != 1 || !strings.Contains(prompts[0], "skills") {
		t.Fatalf("prompts = %v, want one prompt naming the skills scope", prompts)
	}

	// 5) 只读的数据目录不能写。
	result = writeTool.Execute(ctx, map[string]any{"path": filepath.Join(dataDir, "app.log"), "content": "fake log"})
	if !result.IsError || !strings.Contains(result.Content, "read-only") {
		t.Fatalf("write to data dir = %q (error=%v), want read-only rejection", result.Content, result.IsError)
	}
}

func TestBuiltinScopesRejectOutsidePaths(t *testing.T) {
	workDir, skillsDir, memoryDir, dataDir := scopeFixture(t)
	registry := NewRegistry()
	for _, tool := range NewBuiltinSetWithScopes(workDir, appScopes(skillsDir, memoryDir, dataDir), nil) {
		registry.MustRegister(tool)
	}

	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o644); err != nil {
		t.Fatalf("write outside: %v", err)
	}
	for _, name := range []string{"read_file", "write_file"} {
		tool, _ := registry.Get(name)
		args := map[string]any{"path": outside}
		if name == "write_file" {
			args["content"] = "x"
		}
		result := tool.Execute(context.Background(), args)
		if !result.IsError {
			t.Fatalf("%s accepted a path outside the scopes: %s", name, result.Content)
		}
	}
}

func TestBuiltinScopesDeleteNeedsApproval(t *testing.T) {
	workDir, skillsDir, memoryDir, dataDir := scopeFixture(t)
	registry := NewRegistry()
	for _, tool := range NewBuiltinSetWithScopes(workDir, appScopes(skillsDir, memoryDir, dataDir), nil) {
		registry.MustRegister(tool)
	}
	target := filepath.Join(skillsDir, "demo.txt")
	if err := os.WriteFile(target, []byte("x"), 0o644); err != nil {
		t.Fatalf("write target: %v", err)
	}

	deleteTool, _ := registry.Get("delete_file")
	result := deleteTool.Execute(context.Background(), map[string]any{"path": target})
	if !result.IsError {
		t.Fatal("delete without approver succeeded")
	}
	if _, err := os.Stat(target); err != nil {
		t.Fatalf("file was deleted without confirmation: %v", err)
	}

	// 只读目录即使有 Approver 也不允许删。
	readOnly := filepath.Join(dataDir, "trace.jsonl")
	if err := os.WriteFile(readOnly, []byte("{}"), 0o644); err != nil {
		t.Fatalf("write read-only target: %v", err)
	}
	var prompts []string
	result = deleteTool.Execute(WithApprover(context.Background(), allowAll(&prompts)), map[string]any{"path": readOnly})
	if !result.IsError || !strings.Contains(result.Content, "read-only") {
		t.Fatalf("delete in read-only scope = %q (error=%v)", result.Content, result.IsError)
	}
	if _, err := os.Stat(readOnly); err != nil {
		t.Fatalf("read-only file was deleted: %v", err)
	}
}

func TestScopesPromptMentionsExtras(t *testing.T) {
	workDir, skillsDir, memoryDir, dataDir := scopeFixture(t)
	scopes, err := NewScopes(workDir, appScopes(skillsDir, memoryDir, dataDir)...)
	if err != nil {
		t.Fatalf("NewScopes: %v", err)
	}
	section := scopes.Prompt()
	for _, want := range []string{"## accessible directories", "skills", "read/write", "data", "read-only", "human confirmation"} {
		if !strings.Contains(section, want) {
			t.Fatalf("prompt section missing %q:\n%s", want, section)
		}
	}

	// 只有工作区时不额外输出（保持旧行为）。
	plain, err := NewScopes(workDir)
	if err != nil {
		t.Fatalf("NewScopes: %v", err)
	}
	if plain.Prompt() != "" {
		t.Fatalf("workspace-only prompt = %q, want empty", plain.Prompt())
	}
}
