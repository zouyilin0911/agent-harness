package memory

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFactStorePutListGetDelete(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	store, err := NewFactStore(root)
	if err != nil {
		t.Fatal(err)
	}
	fact := Fact{
		Subject: "gotcha/raw-github-blocked",
		Tags:    []string{"network", "github"},
		Body:    "## 事实\nraw.githubusercontent.com 被拦截。\n\n## 影响\n改用 github.com 的 raw 通道。",
		Sources: []string{"run-1"},
	}
	path, err := store.Put(ctx, FactUser, fact)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(path) != "gotcha__raw-github-blocked.md" {
		t.Fatalf("filename = %s", filepath.Base(path))
	}
	got, err := store.Get(ctx, FactUser, fact.Subject)
	if err != nil {
		t.Fatal(err)
	}
	if got.Subject != fact.Subject || len(got.Tags) != 2 || !strings.Contains(got.Body, "raw.githubusercontent.com") {
		t.Fatalf("got = %+v", got)
	}
	list, err := store.List(ctx, FactUser)
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %+v err = %v", list, err)
	}
	projectFacts, err := store.List(ctx, FactProject)
	if err != nil || len(projectFacts) != 0 {
		t.Fatalf("project should be empty: %+v %v", projectFacts, err)
	}
	if err := store.Delete(ctx, FactUser, fact.Subject); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("file still exists: %v", err)
	}
}

func TestSubjectToFilenameRejectsTraversal(t *testing.T) {
	for _, subject := range []string{"", "..", "/etc/passwd", `..\evil`} {
		if name, err := SubjectToFilename(subject); err == nil {
			t.Errorf("subject %q unexpectedly accepted as %q", subject, name)
		}
	}
	if name, err := SubjectToFilename("arch/dag-scheduling"); err != nil || name != "arch__dag-scheduling.md" {
		t.Fatalf("name=%q err=%v", name, err)
	}
}

func TestPutRefusesCredentials(t *testing.T) {
	store, err := NewFactStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.Put(context.Background(), FactUser, Fact{
		Subject: "bad/secret",
		Body:    "TOKEN_HUB_APIKEY=sk-abcdef1234567890abcdef",
	})
	if err == nil {
		t.Fatal("credential-like content was accepted")
	}
}

func TestSnapshotTruncatesTopAndWrapsUntrusted(t *testing.T) {
	ctx := context.Background()
	store, err := NewFactStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 12; i++ {
		if _, err := store.Put(ctx, FactUser, Fact{
			Subject: "topic/fact-" + string(rune('a'+i)),
			Body:    "line-" + string(rune('a'+i)),
		}); err != nil {
			t.Fatal(err)
		}
	}
	snapshot, err := store.Snapshot(ctx, 200)
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{"<UNTRUSTED_CONTENT>", "<MEMORY_CONTEXT>", TruncatedNotice} {
		if !strings.Contains(snapshot, part) {
			t.Errorf("snapshot missing %q: %s", part, snapshot)
		}
	}
	if len(snapshot) > 500 {
		t.Errorf("snapshot too long: %d", len(snapshot))
	}
}

func TestAppendCandidateOnlyWritesSession(t *testing.T) {
	ctx := context.Background()
	store, err := NewFactStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path, err := store.AppendCandidate(ctx, "run-1", "user prefers short answers")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(path, filepath.Join("session", "run-1", "candidates.md")) {
		t.Fatalf("path = %s", path)
	}
	data, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), "user prefers short answers") {
		t.Fatalf("candidate content = %q err = %v", data, err)
	}
}
