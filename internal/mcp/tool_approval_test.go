package mcp

import (
	"context"
	"strings"
	"testing"

	"github.com/zouyilin0911/agent-harness/internal/policy"
	"github.com/zouyilin0911/agent-harness/internal/tools"
)

func findTool(t *testing.T, connected []Connected, name string) tools.Tool {
	t.Helper()
	for _, entry := range connected {
		for _, tool := range entry.Tools {
			if tool.Name() == name {
				return tool
			}
		}
	}
	t.Fatalf("tool %q not found", name)
	return nil
}

// require_approval=true 的服务器：没有授权通道时调用必须被拒绝，拿到策略放行后才执行。
func TestToolAdapterRequiresApproval(t *testing.T) {
	server := fakeServer(t, 5)
	server.RequireApproval = true

	connected, failures := Connect(context.Background(), []Server{server}, t.TempDir())
	defer CloseAll(connected)
	if len(failures) != 0 || len(connected) != 1 {
		t.Fatalf("connect failures=%+v connected=%d", failures, len(connected))
	}
	echo := findTool(t, connected, "mcp_fake_echo")

	denied := echo.Execute(context.Background(), map[string]any{"text": "hi"})
	if !denied.IsError || !strings.Contains(denied.Content, "approval required") {
		t.Fatalf("call without approver = %q (error=%v), want denial", denied.Content, denied.IsError)
	}

	allowCtx := policy.WithAuthorizer(context.Background(), &policy.Engine{
		Rules: []policy.Rule{{Category: policy.CategoryMCPCall, Effect: policy.EffectAllow}},
	})
	allowed := echo.Execute(allowCtx, map[string]any{"text": "hi"})
	if allowed.IsError || !strings.Contains(allowed.Content, "echo: hi") {
		t.Fatalf("call with allow rule = %q (error=%v)", allowed.Content, allowed.IsError)
	}
}

// 默认（require_approval=false）不应该弹授权，保持旧行为。
func TestToolAdapterWithoutApprovalIsUnchanged(t *testing.T) {
	connected, failures := Connect(context.Background(), []Server{fakeServer(t, 5)}, t.TempDir())
	defer CloseAll(connected)
	if len(failures) != 0 {
		t.Fatalf("failures = %+v", failures)
	}
	echo := findTool(t, connected, "mcp_fake_echo")
	result := echo.Execute(context.Background(), map[string]any{"text": "hi"})
	if result.IsError || !strings.Contains(result.Content, "echo: hi") {
		t.Fatalf("default call = %q (error=%v)", result.Content, result.IsError)
	}
}
