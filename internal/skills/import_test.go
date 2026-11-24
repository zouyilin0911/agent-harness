package skills

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// newSkillSourceNoStatus 造一个 tool.json 完全不写 status 的技能（第三方常见写法）。
func newSkillSourceNoStatus(t *testing.T, name, script string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	manifest := map[string]any{
		"name":        name,
		"version":     1,
		"description": name + " without status",
		"parameters":  map[string]any{"type": "object"},
		"entry":       []string{"python3", "main.py"},
	}
	data, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tool.json"), data, 0o644); err != nil {
		t.Fatalf("write tool.json: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.py"), []byte(script), 0o644); err != nil {
		t.Fatalf("write script: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("# "+name+"\n\nuse it like this\n"), 0o644); err != nil {
		t.Fatalf("write doc: %v", err)
	}
	return dir
}

func TestImportFolderInstallsEverySkill(t *testing.T) {
	folder := t.TempDir()
	for _, name := range []string{"alpha", "beta"} {
		src := newSkillSource(t, name, "validated", "print('"+name+"')\n")
		if err := os.Rename(src, filepath.Join(folder, name)); err != nil {
			t.Fatalf("move %s: %v", name, err)
		}
	}
	// 坏技能只影响自己，不该中断整批导入。
	broken := filepath.Join(folder, "broken")
	if err := os.MkdirAll(broken, 0o755); err != nil {
		t.Fatalf("mkdir broken: %v", err)
	}
	if err := os.WriteFile(filepath.Join(broken, "tool.json"), []byte(`{"name":"Broken Name"}`), 0o644); err != nil {
		t.Fatalf("write broken manifest: %v", err)
	}

	root := t.TempDir()
	items, err := ImportDir(context.Background(), folder, InstallOptions{Root: root})
	if err != nil {
		t.Fatalf("ImportDir: %v", err)
	}
	if len(items) != 3 {
		t.Fatalf("got %d items, want 3", len(items))
	}

	var ok, failed int
	for _, item := range items {
		if item.Err != nil {
			failed++
			continue
		}
		ok++
	}
	if ok != 2 || failed != 1 {
		t.Fatalf("ok=%d failed=%d, want 2/1 (items: %+v)", ok, failed, items)
	}
	for _, name := range []string{"alpha", "beta"} {
		if _, err := os.Stat(filepath.Join(root, name, "tool.json")); err != nil {
			t.Fatalf("%s not installed: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "Broken Name")); !os.IsNotExist(err) {
		t.Fatal("invalid skill produced a directory")
	}
}

func TestImportFolderAcceptsArchive(t *testing.T) {
	folder := t.TempDir()
	for _, name := range []string{"one", "two"} {
		src := newSkillSource(t, name, "validated", "print('x')\n")
		if err := os.Rename(src, filepath.Join(folder, name)); err != nil {
			t.Fatalf("move %s: %v", name, err)
		}
	}
	archive := filepath.Join(t.TempDir(), "skills.tar.gz")
	if output, err := exec.Command("tar", "czf", archive, "-C", folder, "one", "two").CombinedOutput(); err != nil {
		t.Skipf("tar unavailable: %v (%s)", err, output)
	}

	root := t.TempDir()
	items, err := ImportDir(context.Background(), archive, InstallOptions{Root: root})
	if err != nil {
		t.Fatalf("ImportDir: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("got %d items, want 2", len(items))
	}
}

func TestImportFolderDefaultsMissingStatusToValidated(t *testing.T) {
	folder := t.TempDir()
	src := newSkillSourceNoStatus(t, "no_status", "print('x')\n")
	if err := os.Rename(src, filepath.Join(folder, "no_status")); err != nil {
		t.Fatalf("move: %v", err)
	}

	root := t.TempDir()
	items, err := ImportDir(context.Background(), folder, InstallOptions{Root: root, DefaultStatus: "validated"})
	if err != nil {
		t.Fatalf("ImportDir: %v", err)
	}
	if len(items) != 1 || items[0].Err != nil {
		t.Fatalf("unexpected items: %+v", items)
	}
	result := items[0].Result
	if result.Status != "validated" || !result.StatusInferred {
		t.Fatalf("status = %q inferred = %v, want validated/inferred", result.Status, result.StatusInferred)
	}
	if !result.Readable {
		t.Fatal("result should report SKILL.md readable")
	}

	// 关键：装完之后必须真的能被加载（模型可见）。
	loaded, err := LoadDir(root, t.TempDir())
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if len(loaded) != 1 || loaded[0].Name() != "no_status" {
		t.Fatalf("loaded = %v, want [no_status]", loaded)
	}
}

func TestImportFolderKeepsDraftWithoutDefault(t *testing.T) {
	folder := t.TempDir()
	src := newSkillSourceNoStatus(t, "hidden_skill", "print('x')\n")
	if err := os.Rename(src, filepath.Join(folder, "hidden_skill")); err != nil {
		t.Fatalf("move: %v", err)
	}

	root := t.TempDir()
	items, err := ImportDir(context.Background(), folder, InstallOptions{Root: root})
	if err != nil {
		t.Fatalf("ImportDir: %v", err)
	}
	if items[0].Result.Status != "draft" {
		t.Fatalf("status = %q, want draft without DefaultStatus", items[0].Result.Status)
	}
	loaded, err := LoadDir(root, t.TempDir())
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if len(loaded) != 0 {
		t.Fatalf("draft skill was loaded: %v", loaded)
	}
}

func TestInstallSingleRejectsFolderWithManySkills(t *testing.T) {
	folder := t.TempDir()
	for _, name := range []string{"one", "two"} {
		src := newSkillSource(t, name, "validated", "print('x')\n")
		if err := os.Rename(src, filepath.Join(folder, name)); err != nil {
			t.Fatalf("move %s: %v", name, err)
		}
	}
	_, err := Install(context.Background(), folder, InstallOptions{Root: t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "ImportDir") {
		t.Fatalf("Install error = %v, want a hint to use ImportDir", err)
	}
}
