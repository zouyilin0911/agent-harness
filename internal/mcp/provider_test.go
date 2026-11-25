package mcp

import (
	"context"
	"strings"
	"testing"
)

func TestProviderAggregatesTools(t *testing.T) {
	provider := NewProvider(context.Background(), []Server{fakeServer(t, 5)}, t.TempDir())
	defer provider.Close()

	if len(provider.Connected()) != 1 {
		t.Fatalf("connected = %d, want 1", len(provider.Connected()))
	}
	tools := provider.Tools()
	if len(tools) != 5 {
		t.Fatalf("tools = %d, want 5", len(tools))
	}
	if !strings.HasPrefix(tools[0].Name(), "mcp_fake_") {
		t.Fatalf("tool name = %q, want mcp_fake_* prefix", tools[0].Name())
	}
	if section := provider.PromptSection(); !strings.Contains(section, "## mcp servers") {
		t.Fatalf("prompt section = %q", section)
	}
	if len(provider.Failures()) != 0 {
		t.Fatalf("failures = %+v", provider.Failures())
	}
}

func TestProviderReportsFailures(t *testing.T) {
	provider := NewProvider(context.Background(), []Server{
		{Name: "broken", Command: "/nonexistent/mcp-server-binary", TimeoutSeconds: 2},
	}, t.TempDir())
	defer provider.Close()

	if len(provider.Tools()) != 0 {
		t.Fatalf("tools = %v, want none", provider.Tools())
	}
	if len(provider.Failures()) != 1 || provider.Failures()[0].Server.Name != "broken" {
		t.Fatalf("failures = %+v", provider.Failures())
	}
	if provider.PromptSection() != "" {
		t.Fatalf("prompt section = %q, want empty", provider.PromptSection())
	}
}
