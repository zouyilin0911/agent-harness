package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPathEscapeRejected(t *testing.T) {
	root := t.TempDir()
	reg := NewRegistry()
	reg.MustRegister(NewBuiltinSet(root, nil)...)

	cases := []struct {
		name string
		args map[string]any
	}{
		{"read_file", map[string]any{"path": "../../etc/passwd"}},
		{"write_file", map[string]any{"path": "../../tmp/escape.txt", "content": "x"}},
		{"list_dir", map[string]any{"path": "../.."}},
		{"rename_file", map[string]any{"from": "../../etc/passwd", "to": "x"}},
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
	renameTool, _ := reg.Get("rename_file")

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
	readTool, _ := reg.Get("read_file")
	writeTool, _ := reg.Get("write_file")
	renameTool, _ := reg.Get("rename_file")

	res := readTool.Execute(context.Background(), map[string]any{"path": "passwd-link"})
	if !res.IsError || !strings.Contains(res.Content, "escapes working directory") {
		t.Fatalf("read symlink escape = IsError:%v content:%q", res.IsError, res.Content)
	}
	if strings.Contains(res.Content, "root:") {
		t.Fatal("read_file leaked /etc/passwd through symlink")
	}

	res = writeTool.Execute(context.Background(), map[string]any{"path": "passwd-link", "content": "x"})
	if !res.IsError {
		t.Fatal("write_file through symlink should be rejected")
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

	writeTool, _ := reg.Get("write_file")
	res := writeTool.Execute(context.Background(), map[string]any{
		"path":    "sub/hello.txt",
		"content": "你好 harness",
	})
	if res.IsError {
		t.Fatalf("write_file 失败: %s", res.Content)
	}
	data, err := os.ReadFile(filepath.Join(root, "sub", "hello.txt"))
	if err != nil {
		t.Fatalf("读取写入文件: %v", err)
	}
	if string(data) != "你好 harness" {
		t.Fatalf("文件内容 = %q", string(data))
	}

	readTool, _ := reg.Get("read_file")
	res = readTool.Execute(context.Background(), map[string]any{"path": "sub/hello.txt"})
	if res.IsError || res.Content != "你好 harness" {
		t.Fatalf("read_file 结果: IsError=%v Content=%q", res.IsError, res.Content)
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
	listTool, _ := reg.Get("list_dir")

	res := listTool.Execute(context.Background(), map[string]any{"path": "."})
	if res.IsError {
		t.Fatalf("list_dir: %s", res.Content)
	}
	// 每条形如 "name\tsize\tmode"，目录以 / 结尾、size 为 -。
	if !strings.Contains(res.Content, "hello.txt\t5\t") {
		t.Fatalf("expected hello.txt with size=5 and mode, got:\n%s", res.Content)
	}
	if !strings.Contains(res.Content, "sub/\t-\td") {
		t.Fatalf("expected sub/ with size=- and mode starting d, got:\n%s", res.Content)
	}
}
