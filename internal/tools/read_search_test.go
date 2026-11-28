package tools

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeLines(t *testing.T, dir, name string, count int) string {
	t.Helper()
	path := filepath.Join(dir, name)
	var b strings.Builder
	for i := 1; i <= count; i++ {
		fmt.Fprintf(&b, "line %d\n", i)
	}
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
	return path
}

func TestReadPagination(t *testing.T) {
	root := t.TempDir()
	writeLines(t, root, "long.txt", 50)
	tool := newReadToolWithScopes(mustScopes(root))

	res := tool.Execute(context.Background(), map[string]any{
		"path": "long.txt", "offset": float64(10), "limit": float64(5),
	})
	if res.IsError {
		t.Fatalf("read failed: %s", res.Content)
	}
	body := res.Content
	if !strings.HasPrefix(body, "line 10\n") || !strings.Contains(body, "line 14") {
		t.Fatalf("unexpected slice:\n%s", body)
	}
	if strings.Contains(body, "line 15\n") {
		t.Fatalf("limit not respected:\n%s", body)
	}
	if !strings.Contains(body, "use offset=15 to continue") {
		t.Fatalf("missing next-offset hint:\n%s", body)
	}
	if got := res.Data["lines"]; got != 50 {
		t.Fatalf("lines = %v, want 50", got)
	}
	if got := res.Data["returned"]; got != 5 {
		t.Fatalf("returned = %v, want 5", got)
	}
	if !res.Truncated {
		t.Fatal("paginated read should be marked truncated")
	}
}

func TestReadLastPageAndValidation(t *testing.T) {
	root := t.TempDir()
	writeLines(t, root, "short.txt", 3)
	tool := newReadToolWithScopes(mustScopes(root))

	res := tool.Execute(context.Background(), map[string]any{"path": "short.txt", "offset": float64(2)})
	if res.IsError {
		t.Fatalf("read failed: %s", res.Content)
	}
	if !strings.Contains(res.Content, "line 2") || !strings.Contains(res.Content, "line 3") {
		t.Fatalf("last page = %q", res.Content)
	}
	if strings.Contains(res.Content, "offset=") {
		t.Fatalf("last page must not suggest another offset: %q", res.Content)
	}

	for _, tc := range []struct {
		name string
		args map[string]any
		want string
	}{
		{"zero offset", map[string]any{"path": "short.txt", "offset": float64(0)}, "offset must be"},
		{"beyond end", map[string]any{"path": "short.txt", "offset": float64(9)}, "beyond the end"},
		{"zero limit", map[string]any{"path": "short.txt", "limit": float64(0)}, "limit must be"},
		{"bad type", map[string]any{"path": "short.txt", "limit": "ten"}, "must be an integer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := tool.Execute(context.Background(), tc.args)
			if !res.IsError || !strings.Contains(res.Content, tc.want) {
				t.Fatalf("res = %+v, want error containing %q", res, tc.want)
			}
		})
	}
}

func TestSearchFindsMatchesWithGlob(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "pkg", "a.go"), []byte("package a\nfunc Target() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "pkg", "b.md"), []byte("Target is documented here\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tool := newSearchToolWithScopes(mustScopes(root))

	res := tool.Execute(context.Background(), map[string]any{"pattern": "Target", "glob": "*.go"})
	if res.IsError {
		t.Fatalf("search failed: %s", res.Content)
	}
	if !strings.Contains(res.Content, "pkg/a.go:2: func Target()") {
		t.Fatalf("missing go match:\n%s", res.Content)
	}
	if strings.Contains(res.Content, "b.md") {
		t.Fatalf("glob not applied:\n%s", res.Content)
	}

	all := tool.Execute(context.Background(), map[string]any{"pattern": "Target"})
	if !strings.Contains(all.Content, "b.md:1:") {
		t.Fatalf("without glob the markdown file should match:\n%s", all.Content)
	}
}

func TestSearchCaseInsensitiveAndNoMatch(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "x.txt"), []byte("Hello World\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tool := newSearchToolWithScopes(mustScopes(root))

	res := tool.Execute(context.Background(), map[string]any{"pattern": "hello", "ignore_case": true})
	if res.IsError || !strings.Contains(res.Content, "x.txt:1: Hello World") {
		t.Fatalf("case-insensitive search = %+v", res)
	}

	miss := tool.Execute(context.Background(), map[string]any{"pattern": "nope"})
	if miss.IsError || !strings.Contains(miss.Content, "no matches") {
		t.Fatalf("no-match result = %+v", miss)
	}
}

func TestSearchSkipsBinaryAndRespectsLimit(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "bin.dat"), []byte("match\x00\x01"), 0o644); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for i := 0; i < 20; i++ {
		b.WriteString("match\n")
	}
	if err := os.WriteFile(filepath.Join(root, "many.txt"), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	tool := newSearchToolWithScopes(mustScopes(root))

	res := tool.Execute(context.Background(), map[string]any{"pattern": "match", "max_results": float64(3)})
	if res.IsError {
		t.Fatalf("search failed: %s", res.Content)
	}
	if strings.Contains(res.Content, "bin.dat") {
		t.Fatalf("binary file must be skipped:\n%s", res.Content)
	}
	if !strings.Contains(res.Content, "stopped at 3 matches") {
		t.Fatalf("missing stop note:\n%s", res.Content)
	}
	if got := res.Data["matches"]; got != 3 {
		t.Fatalf("matches = %v, want 3", got)
	}
}

func TestSearchRejectsBadPatternAndEscape(t *testing.T) {
	root := t.TempDir()
	tool := newSearchToolWithScopes(mustScopes(root))

	res := tool.Execute(context.Background(), map[string]any{"pattern": "("})
	if !res.IsError || !strings.Contains(res.Content, "invalid pattern") {
		t.Fatalf("bad pattern = %+v", res)
	}
	res = tool.Execute(context.Background(), map[string]any{"pattern": "x", "path": "../"})
	if !res.IsError {
		t.Fatalf("escape should be rejected: %+v", res)
	}
}
