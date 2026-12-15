package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/zouyilin0911/agent-harness/internal/eval"
)

// copyCase 把仓库里的示例用例复制到临时目录，避免测试改动版本库。
func copyCase(t *testing.T, src, dst string) {
	t.Helper()
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	for _, name := range []string{"case.json", "events.jsonl"} {
		data, err := os.ReadFile(filepath.Join(src, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if err := os.WriteFile(filepath.Join(dst, name), data, 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
}

// -eval -eval-update 生成金标准，随后 -eval 必须通过；改了金标准必须拦住。
func TestEvalCommandGate(t *testing.T) {
	src := filepath.Join("..", "..", "cases", "fake-smoke")
	if _, err := os.Stat(filepath.Join(src, "case.json")); err != nil {
		t.Skipf("demo case missing: %v", err)
	}
	root := t.TempDir()
	caseDir := filepath.Join(root, "smoke")
	copyCase(t, src, caseDir)

	if code := runEvalCommand(root, true); code != 0 {
		t.Fatalf("update exit = %d, want 0", code)
	}
	goldenPath := filepath.Join(caseDir, "golden.json")
	golden, err := eval.LoadGolden(goldenPath)
	if err != nil {
		t.Fatalf("golden not written: %v", err)
	}

	if code := runEvalCommand(root, false); code != 0 {
		t.Fatalf("clean run exit = %d, want 0", code)
	}

	golden.Steps += 3
	if err := eval.SaveTrace(goldenPath, golden); err != nil {
		t.Fatalf("save tampered golden: %v", err)
	}
	if code := runEvalCommand(root, false); code != 1 {
		t.Fatalf("regression exit = %d, want 1", code)
	}
}

// 空目录要报用法错误（退出码 2），而不是静默成功。
func TestEvalCommandMissingCases(t *testing.T) {
	if code := runEvalCommand(t.TempDir(), false); code != 2 {
		t.Fatalf("exit = %d, want 2", code)
	}
}
