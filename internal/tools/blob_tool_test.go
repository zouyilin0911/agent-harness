package tools

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/zouyilin0911/agent-harness/internal/blob"
)

func newBlobTool(t *testing.T) (Tool, *blob.Store, string) {
	t.Helper()
	store, err := blob.New(t.TempDir(), "run-1")
	if err != nil {
		t.Fatalf("blob.New: %v", err)
	}
	var b strings.Builder
	for i := 1; i <= 30; i++ {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	id, err := store.Put([]byte(b.String()))
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	return NewReadBlobTool(store), store, id
}

func TestReadBlobFullAndPaged(t *testing.T) {
	tool, _, id := newBlobTool(t)

	res := tool.Execute(context.Background(), map[string]any{"id": id})
	if res.IsError {
		t.Fatalf("read_blob failed: %s", res.Content)
	}
	if !strings.Contains(res.Content, "line 1") || !strings.Contains(res.Content, "line 30") {
		t.Fatalf("full read = %q", res.Content)
	}
	if got := res.Data["lines"]; got != 30 {
		t.Fatalf("lines = %v", got)
	}

	paged := tool.Execute(context.Background(), map[string]any{"id": id, "offset": float64(10), "limit": float64(5)})
	if paged.IsError {
		t.Fatalf("paged read failed: %s", paged.Content)
	}
	if !strings.HasPrefix(paged.Content, "line 10\n") || !strings.Contains(paged.Content, "line 14") {
		t.Fatalf("paged = %q", paged.Content)
	}
	if strings.Contains(paged.Content, "line 15\n") {
		t.Fatalf("limit ignored: %q", paged.Content)
	}
	if !strings.Contains(paged.Content, "use offset=15") {
		t.Fatalf("missing next-offset hint: %q", paged.Content)
	}
	if !paged.Truncated {
		t.Fatal("paged read should be truncated")
	}
}

func TestReadBlobRejectsBadInput(t *testing.T) {
	tool, _, id := newBlobTool(t)
	cases := []struct {
		name string
		args map[string]any
		want string
	}{
		{"bad id", map[string]any{"id": "../../etc/passwd"}, "not a blob id"},
		{"unknown id", map[string]any{"id": strings.Repeat("a", 64)}, "not found"},
		{"missing id", map[string]any{}, "missing argument id"},
		{"offset zero", map[string]any{"id": id, "offset": float64(0)}, "offset must be"},
		{"offset beyond", map[string]any{"id": id, "offset": float64(99)}, "beyond the end"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := tool.Execute(context.Background(), tc.args)
			if !res.IsError || !strings.Contains(res.Content, tc.want) {
				t.Fatalf("res = %+v, want error containing %q", res, tc.want)
			}
		})
	}
}
