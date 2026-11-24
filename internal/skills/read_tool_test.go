package skills

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// catalogFromInstalled 安装一个技能并返回「加载后」的 catalog（模拟真实启动路径）。
func catalogFromInstalled(t *testing.T, name string) (*Catalog, string) {
	t.Helper()
	src := newSkillSource(t, name, "validated", "print('x')\n")
	root := t.TempDir()
	if _, err := Install(context.Background(), src, InstallOptions{Root: root}); err != nil {
		t.Fatalf("Install: %v", err)
	}
	loaded, err := LoadDir(root, t.TempDir())
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if len(loaded) != 1 {
		t.Fatalf("loaded %d skills, want 1", len(loaded))
	}
	return NewCatalog(loaded), root
}

func TestReadSkillReadsSkillDoc(t *testing.T) {
	catalog, _ := catalogFromInstalled(t, "doc_skill")
	tool := NewReadSkillTool(catalog)

	result := tool.Execute(context.Background(), map[string]any{"name": "doc_skill"})
	if result.IsError {
		t.Fatalf("read_skill failed: %s", result.Content)
	}
	if !strings.Contains(result.Content, "# doc") {
		t.Fatalf("content = %q, want SKILL.md body", result.Content)
	}
}

func TestReadSkillReadsOtherFiles(t *testing.T) {
	catalog, root := catalogFromInstalled(t, "files_skill")
	if err := os.WriteFile(filepath.Join(root, "files_skill", "examples.md"), []byte("example body\n"), 0o644); err != nil {
		t.Fatalf("write example: %v", err)
	}
	tool := NewReadSkillTool(catalog)

	result := tool.Execute(context.Background(), map[string]any{"name": "files_skill", "file": "examples.md"})
	if result.IsError || !strings.Contains(result.Content, "example body") {
		t.Fatalf("read_skill = %q (error=%v)", result.Content, result.IsError)
	}
}

func TestReadSkillRejectsPathEscape(t *testing.T) {
	catalog, _ := catalogFromInstalled(t, "escape_skill")
	tool := NewReadSkillTool(catalog)

	for _, file := range []string{"../../etc/passwd", "/etc/passwd", "..\\..\\secret.txt"} {
		result := tool.Execute(context.Background(), map[string]any{"name": "escape_skill", "file": file})
		if !result.IsError {
			t.Fatalf("read_skill leaked %q: %s", file, result.Content)
		}
	}
}

func TestReadSkillUnknownNameListsAvailable(t *testing.T) {
	catalog, _ := catalogFromInstalled(t, "known_skill")
	tool := NewReadSkillTool(catalog)

	result := tool.Execute(context.Background(), map[string]any{"name": "nope"})
	if !result.IsError {
		t.Fatal("read_skill accepted an unknown skill")
	}
	if !strings.Contains(result.Content, "known_skill") {
		t.Fatalf("error should list available skills: %s", result.Content)
	}
}

func TestReadSkillMissingDocListsFiles(t *testing.T) {
	src := newSkillSource(t, "no_doc", "validated", "print('x')\n")
	if err := os.Remove(filepath.Join(src, "SKILL.md")); err != nil {
		t.Fatalf("remove SKILL.md: %v", err)
	}
	root := t.TempDir()
	if _, err := Install(context.Background(), src, InstallOptions{Root: root}); err != nil {
		t.Fatalf("Install: %v", err)
	}
	loaded, err := LoadDir(root, t.TempDir())
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	tool := NewReadSkillTool(NewCatalog(loaded))

	result := tool.Execute(context.Background(), map[string]any{"name": "no_doc"})
	if !result.IsError || !strings.Contains(result.Content, "main.py") {
		t.Fatalf("read_skill = %q, want missing-doc error listing files", result.Content)
	}
}

func TestCatalogPromptSection(t *testing.T) {
	empty := NewCatalog(nil)
	if empty.Len() != 0 || empty.PromptSection() != "" {
		t.Fatalf("empty catalog should render nothing, got %q", empty.PromptSection())
	}

	catalog, _ := catalogFromInstalled(t, "prompt_skill")
	section := catalog.PromptSection()
	if !strings.Contains(section, "## installed skills") {
		t.Fatalf("section = %q, want heading", section)
	}
	if !strings.Contains(section, "prompt_skill") || !strings.Contains(section, "read_skill") {
		t.Fatalf("section = %q, want skill name and read_skill hint", section)
	}
	if names := catalog.Names(); len(names) != 1 || names[0] != "prompt_skill" {
		t.Fatalf("Names() = %v", names)
	}
}
