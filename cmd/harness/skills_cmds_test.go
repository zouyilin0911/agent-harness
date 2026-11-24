package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveSkillsHomeUsesDefaultHome(t *testing.T) {
	root := t.TempDir()
	t.Setenv("AI_AGENT_HOME", root)
	got, err := resolveSkillsHome("", false)
	if err != nil {
		t.Fatalf("resolveSkillsHome: %v", err)
	}
	if want := filepath.Join(root, "skills"); got != want {
		t.Fatalf("resolveSkillsHome(\"\") = %q, want %q", got, want)
	}
}

func TestResolveSkillsHomeEnvBeatsConfig(t *testing.T) {
	root := t.TempDir()
	t.Setenv("AI_AGENT_HOME", root)
	// 配置文件里写了别的目录，也应该被环境变量压住（否则隔离测试会写进真实 home）。
	got, err := resolveSkillsHome("/tmp/from-config", false)
	if err != nil {
		t.Fatalf("resolveSkillsHome: %v", err)
	}
	if want := filepath.Join(root, "skills"); got != want {
		t.Fatalf("resolveSkillsHome = %q, want env override %q", got, want)
	}
}

func TestResolveSkillsHomeExplicitFlagWins(t *testing.T) {
	t.Setenv("AI_AGENT_HOME", t.TempDir())
	explicit := filepath.Join(t.TempDir(), "pin")
	got, err := resolveSkillsHome(explicit, true)
	if err != nil {
		t.Fatalf("resolveSkillsHome: %v", err)
	}
	if got != explicit {
		t.Fatalf("resolveSkillsHome = %q, want %q", got, explicit)
	}
}

func TestResolveSkillsHomeExpandsTilde(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skipf("no user home: %v", err)
	}
	t.Setenv("AI_AGENT_HOME", "")
	got, err := resolveSkillsHome("~/custom/skills", false)
	if err != nil {
		t.Fatalf("resolveSkillsHome: %v", err)
	}
	if want := filepath.Join(home, "custom", "skills"); got != want {
		t.Fatalf("resolveSkillsHome(\"~/custom/skills\") = %q, want %q", got, want)
	}
}

func TestSkillRootsOrderAndDedup(t *testing.T) {
	project := t.TempDir()
	home := t.TempDir()

	roots := skillRoots(project, home)
	if len(roots) != 2 {
		t.Fatalf("got %d roots, want 2: %+v", len(roots), roots)
	}
	if roots[0].Label != "project" || roots[1].Label != "installed" {
		t.Fatalf("unexpected order: %+v", roots)
	}

	// 项目目录就是安装目录时不该重复加载。
	same := skillRoots(project, project)
	if len(same) != 1 {
		t.Fatalf("got %d roots for the same directory, want 1: %+v", len(same), same)
	}
}

func TestJoinPromptExtras(t *testing.T) {
	if got := joinPromptExtras("", "  ", ""); got != "" {
		t.Fatalf("empty extras = %q, want empty", got)
	}
	got := joinPromptExtras("a", "", "b\n")
	if got != "a\n\nb" {
		t.Fatalf("joinPromptExtras = %q, want %q", got, "a\n\nb")
	}
}
