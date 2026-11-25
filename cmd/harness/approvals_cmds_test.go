package main

import (
	"path/filepath"
	"testing"
)

func TestResolveApprovalsPathUsesAgentHome(t *testing.T) {
	root := t.TempDir()
	t.Setenv("AI_AGENT_HOME", root)
	got, err := resolveApprovalsPath()
	if err != nil {
		t.Fatalf("resolveApprovalsPath: %v", err)
	}
	if want := filepath.Join(root, "approvals.json"); got != want {
		t.Fatalf("resolveApprovalsPath = %q, want %q", got, want)
	}
}
