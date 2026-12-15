package tools

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/zouyilin0911/agent-harness/internal/sandbox"
)

type recordingRunner struct{ calls []string }

func (r *recordingRunner) Run(_ context.Context, command string) (sandbox.Result, error) {
	r.calls = append(r.calls, command)
	return sandbox.Result{Command: command, Stdout: "ok"}, nil
}

func resetAll(set []Tool) {
	for _, tool := range set {
		if r, ok := tool.(Resettable); ok {
			r.Reset()
		}
	}
}

func TestExecSelfWrittenProgramRequiresConfirmation(t *testing.T) {
	root := t.TempDir()
	runner := &recordingRunner{}
	set := NewBuiltinSet(root, runner)
	var writeTool, execTool Tool
	for _, tool := range set {
		switch tool.Name() {
		case "write":
			writeTool = tool
		case "exec":
			execTool = tool
		}
	}

	// agent 写出一个 Go 程序。
	res := writeTool.Execute(context.Background(), map[string]any{
		"path": "wxcheck/main.go", "content": "package main",
	})
	if res.IsError {
		t.Fatalf("write failed: %s", res.Content)
	}

	args := map[string]any{"command": "go run wxcheck/main.go"}

	// 1. 非交互：没有 approver，默认拒绝，且 runner 完全没被调用。
	res = execTool.Execute(context.Background(), args)
	if !res.IsError || !strings.Contains(res.Content, "no approver") {
		t.Fatalf("expected fail-closed without approver, got %+v", res)
	}
	if len(runner.calls) != 0 {
		t.Fatalf("runner must not execute without approval, calls=%v", runner.calls)
	}

	// 2. 交互拒绝：弹一次确认，不执行；同轮重试直接挡掉，不再打扰用户。
	prompts := 0
	ctxDeny := WithApprover(context.Background(), func(string) bool { prompts++; return false })
	res = execTool.Execute(ctxDeny, args)
	if !res.IsError || !strings.Contains(res.Content, "declined") {
		t.Fatalf("expected decline, got %+v", res)
	}
	if prompts != 1 || len(runner.calls) != 0 {
		t.Fatalf("prompts=%d calls=%v", prompts, runner.calls)
	}
	res = execTool.Execute(ctxDeny, args)
	if !res.IsError || !strings.Contains(res.Content, "already declined") || prompts != 1 {
		t.Fatalf("expected no-retry, prompts=%d res=%+v", prompts, res)
	}

	// 3. 同轮拒绝后，即使换个"总是批准"的 approver 也不放行——拒绝是硬状态。
	ctxOK := WithApprover(context.Background(), func(string) bool { return true })
	res = execTool.Execute(ctxOK, args)
	if !res.IsError || len(runner.calls) != 0 {
		t.Fatalf("declined command must stay blocked, calls=%v res=%+v", runner.calls, res)
	}

	// 4. 下一轮重置后，重新写出的程序仍需重新确认，批准后才执行。
	resetAll(set)
	res = writeTool.Execute(context.Background(), map[string]any{
		"path": "wxcheck/main.go", "content": "package main",
	})
	if res.IsError {
		t.Fatalf("rewrite failed: %s", res.Content)
	}
	res = execTool.Execute(ctxDeny, args)
	if prompts != 2 || !res.IsError {
		t.Fatalf("after reset expected a fresh confirmation, prompts=%d res=%+v", prompts, res)
	}
	resetAll(set)
	res = writeTool.Execute(context.Background(), map[string]any{
		"path": "wxcheck/main.go", "content": "package main",
	})
	res = execTool.Execute(ctxOK, args)
	if res.IsError || len(runner.calls) != 1 {
		t.Fatalf("approved exec should run once, calls=%v res=%+v", runner.calls, res)
	}
}

func TestExecUnrelatedCommandNeedsNoConfirmation(t *testing.T) {
	root := t.TempDir()
	runner := &recordingRunner{}
	set := NewBuiltinSet(root, runner)
	var execTool Tool
	for _, tool := range set {
		if tool.Name() == "exec" {
			execTool = tool
		}
	}
	ctx := context.Background()
	res := execTool.Execute(ctx, map[string]any{"command": "go version"})
	if res.IsError || len(runner.calls) != 1 {
		t.Fatalf("unrelated command should run freely, calls=%v res=%+v", runner.calls, res)
	}
}

func TestExecSelfWrittenProgramDirFormAlsoNeedsConfirmation(t *testing.T) {
	root := t.TempDir()
	runner := &recordingRunner{}
	set := NewBuiltinSet(root, runner)
	var writeTool, execTool Tool
	for _, tool := range set {
		switch tool.Name() {
		case "write":
			writeTool = tool
		case "exec":
			execTool = tool
		}
	}
	writeTool.Execute(context.Background(), map[string]any{
		"path": "wxcheck/main.go", "content": "package main",
	})

	// 换成目录形式调用，仍应识别为本轮写出的程序。
	res := execTool.Execute(context.Background(), map[string]any{"command": "go run ./wxcheck"})
	if !res.IsError || !strings.Contains(res.Content, "self-written") {
		t.Fatalf("dir form should be guarded, got %+v", res)
	}
	if len(runner.calls) != 0 {
		t.Fatalf("runner must not execute, calls=%v", runner.calls)
	}
}

