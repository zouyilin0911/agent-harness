package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDeleteFileRequiresConfirmation(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "a.txt")
	if err := os.WriteFile(path, []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	tool := newDeleteFileTool(root)

	// 非交互：没有 Approver，必须拒绝且文件仍在。
	res := tool.Execute(context.Background(), map[string]any{"path": "a.txt"})
	if !res.IsError || !strings.Contains(res.Content, "confirmation") {
		t.Fatalf("expected confirmation refusal, got %+v", res)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("file should still exist: %v", err)
	}

	// 显式注入一个拒绝的 Approver。
	ctxDeny := WithApprover(context.Background(), func(string) bool { return false })
	res = tool.Execute(ctxDeny, map[string]any{"path": "a.txt"})
	if !res.IsError || !strings.Contains(res.Content, "canceled") {
		t.Fatalf("expected denial, got %+v", res)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("file should still exist after denial: %v", err)
	}
}

func TestDeleteFileWithApproval(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"a.txt", "b.txt"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	tool := newDeleteFileTool(root)
	ctx := WithApprover(context.Background(), func(prompt string) bool {
		return strings.Contains(prompt, "a.txt") && strings.Contains(prompt, "b.txt")
	})
	res := tool.Execute(ctx, map[string]any{"paths": []any{"a.txt", "b.txt"}})
	if res.IsError {
		t.Fatalf("delete failed: %+v", res)
	}
	for _, name := range []string{"a.txt", "b.txt"} {
		if _, err := os.Stat(filepath.Join(root, name)); !os.IsNotExist(err) {
			t.Fatalf("%s should be deleted, stat err=%v", name, err)
		}
	}
}

func TestDeleteFileStaysInWorkspace(t *testing.T) {
	root := t.TempDir()
	outside := filepath.Join(filepath.Dir(root), "outside-delete-test.txt")
	if err := os.WriteFile(outside, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(outside)

	tool := newDeleteFileTool(root)
	ctx := WithApprover(context.Background(), func(string) bool { return true })

	res := tool.Execute(ctx, map[string]any{"path": "../outside-delete-test.txt"})
	if !res.IsError || !strings.Contains(res.Content, "escapes") {
		t.Fatalf("expected escape rejection, got %+v", res)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatalf("outside file must be untouched: %v", err)
	}
}

func TestDeleteFileRejectsSymlink(t *testing.T) {
	if err := os.Symlink("target", filepath.Join(t.TempDir(), "link")); err != nil {
		t.Skipf("symlink not supported: %v", err)
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "target"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("target", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	tool := newDeleteFileTool(root)
	ctx := WithApprover(context.Background(), func(string) bool { return true })
	res := tool.Execute(ctx, map[string]any{"path": "link"})
	if !res.IsError || !strings.Contains(res.Content, "symlink") {
		t.Fatalf("expected symlink refusal, got %+v", res)
	}
	if _, err := os.Lstat(filepath.Join(root, "link")); err != nil {
		t.Fatalf("symlink should still exist: %v", err)
	}
}

func TestDeleteFileNoRetryAfterDenial(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "a.txt")
	if err := os.WriteFile(path, []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	tool := newDeleteFileTool(root).(*deleteFileTool)

	prompts := 0
	ctx := WithApprover(context.Background(), func(string) bool {
		prompts++
		return false
	})

	res := tool.Execute(ctx, map[string]any{"path": "a.txt"})
	if !res.IsError || !strings.Contains(res.Content, "Do NOT retry") {
		t.Fatalf("expected denial with no-retry hint, got %+v", res)
	}
	if prompts != 1 {
		t.Fatalf("expected 1 confirmation, got %d", prompts)
	}

	// 同轮重试（含换一种路径写法）必须直接挡掉，不再打扰用户。
	for _, p := range []string{"a.txt", "./a.txt"} {
		res = tool.Execute(ctx, map[string]any{"path": p})
		if !res.IsError || !strings.Contains(res.Content, "already declined") {
			t.Fatalf("expected blocked retry for %q, got %+v", p, res)
		}
	}
	if prompts != 1 {
		t.Fatalf("retry must not prompt again, got %d prompts", prompts)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("file must remain after denial: %v", err)
	}

	// 会话级拒绝：普通聊天不会解除，agent 下一轮再请求仍被挡、不再问用户。
	tool.GrantDeletions("查询北京天气")
	res = tool.Execute(ctx, map[string]any{"path": "a.txt"})
	if !res.IsError || !strings.Contains(res.Content, "already declined") || prompts != 1 {
		t.Fatalf("unrelated chat must not restore permission, prompts=%d res=%+v", prompts, res)
	}

	// 只有用户明确再次提到该路径才重新授权（仍要走一次人工确认）。
	tool.GrantDeletions("把 a.txt 删掉")
	res = tool.Execute(ctx, map[string]any{"path": "a.txt"})
	if prompts != 2 || !res.IsError {
		t.Fatalf("explicit re-request should ask again, prompts=%d res=%+v", prompts, res)
	}
}

func TestDeleteFileDeclinedBatchBlocksSubset(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"main.go", "sub"} {
		full := filepath.Join(root, name)
		if name == "sub" {
			os.Mkdir(full, 0o755)
		} else if err := os.WriteFile(full, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	tool := newDeleteFileTool(root).(*deleteFileTool)
	prompts := 0
	ctx := WithApprover(context.Background(), func(string) bool { prompts++; return false })

	res := tool.Execute(ctx, map[string]any{"paths": []any{"main.go", "sub"}})
	if !res.IsError || prompts != 1 {
		t.Fatalf("expected one denied batch, prompts=%d res=%+v", prompts, res)
	}

	// 重试只删其中一项，也应被挡——按规范化绝对路径匹配。
	res = tool.Execute(ctx, map[string]any{"path": "main.go"})
	if !res.IsError || !strings.Contains(res.Content, "already declined") || prompts != 1 {
		t.Fatalf("expected blocked subset, prompts=%d res=%+v", prompts, res)
	}
}

func TestDeleteGrantOnlyMatchingPath(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"a.txt", "b.txt"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	tool := newDeleteFileTool(root).(*deleteFileTool)
	ctx := WithApprover(context.Background(), func(string) bool { return false })
	tool.Execute(ctx, map[string]any{"paths": []any{"a.txt", "b.txt"}})

	// 用户只重新提到 a.txt：它恢复询问，b.txt 仍保持拒绝。
	tool.GrantDeletions("把 a.txt 删掉")
	res := tool.Execute(ctx, map[string]any{"path": "a.txt"})
	if !res.IsError || !strings.Contains(res.Content, "canceled") {
		t.Fatalf("a.txt should be asked again, got %+v", res)
	}
	res = tool.Execute(ctx, map[string]any{"path": "b.txt"})
	if !res.IsError || !strings.Contains(res.Content, "already declined") {
		t.Fatalf("b.txt should stay declined, got %+v", res)
	}
}

func TestDeleteFileRejectsNonEmptyDir(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "sub")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "x"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	tool := newDeleteFileTool(root)
	ctx := WithApprover(context.Background(), func(string) bool { return true })
	res := tool.Execute(ctx, map[string]any{"path": "sub"})
	if !res.IsError || !strings.Contains(res.Content, "non-empty") {
		t.Fatalf("expected non-empty refusal, got %+v", res)
	}
}
