package main

import (
	"path/filepath"
	"testing"

	"github.com/zouyilin0911/agent-harness/internal/mcp"
)

func TestResolveMCPHomeUsesDefaultHome(t *testing.T) {
	root := t.TempDir()
	t.Setenv("AI_AGENT_HOME", root)
	got, err := resolveMCPHome("", false)
	if err != nil {
		t.Fatalf("resolveMCPHome: %v", err)
	}
	if want := filepath.Join(root, "mcp"); got != want {
		t.Fatalf("resolveMCPHome(\"\") = %q, want %q", got, want)
	}
}

func TestResolveMCPHomeEnvBeatsConfig(t *testing.T) {
	root := t.TempDir()
	t.Setenv("AI_AGENT_HOME", root)
	got, err := resolveMCPHome("/tmp/from-config", false)
	if err != nil {
		t.Fatalf("resolveMCPHome: %v", err)
	}
	if want := filepath.Join(root, "mcp"); got != want {
		t.Fatalf("resolveMCPHome = %q, want env override %q", got, want)
	}
}

func TestResolveMCPHomeExplicitFlagWins(t *testing.T) {
	t.Setenv("AI_AGENT_HOME", t.TempDir())
	explicit := filepath.Join(t.TempDir(), "pin")
	got, err := resolveMCPHome(explicit, true)
	if err != nil {
		t.Fatalf("resolveMCPHome: %v", err)
	}
	if got != explicit {
		t.Fatalf("resolveMCPHome = %q, want %q", got, explicit)
	}
}

func TestMCPRootsOrderAndServersSuffix(t *testing.T) {
	project := t.TempDir()
	home := t.TempDir()

	roots := mcpRoots(project, home)
	if len(roots) != 2 {
		t.Fatalf("got %d roots, want 2: %+v", len(roots), roots)
	}
	if roots[0].Label != "project" || roots[0].Dir != project {
		t.Fatalf("first root = %+v, want project", roots[0])
	}
	if want := mcp.ServersDir(home); roots[1].Dir != want {
		t.Fatalf("installed root = %q, want %q", roots[1].Dir, want)
	}

	// 项目目录为空时只加载已安装目录。
	only := mcpRoots("", home)
	if len(only) != 1 || only[0].Label != "installed" {
		t.Fatalf("roots without project = %+v", only)
	}
}