func TestPathEscapeRejected(t *testing.T) {
	root := t.TempDir()
	reg := NewRegistry()
	reg.MustRegister(NewBuiltinSet(root, nil)...)

	cases := []struct {
		name string
		args map[string]any
	}{
		{"read", map[string]any{"path": "../../etc/passwd"}},
		{"write", map[string]any{"path": "../../tmp/escape.txt", "content": "x"}},
		{"list", map[string]any{"path": "../.."}},
		{"move", map[string]any{"from": "../../etc/passwd", "to": "x"}},
	}
	for _, tc := range cases {
		tool, ok := reg.Get(tc.name)
		if !ok {
			t.Fatalf("工具 %s 未注册", tc.name)
		}
		res := tool.Execute(context.Background(), tc.args)
		if !res.IsError {
			t.Errorf("%s 越界路径应返回 IsError=true", tc.name)
			continue
		}
		if !strings.Contains(res.Content, "escapes working directory") {
			t.Errorf("%s 错误信息 = %q，应说明路径逃出工作目录", tc.name, res.Content)
		}
	}
}

func TestRenameFile(t *testing.T) {
	root := t.TempDir()
	reg := NewRegistry()
	reg.MustRegister(NewBuiltinSet(root, nil)...)
	renameTool, _ := reg.Get("move")

	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}

	// 正常改名，目标目录不存在时自动创建。
	write("a.txt", "one")
	res := renameTool.Execute(context.Background(), map[string]any{"from": "a.txt", "to": "sub/b.txt"})
	if res.IsError {
		t.Fatalf("rename: %s", res.Content)
	}
	data, err := os.ReadFile(filepath.Join(root, "sub", "b.txt"))
	if err != nil || string(data) != "one" {
		t.Fatalf("renamed content = %q, err = %v", string(data), err)
	}

	// 越界拒绝。
	write("c.txt", "two")
	res = renameTool.Execute(context.Background(), map[string]any{"from": "c.txt", "to": "../../escape.txt"})
	if !res.IsError || !strings.Contains(res.Content, "escapes working directory") {
		t.Fatalf("escape result = IsError:%v content:%q", res.IsError, res.Content)
	}

	// 目标已存在且 overwrite=false 时拒绝。
	write("d.txt", "new")
	write("e.txt", "old")
	res = renameTool.Execute(context.Background(), map[string]any{"from": "d.txt", "to": "e.txt"})
	if !res.IsError || !strings.Contains(res.Content, "already exists") {
		t.Fatalf("existing target result = IsError:%v content:%q", res.IsError, res.Content)
	}
	data, _ = os.ReadFile(filepath.Join(root, "e.txt"))
	if string(data) != "old" {
		t.Fatalf("target was overwritten unexpectedly: %q", string(data))
	}

	// overwrite=true 覆盖目标。
	res = renameTool.Execute(context.Background(), map[string]any{"from": "d.txt", "to": "e.txt", "overwrite": true})
	if res.IsError {
		t.Fatalf("overwrite rename: %s", res.Content)
	}
	data, _ = os.ReadFile(filepath.Join(root, "e.txt"))
	if string(data) != "new" {
		t.Fatalf("overwritten content = %q, want new", string(data))
	}
	if _, err := os.Stat(filepath.Join(root, "d.txt")); !os.IsNotExist(err) {
		t.Fatalf("source should be gone after rename")
	}
}

