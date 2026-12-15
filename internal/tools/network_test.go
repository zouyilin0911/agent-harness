package tools

import (
	"context"
	"strings"
	"testing"

	"github.com/zouyilin0911/agent-harness/internal/policy"
)

func TestNetworkCommandDetection(t *testing.T) {
	cases := []struct {
		command string
		want    string
	}{
		{"git clone https://example.com/repo", "git clone"},
		{"git fetch origin", "git fetch"},
		{"git push origin main", "git push"},
		{"go get golang.org/x/text", "go get"},
		{"go mod download", "go mod download"},
		{"curl -s https://example.com", "curl"},
		{"wget https://example.com/a.zip", "wget"},
		{"gofmt -l .", ""},
		{"git status", ""},
		{"go test ./...", ""},
		{"go build ./...", ""},
		{"echo hello", ""},
	}
	for _, tc := range cases {
		if got := networkCommand(tc.command); got != tc.want {
			t.Fatalf("networkCommand(%q) = %q, want %q", tc.command, got, tc.want)
		}
	}
}

// 网络命令默认 fail closed；用户点头后才执行。
func TestExecNetworkNeedsApproval(t *testing.T) {
	root := t.TempDir()
	runner := &recordingRunner{}
	set := NewBuiltinSet(root, runner)
	var execTool Tool
	for _, tool := range set {
		if tool.Name() == "exec" {
			execTool = tool
		}
	}
	if execTool == nil {
		t.Fatal("exec not registered")
	}

	args := map[string]any{"command": "git clone https://example.com/x"}

	res := execTool.Execute(context.Background(), args)
	if !res.IsError || !strings.Contains(res.Content, "network access") {
		t.Fatalf("no channel: %+v, want network denial", res)
	}
	if len(runner.calls) != 0 {
		t.Fatalf("runner must not run: %v", runner.calls)
	}

	allow := WithApprover(context.Background(), func(string) bool { return true })
	res = execTool.Execute(allow, args)
	if res.IsError {
		t.Fatalf("approved network command failed: %s", res.Content)
	}
	if len(runner.calls) != 1 {
		t.Fatalf("runner calls = %v, want 1", runner.calls)
	}

	// 非网络命令不需要确认。
	res = execTool.Execute(context.Background(), map[string]any{"command": "gofmt -l ."})
	if res.IsError {
		t.Fatalf("local command should run without approval: %s", res.Content)
	}
}

// policy.json 里 category=network allow 之后，非交互也能放行。
func TestExecNetworkPolicyAllow(t *testing.T) {
	root := t.TempDir()
	runner := &recordingRunner{}
	set := NewBuiltinSet(root, runner)
	var execTool Tool
	for _, tool := range set {
		if tool.Name() == "exec" {
			execTool = tool
		}
	}
	engine := &policy.Engine{Rules: []policy.Rule{{Category: policy.CategoryNetwork, Effect: policy.EffectAllow}}}
	ctx := policy.WithAuthorizer(context.Background(), engine)
	res := execTool.Execute(ctx, map[string]any{"command": "git fetch origin"})
	if res.IsError {
		t.Fatalf("policy allow should permit the command: %s", res.Content)
	}
	if len(runner.calls) != 1 {
		t.Fatalf("runner calls = %v", runner.calls)
	}
}
