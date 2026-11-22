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
		if !strings.Contains(res.Content, "工作目录") && !strings.Contains(res.Content, "逃出") {
			t.Errorf("%s 错误信息 = %q，应说明路径逃出工作目录", tc.name, res.Content)
		}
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