func TestSymlinkEscapeAndWriteProtection(t *testing.T) {
	root := t.TempDir()
	reg := NewRegistry()
	reg.MustRegister(NewBuiltinSet(root, nil)...)

	outsideLink := filepath.Join(root, "passwd-link")
	if err := os.Symlink("/etc/passwd", outsideLink); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	readTool, _ := reg.Get("read")
	writeTool, _ := reg.Get("write")
	renameTool, _ := reg.Get("move")

	res := readTool.Execute(context.Background(), map[string]any{"path": "passwd-link"})
	if !res.IsError || !strings.Contains(res.Content, "escapes working directory") {
		t.Fatalf("read symlink escape = IsError:%v content:%q", res.IsError, res.Content)
	}
	if strings.Contains(res.Content, "root:") {
		t.Fatal("read leaked /etc/passwd through symlink")
	}

	res = writeTool.Execute(context.Background(), map[string]any{"path": "passwd-link", "content": "x"})
	if !res.IsError {
		t.Fatal("write through symlink should be rejected")
	}

	if err := os.WriteFile(filepath.Join(root, "inside.txt"), []byte("inside"), 0o644); err != nil {
		t.Fatalf("write inside.txt: %v", err)
	}
	insideLink := filepath.Join(root, "inside-link")
	if err := os.Symlink("inside.txt", insideLink); err != nil {
		t.Fatalf("symlink inside: %v", err)
	}
	res = readTool.Execute(context.Background(), map[string]any{"path": "inside-link"})
	if res.IsError || res.Content != "inside" {
		t.Fatalf("read inside symlink = IsError:%v content:%q", res.IsError, res.Content)
	}
	res = writeTool.Execute(context.Background(), map[string]any{"path": "inside-link", "content": "x"})
	if !res.IsError || !strings.Contains(res.Content, "refusing to write through symlink") {
		t.Fatalf("write inside symlink = IsError:%v content:%q", res.IsError, res.Content)
	}

	if err := os.WriteFile(filepath.Join(root, "rename-src.txt"), []byte("src"), 0o644); err != nil {
		t.Fatalf("write rename source: %v", err)
	}
	res = renameTool.Execute(context.Background(), map[string]any{
		"from": "rename-src.txt", "to": "inside-link", "overwrite": true,
	})
	if !res.IsError || !strings.Contains(res.Content, "refusing to rename over symlink") {
		t.Fatalf("rename over symlink = IsError:%v content:%q", res.IsError, res.Content)
	}
}

func TestReadWriteWithinRoot(t *testing.T) {
	root := t.TempDir()
	reg := NewRegistry()
	reg.MustRegister(NewBuiltinSet(root, nil)...)

	writeTool, _ := reg.Get("write")
	res := writeTool.Execute(context.Background(), map[string]any{
		"path":    "sub/hello.txt",
		"content": "你好 harness",
	})
	if res.IsError {
		t.Fatalf("write 失败: %s", res.Content)
	}
	data, err := os.ReadFile(filepath.Join(root, "sub", "hello.txt"))
	if err != nil {
		t.Fatalf("读取写入文件: %v", err)
	}
	if string(data) != "你好 harness" {
		t.Fatalf("文件内容 = %q", string(data))
	}

	readTool, _ := reg.Get("read")
	res = readTool.Execute(context.Background(), map[string]any{"path": "sub/hello.txt"})
	if res.IsError || res.Content != "你好 harness" {
		t.Fatalf("read 结果: IsError=%v Content=%q", res.IsError, res.Content)
	}
}

func TestListDirIncludesMetadata(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "hello.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := os.Mkdir(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	reg := NewRegistry()
	reg.MustRegister(NewBuiltinSet(root, nil)...)
	listTool, _ := reg.Get("list")

	res := listTool.Execute(context.Background(), map[string]any{"path": "."})
	if res.IsError {
		t.Fatalf("list: %s", res.Content)
	}
	// 每条形如 "name\tsize\tmode"，目录以 / 结尾、size 为 -。
	if !strings.Contains(res.Content, "hello.txt\t5\t") {
		t.Fatalf("expected hello.txt with size=5 and mode, got:\n%s", res.Content)
	}
	if !strings.Contains(res.Content, "sub/\t-\td") {
		t.Fatalf("expected sub/ with size=- and mode starting d, got:\n%s", res.Content)
	}
}

// 配了命名空间后端时，exec 工具必须真的把命令放进隔离环境里跑，
// 而不是绕过 runner 直接本地执行。
func TestExecUsesJailRunnerWhenConfigured(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("namespace isolation is linux-only")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := sandbox.ProbeJail(ctx, ""); err != nil {
		t.Skipf("user namespaces unavailable: %v", err)
	}

	root := t.TempDir()
	secret := t.TempDir()
	if err := os.WriteFile(filepath.Join(secret, "key.txt"), []byte("TOPSECRET"), 0o600); err != nil {
		t.Fatalf("write secret: %v", err)
	}

	policy := sandbox.DefaultPolicy()
	policy.WorkDir = root
	policy.Timeout = 15 * time.Second
	jail, err := sandbox.NewJailRunner(sandbox.JailConfig{Policy: policy, MaskPaths: []string{secret}})
	if err != nil {
		t.Fatalf("NewJailRunner: %v", err)
	}

	var execTool Tool
	for _, tool := range NewBuiltinSet(root, jail) {
		if tool.Name() == "exec" {
			execTool = tool
		}
	}
	if execTool == nil {
		t.Fatal("exec not registered")
	}

	res := execTool.Execute(ctx, map[string]any{"command": "pwd"})
	if res.IsError {
		t.Fatalf("exec pwd failed: %s", res.Content)
	}
	if !strings.Contains(res.Content, filepath.Base(root)) {
		t.Fatalf("pwd output = %q, want the jail workdir", res.Content)
	}
}
