package skills

import (
	"archive/zip"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zouyilin0911/agent-harness/internal/sandbox"
)

// stubRunner 让冒烟测试不依赖本机是否有 python3。
type stubRunner struct {
	result   sandbox.Result
	err      error
	lastArgv []string
	lastDir  string
	lastIn   []byte
}

func (s *stubRunner) RunArgv(_ context.Context, argv []string, stdin []byte, workDir string, _ time.Duration) (sandbox.Result, error) {
	s.lastArgv = argv
	s.lastDir = workDir
	s.lastIn = stdin
	return s.result, s.err
}

func testManifest(name, status string) Manifest {
	return Manifest{
		Name:           name,
		Version:        1,
		Status:         status,
		Description:    name + " test skill",
		Parameters:     json.RawMessage(`{"type":"object","properties":{}}`),
		Entry:          []string{"python3", "main.py"},
		TimeoutSeconds: 20,
		CreatedBy:      "test",
	}
}

// newSkillSource 在临时目录里造一个技能目录（tool.json + main.py）。
func newSkillSource(t *testing.T, name, status, script string) string {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	data, err := json.Marshal(testManifest(name, status))
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tool.json"), data, 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "main.py"), []byte(script), 0o644); err != nil {
		t.Fatalf("write script: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("# doc\n"), 0o644); err != nil {
		t.Fatalf("write doc: %v", err)
	}
	return dir
}

