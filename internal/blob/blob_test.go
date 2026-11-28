package blob

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPutGetAndDedupe(t *testing.T) {
	store, err := New(t.TempDir(), "run-1")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if !strings.HasSuffix(store.Dir(), filepath.Join("runs", "run-1", "blobs")) {
		t.Fatalf("dir = %q", store.Dir())
	}

	content := []byte("hello blob\n")
	id, err := store.Put(content)
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	if !ValidID(id) {
		t.Fatalf("id = %q", id)
	}
	if _, err := os.Stat(store.Path(id)); err != nil {
		t.Fatalf("blob file missing: %v", err)
	}

	again, err := store.Put(content)
	if err != nil || again != id {
		t.Fatalf("second Put = %q, %v; want same id", again, err)
	}
	entries, err := os.ReadDir(store.Dir())
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("dedupe failed, files = %d", len(entries))
	}

	data, err := store.Get(id)
	if err != nil || string(data) != string(content) {
		t.Fatalf("Get = %q, %v", data, err)
	}
}

func TestRejectsBadIDs(t *testing.T) {
	store, err := New(t.TempDir(), "run-1")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"", "abc", "../../etc/passwd", strings.Repeat("A", 64), strings.Repeat("a", 63)} {
		if _, err := store.Get(id); err == nil {
			t.Fatalf("Get(%q) should fail", id)
		}
		if store.Path(id) != "" {
			t.Fatalf("Path(%q) should be empty", id)
		}
	}
}

func TestGetMissingID(t *testing.T) {
	store, err := New(t.TempDir(), "run-1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get(strings.Repeat("a", 64)); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("err = %v", err)
	}
}
