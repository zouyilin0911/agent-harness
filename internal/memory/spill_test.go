package memory

import (
	"strings"
	"testing"

	"github.com/zouyilin0911/agent-harness/internal/blob"
)

func newBlobStore(t *testing.T) *blob.Store {
	t.Helper()
	store, err := blob.New(t.TempDir(), "run-1")
	if err != nil {
		t.Fatalf("blob.New: %v", err)
	}
	return store
}

func TestSpillKeepsSmallContent(t *testing.T) {
	store := newBlobStore(t)
	out, id, changed := Spill(store, "short", 100)
	if changed || id != "" || out != "short" {
		t.Fatalf("Spill = %q, %q, %v", out, id, changed)
	}
}

func TestSpillWritesBlobAndPreview(t *testing.T) {
	store := newBlobStore(t)
	content := strings.Repeat("abcdefghij", 2000) // 20KB
	out, id, changed := Spill(store, content, 1000)
	if !changed || !blob.ValidID(id) {
		t.Fatalf("changed=%v id=%q", changed, id)
	}
	if len(out) > 1000 {
		t.Fatalf("preview length = %d, want <= 1000", len(out))
	}
	if !strings.HasPrefix(out, "abcdefghij") {
		t.Fatalf("head missing: %q", out[:40])
	}
	if !strings.Contains(out, "read_blob id="+id) {
		t.Fatalf("marker missing: %q", out)
	}
	if !strings.HasSuffix(out, "abcdefghij") {
		t.Fatalf("tail missing: %q", out[len(out)-40:])
	}
	if got := SpillMarkerID(out); got != id {
		t.Fatalf("SpillMarkerID = %q, want %q", got, id)
	}
	stored, err := store.Get(id)
	if err != nil || string(stored) != content {
		t.Fatalf("stored blob mismatch: len=%d err=%v", len(stored), err)
	}
}

func TestSpillFallsBackWithoutStore(t *testing.T) {
	content := strings.Repeat("x", 500)
	out, id, changed := Spill(nil, content, 100)
	if !changed || id != "" {
		t.Fatalf("changed=%v id=%q", changed, id)
	}
	if len(out) >= len(content) {
		t.Fatalf("fallback did not shrink content: %d", len(out))
	}
	if !strings.Contains(out, "clipped") {
		t.Fatalf("fallback marker missing: %q", out)
	}
}

// 中文内容必须在 rune 边界切开，不能出现半个字符。
func TestSpillCutsOnRuneBoundary(t *testing.T) {
	store := newBlobStore(t)
	content := strings.Repeat("中文测试", 2000)
	out, id, changed := Spill(store, content, 1000)
	if !changed || id == "" {
		t.Fatal("expected spill")
	}
	if !strings.ContainsRune(out, '中') && !strings.ContainsRune(out, '文') {
		t.Fatalf("head looks broken: %q", out[:20])
	}
	if !utf8Valid(out) {
		t.Fatalf("preview is not valid UTF-8")
	}
}

func utf8Valid(s string) bool {
	for _, r := range s {
		if r == '\uFFFD' {
			return false
		}
	}
	return true
}
