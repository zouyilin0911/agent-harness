package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zouyilin0911/ai_agent/internal/policy"
)

// authorize 要能优先用 Authorizer，其次回退到旧 Approver（兼容测试与第三方注入）。
func TestAuthorizeFallsBackToApprover(t *testing.T) {
	ctx := WithApprover(context.Background(), func(prompt string) bool {
		return strings.Contains(prompt, "delete a.txt")
	})
	decision := Authorize(ctx, policy.Request{Summary: "delete a.txt?", Targets: []string{"a.txt"}})
	if !decision.Allow || decision.DecidedBy != "human" {
		t.Fatalf("decision = %+v, want approved", decision)
	}

	ctxDeny := WithApprover(context.Background(), func(string) bool { return false })
	decision = Authorize(ctxDeny, policy.Request{Summary: "delete a.txt?"})
	if decision.Allow || decision.Reason != "declined by user" {
		t.Fatalf("decision = %+v, want declined", decision)
	}
}

// -auto 不应该把删除一起放行：删除不可回滚，必须仍走人工确认。
func TestAutoDoesNotApproveDelete(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("x"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	registry := NewRegistry()
	registry.MustRegister(NewBuiltinSet(root, nil)...)
	deleteTool, _ := registry.Get("delete_file")

	ctx := policy.WithAuthorizer(context.Background(), &policy.Engine{Auto: true})
	result := deleteTool.Execute(ctx, map[string]any{"path": "a.txt"})
	if !result.IsError {
		t.Fatalf("auto mode deleted a file: %s", result.Content)
	}
	if _, err := os.Stat(filepath.Join(root, "a.txt")); err != nil {
		t.Fatalf("file was deleted under -auto: %v", err)
	}
}

// -auto 也不应该放行软件目录里的覆盖写（高风险）。
func TestAutoDoesNotApproveSoftwareOverwrite(t *testing.T) {
	workDir := t.TempDir()
	skillsDir := filepath.Join(t.TempDir(), "skills")
	if err := os.MkdirAll(skillsDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	target := filepath.Join(skillsDir, "SKILL.md")
	if err := os.WriteFile(target, []byte("doc"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	registry := NewRegistry()
	registry.MustRegister(NewBuiltinSetWithScopes(workDir, []Scope{
		{Dir: skillsDir, Label: "skills", Writable: true, Sensitive: true},
	}, nil)...)
	writeTool, _ := registry.Get("write_file")

	ctx := policy.WithAuthorizer(context.Background(), &policy.Engine{Auto: true})
	result := writeTool.Execute(ctx, map[string]any{"path": target, "content": "hacked"})
	if !result.IsError || !strings.Contains(result.Content, "human confirmation") {
		t.Fatalf("auto mode overwrote a software file: %q (error=%v)", result.Content, result.IsError)
	}
	body, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(body) != "doc" {
		t.Fatalf("file was modified under -auto: %q", body)
	}
}
