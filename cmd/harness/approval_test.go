package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zouyilin0911/ai_agent/internal/policy"
	"github.com/zouyilin0911/ai_agent/internal/tools"
)

// 验证交互 REPL 注入的 Approver 确实能驱动 delete_file：
// 控制台回答 y 才删除，回答 n 则保留。危险工具与 REPL 共用同一个 scanner，
// 所以这里必须走完整的 runInteractive 路径。
func TestInteractiveDeleteApproval(t *testing.T) {
	for _, tc := range []struct {
		name    string
		answer  string
		deleted bool
	}{
		{"approve", "y\n", true},
		{"deny", "n\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			target := filepath.Join(root, "victim.txt")
			if err := os.WriteFile(target, []byte("data"), 0o644); err != nil {
				t.Fatal(err)
			}
			reg := tools.NewRegistry()
			reg.MustRegister(tools.NewBuiltinSet(root, nil)...)
			deleteTool, ok := reg.Get("delete_file")
			if !ok {
				t.Fatal("delete_file not registered")
			}

			var out strings.Builder
			in := "delete\n" + tc.answer + "/exit\ny\n"
			turn := func(ctx context.Context, line string) (string, error) {
				res := deleteTool.Execute(ctx, map[string]any{"path": "victim.txt"})
				return res.Content, nil
			}
			if err := runInteractive(context.Background(), turn, strings.NewReader(in), &out, root, "test", nil); err != nil {
				t.Fatal(err)
			}
			_, statErr := os.Stat(target)
			if tc.deleted {
				if !os.IsNotExist(statErr) {
					t.Fatalf("file should be deleted after approval, stat err=%v", statErr)
				}
			} else if statErr != nil {
				t.Fatalf("file should survive denial, stat err=%v", statErr)
			}
			if !strings.Contains(out.String(), "[y/N") {
				t.Fatalf("missing approval prompt:\n%s", out.String())
			}
		})
	}
}

// 交互里回答 a（always）应该把授权写进 approvals.json，并且当次就生效。
func TestInteractiveAlwaysGrantPersists(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "victim.txt")
	if err := os.WriteFile(target, []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	approvals := filepath.Join(t.TempDir(), "approvals.json")
	store, err := policy.OpenGrantStore(approvals)
	if err != nil {
		t.Fatalf("OpenGrantStore: %v", err)
	}
	reg := tools.NewRegistry()
	reg.MustRegister(tools.NewBuiltinSet(root, nil)...)
	deleteTool, _ := reg.Get("delete_file")

	var out strings.Builder
	turn := func(ctx context.Context, line string) (string, error) {
		res := deleteTool.Execute(ctx, map[string]any{"path": "victim.txt"})
		return res.Content, nil
	}
	auth := &policy.Engine{Grants: store}
	in := "delete\na\n/exit\ny\n"
	if err := runInteractive(context.Background(), turn, strings.NewReader(in), &out, root, "test", auth); err != nil {
		t.Fatalf("runInteractive: %v", err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("file should be deleted after 'always' grant, stat err=%v", err)
	}
	entries := store.List()
	if len(entries) != 1 || entries[0].Grant != policy.GrantAlways {
		t.Fatalf("approvals = %+v, want one always grant", entries)
	}
	if _, err := os.Stat(approvals); err != nil {
		t.Fatalf("approvals file not written: %v", err)
	}
}
