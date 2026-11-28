package main

import (
	"path/filepath"
	"testing"
)

func TestResolvePolicyPath(t *testing.T) {
	root := t.TempDir()
	t.Setenv("AI_AGENT_HOME", root)

	got, err := resolvePolicyPath("")
	if err != nil {
		t.Fatalf("resolvePolicyPath: %v", err)
	}
	if want := filepath.Join(root, "policy.json"); got != want {
		t.Fatalf("default = %q, want %q", got, want)
	}

	abs, err := resolvePolicyPath("conf/policy.json")
	if err != nil {
		t.Fatalf("explicit: %v", err)
	}
	if !filepath.IsAbs(abs) || filepath.Base(abs) != "policy.json" {
		t.Fatalf("explicit = %q, want absolute", abs)
	}
}