func writeZipArchive(t *testing.T, path string, files map[string]string) {
	t.Helper()
	file, err := os.Create(path)
	if err != nil {
		t.Fatalf("create zip: %v", err)
	}
	writer := zip.NewWriter(file)
	for name, content := range files {
		entry, err := writer.Create(name)
		if err != nil {
			t.Fatalf("zip entry %s: %v", name, err)
		}
		if _, err := entry.Write([]byte(content)); err != nil {
			t.Fatalf("zip write %s: %v", name, err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close zip writer: %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
}

func TestDefaultHomeHonorsAI_AGENT_HOME(t *testing.T) {
	home := t.TempDir()
	t.Setenv("AI_AGENT_HOME", home)
	got, err := DefaultHome()
	if err != nil {
		t.Fatalf("DefaultHome: %v", err)
	}
	want := filepath.Join(home, "skills")
	if got != want {
		t.Fatalf("DefaultHome() = %q, want %q", got, want)
	}
}

func TestInstallFromLocalDirectory(t *testing.T) {
	src := newSkillSource(t, "say_hi", "validated", "print('hi')\n")
	root := filepath.Join(t.TempDir(), ".ai_agent", "skills")

	result, err := Install(context.Background(), src, InstallOptions{Root: root})
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	if result.Name != "say_hi" || result.Status != "validated" || result.Replaced {
		t.Fatalf("unexpected result: %+v", result)
	}
	if got, want := result.Dir, filepath.Join(root, "say_hi"); got != want {
		t.Fatalf("result dir = %q, want %q", got, want)
	}
	for _, name := range []string{"tool.json", "main.py", "SKILL.md", installMetaFile} {
		if _, err := os.Stat(filepath.Join(result.Dir, name)); err != nil {
			t.Fatalf("%s missing after install: %v", name, err)
		}
	}
	if strings.Contains(strings.Join(result.Files, ","), installMetaFile) {
		t.Fatalf("install metadata should not be reported as a source file: %v", result.Files)
	}

	loaded, err := LoadDir(root, t.TempDir())
	if err != nil {
		t.Fatalf("LoadDir: %v", err)
	}
	if len(loaded) != 1 || loaded[0].Name() != "say_hi" {
		t.Fatalf("loaded = %v, want [say_hi]", loaded)
	}
}

func TestInstallFromNestedSourceDirectory(t *testing.T) {
	// 源是一个包含单个技能子目录的父目录（例如 clone 下来的仓库）。
	parent := t.TempDir()
	inner := newSkillSource(t, "nested_skill", "validated", "print('nested')\n")
	if err := os.Rename(inner, filepath.Join(parent, "nested_skill")); err != nil {
		t.Fatalf("move skill dir: %v", err)
	}
	root := t.TempDir()

	result, err := Install(context.Background(), parent, InstallOptions{Root: root})
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	if result.Name != "nested_skill" {
		t.Fatalf("installed %q, want nested_skill", result.Name)
	}
}

func TestInstallRejectsDuplicateWithoutForce(t *testing.T) {
	src := newSkillSource(t, "dup_skill", "validated", "print('v1')\n")
	root := t.TempDir()
	if _, err := Install(context.Background(), src, InstallOptions{Root: root}); err != nil {
		t.Fatalf("first install: %v", err)
	}

	_, err := Install(context.Background(), src, InstallOptions{Root: root})
	if err == nil || !strings.Contains(err.Error(), "already installed") {
		t.Fatalf("second install error = %v, want already installed", err)
	}
}

func TestInstallForceReplacesContent(t *testing.T) {
	root := t.TempDir()
	src := newSkillSource(t, "upgradable", "validated", "print('v1')\n")
	if _, err := Install(context.Background(), src, InstallOptions{Root: root}); err != nil {
		t.Fatalf("first install: %v", err)
	}

	upgraded := newSkillSource(t, "upgradable", "trusted", "print('v2')\n")
	result, err := Install(context.Background(), upgraded, InstallOptions{Root: root, Force: true})
	if err != nil {
		t.Fatalf("force install: %v", err)
	}
	if !result.Replaced || result.Status != "trusted" {
		t.Fatalf("unexpected result: %+v", result)
	}
	body, err := os.ReadFile(filepath.Join(root, "upgradable", "main.py"))
	if err != nil {
		t.Fatalf("read installed script: %v", err)
	}
	if !strings.Contains(string(body), "v2") {
		t.Fatalf("script not replaced: %q", body)
	}
	// 旧目录的备份不应残留。
	if matches, _ := filepath.Glob(filepath.Join(root, "upgradable.old-*")); len(matches) != 0 {
		t.Fatalf("backup left behind: %v", matches)
	}
}

func TestInstallFromZipArchive(t *testing.T) {
	dir := t.TempDir()
	archive := filepath.Join(dir, "pack.zip")
	manifest, err := json.Marshal(testManifest("zipped", "validated"))
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	writeZipArchive(t, archive, map[string]string{
		"pack/tool.json": string(manifest),
		"pack/main.py":   "print('zip')\n",
		"pack/SKILL.md":  "# zip\n",
	})

	root := t.TempDir()
	result, err := Install(context.Background(), archive, InstallOptions{Root: root})
	if err != nil {
		t.Fatalf("Install zip: %v", err)
	}
	if result.Name != "zipped" {
		t.Fatalf("installed %q, want zipped", result.Name)
	}
}

func TestInstallDetectsArchiveWithoutExtension(t *testing.T) {
	// GitHub codeload 这类地址往往不带 .tar.gz 后缀，得靠魔数识别。
	src := newSkillSource(t, "sniffed", "validated", "print('sniff')\n")
	archive := filepath.Join(t.TempDir(), "download.bin")
	cmd := exec.Command("tar", "czf", archive, "-C", filepath.Dir(src), "sniffed")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("tar unavailable: %v (%s)", err, output)
	}

	root := t.TempDir()
	result, err := Install(context.Background(), archive, InstallOptions{Root: root})
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	if result.Name != "sniffed" {
		t.Fatalf("installed %q, want sniffed", result.Name)
	}
}

func TestInstallRejectsZipSlip(t *testing.T) {
	dir := t.TempDir()
	archive := filepath.Join(dir, "evil.zip")
	writeZipArchive(t, archive, map[string]string{
		"../escaped.txt": "pwned",
	})

	root := filepath.Join(t.TempDir(), "skills")
	_, err := Install(context.Background(), archive, InstallOptions{Root: root})
	if err == nil || !strings.Contains(err.Error(), "escapes the install directory") {
		t.Fatalf("Install error = %v, want path traversal rejection", err)
	}
	if _, statErr := os.Stat(filepath.Join(filepath.Dir(root), "escaped.txt")); !os.IsNotExist(statErr) {
		t.Fatalf("zip slip wrote a file outside the install root (stat err = %v)", statErr)
	}
}

func TestInstallRejectsInvalidManifest(t *testing.T) {
	src := newSkillSource(t, "bad_name", "validated", "print('x')\n")
	// 把名字改成非法值，模拟从外部拿到的坏包。
	data, err := os.ReadFile(filepath.Join(src, "tool.json"))
	if err != nil {
		t.Fatalf("read manifest: %v", err)
	}
	var manifest Manifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	manifest.Name = "BadName"
	bad, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := os.WriteFile(filepath.Join(src, "tool.json"), bad, 0o644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}

	root := t.TempDir()
	if _, err := Install(context.Background(), src, InstallOptions{Root: root}); err == nil {
		t.Fatal("Install accepted an invalid manifest")
	}
	if entries, _ := os.ReadDir(root); len(entries) != 0 {
		// .staging 允许存在，但不能有落地的技能目录。
		for _, entry := range entries {
			if entry.Name() != ".staging" {
				t.Fatalf("unexpected entry after failed install: %s", entry.Name())
			}
		}
	}
}

func TestInstallSmokePromotesDraft(t *testing.T) {
	src := newSkillSource(t, "draft_skill", "draft", "print('ok')\n")
	root := t.TempDir()
	runner := &stubRunner{result: sandbox.Result{ExitCode: 0, Stdout: "ok\n"}}

	result, err := Install(context.Background(), src, InstallOptions{
		Root:      root,
		SmokeArgs: `{"path":"x.txt"}`,
		Runner:    runner,
	})
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	if result.Status != "validated" {
		t.Fatalf("status = %q, want validated after smoke pass", result.Status)
	}
	if result.SmokeOutput != "ok" {
		t.Fatalf("smoke output = %q", result.SmokeOutput)
	}
	if !strings.Contains(string(runner.lastIn), "x.txt") {
		t.Fatalf("smoke stdin = %q, want sample args", runner.lastIn)
	}
	// 冒烟必须在 staging 目录里跑，不能污染安装根。
	if strings.HasSuffix(runner.lastDir, "draft_skill") {
		t.Fatalf("smoke ran in the final directory %q", runner.lastDir)
	}

	data, err := os.ReadFile(filepath.Join(root, "draft_skill", "tool.json"))
	if err != nil {
		t.Fatalf("read installed manifest: %v", err)
	}
	var manifest Manifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if manifest.Status != "validated" {
		t.Fatalf("manifest status = %q, want validated", manifest.Status)
	}
}

func TestInstallSmokeFailureLeavesNothing(t *testing.T) {
	src := newSkillSource(t, "broken_skill", "draft", "raise SystemExit(1)\n")
	root := t.TempDir()
	runner := &stubRunner{result: sandbox.Result{ExitCode: 1, Stderr: "boom"}}

	_, err := Install(context.Background(), src, InstallOptions{
		Root:      root,
		SmokeArgs: `{}`,
		Runner:    runner,
	})
	if err == nil || !strings.Contains(err.Error(), "smoke test failed") {
		t.Fatalf("Install error = %v, want smoke failure", err)
	}
	if _, statErr := os.Stat(filepath.Join(root, "broken_skill")); !os.IsNotExist(statErr) {
		t.Fatalf("failed install left a skill directory behind (stat err = %v)", statErr)
	}
}

func TestInstallStatusOverride(t *testing.T) {
	src := newSkillSource(t, "forced_trust", "draft", "print('x')\n")
	root := t.TempDir()
	result, err := Install(context.Background(), src, InstallOptions{Root: root, Status: "trusted"})
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	if result.Status != "trusted" {
		t.Fatalf("status = %q, want trusted", result.Status)
	}
	if _, err := Install(context.Background(), src, InstallOptions{Root: root, Status: "bogus", Force: true}); err == nil {
		t.Fatal("Install accepted an invalid status")
	}
}

func TestInstallRejectsSymlinkInSource(t *testing.T) {
	if os.Getenv("GOOS") == "windows" {
		t.Skip("symlinks need privileges on windows")
	}
	src := newSkillSource(t, "linked", "validated", "print('x')\n")
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o644); err != nil {
		t.Fatalf("write outside file: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(src, "link.txt")); err != nil {
		t.Skipf("symlink not supported: %v", err)
	}

	root := t.TempDir()
	_, err := Install(context.Background(), src, InstallOptions{Root: root})
	if err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("Install error = %v, want symlink rejection", err)
	}
}

func TestInstallRejectsUnsupportedSource(t *testing.T) {
	root := t.TempDir()
	_, err := Install(context.Background(), filepath.Join(root, "does-not-exist"), InstallOptions{Root: root})
	if err == nil || !strings.Contains(err.Error(), "unsupported source") {
		t.Fatalf("Install error = %v, want unsupported source", err)
	}
}

func TestRemoveUninstallsSkill(t *testing.T) {
	src := newSkillSource(t, "removable", "validated", "print('x')\n")
	root := t.TempDir()
	if _, err := Install(context.Background(), src, InstallOptions{Root: root}); err != nil {
		t.Fatalf("Install: %v", err)
	}

	path, err := Remove(root, "removable")
	if err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if path != filepath.Join(root, "removable") {
		t.Fatalf("removed %q, want %q", path, filepath.Join(root, "removable"))
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("skill directory still exists: %v", err)
	}
	if _, err := Remove(root, "removable"); err == nil {
		t.Fatal("second Remove succeeded, want not installed error")
	}
	if _, err := Remove(root, "../escape"); err == nil {
		t.Fatal("Remove accepted an invalid name")
	}
}

func TestLoadRootsPrecedenceAndTolerance(t *testing.T) {
	projectRoot := t.TempDir()
	installedRoot := t.TempDir()

	project := newSkillSource(t, "shared", "trusted", "print('project')\n")
	if err := os.Rename(project, filepath.Join(projectRoot, "shared")); err != nil {
		t.Fatalf("move project skill: %v", err)
	}
	installed := newSkillSource(t, "shared", "trusted", "print('installed')\n")
	if err := os.Rename(installed, filepath.Join(installedRoot, "shared")); err != nil {
		t.Fatalf("move installed skill: %v", err)
	}
	homeOnly := newSkillSource(t, "home_only", "validated", "print('home')\n")
	if err := os.Rename(homeOnly, filepath.Join(installedRoot, "home_only")); err != nil {
		t.Fatalf("move installed-only skill: %v", err)
	}
	// 一个坏技能不应该让整个加载失败。
	if err := os.MkdirAll(filepath.Join(installedRoot, "broken"), 0o755); err != nil {
		t.Fatalf("mkdir broken: %v", err)
	}
	if err := os.WriteFile(filepath.Join(installedRoot, "broken", "tool.json"), []byte("{oops"), 0o644); err != nil {
		t.Fatalf("write broken manifest: %v", err)
	}

	loaded, err := LoadRoots([]Root{
		{Dir: projectRoot, Label: "project"},
		{Dir: installedRoot, Label: "installed"},
		{Dir: installedRoot, Label: "duplicate"},
	}, t.TempDir(), nil)
	if err != nil {
		t.Fatalf("LoadRoots: %v", err)
	}

	byName := make(map[string]*Skill, len(loaded))
	for _, skill := range loaded {
		byName[skill.Name()] = skill
	}
	if len(byName) != 2 {
		t.Fatalf("loaded %d skills, want 2: %v", len(byName), byName)
	}
	if got := byName["shared"].Dir; got != filepath.Join(projectRoot, "shared") {
		t.Fatalf("shared resolved to %q, want the project copy", got)
	}
	if _, ok := byName["home_only"]; !ok {
		t.Fatal("installed-only skill was not loaded")
	}
	if _, ok := byName["broken"]; ok {
		t.Fatal("broken skill was loaded")
	}
}
