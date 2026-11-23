package memory

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIndexRebuildAndRecall(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	dataDir := t.TempDir()
	store, err := NewFactStore(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Put(ctx, FactUser, Fact{
		Subject: "preference/short-answers",
		Tags:    []string{"style"},
		Body:    "## 事实\n用户偏好简短回复。\n\n## 影响\n回答控制在三句话以内。",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Put(ctx, FactProject, Fact{
		Subject: "arch/dag-scheduling",
		Body:    "## 决策\nDAG 任务板采用就绪集调度，JoinAny 汇聚。",
	}); err != nil {
		t.Fatal(err)
	}

	idx, err := NewIndex(dataDir, root)
	if err != nil {
		t.Fatal(err)
	}
	stats, err := idx.Rebuild(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Added != 2 || stats.Scanned != 2 {
		t.Fatalf("stats = %+v", stats)
	}
	for _, name := range []string{manifestName, postingsName, vectorsName} {
		if _, err := os.Stat(filepath.Join(idx.Dir(), name)); err != nil {
			t.Fatalf("missing %s: %v", name, err)
		}
	}

	hits, err := idx.Recall(ctx, "简短回复", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) == 0 || !strings.Contains(hits[0].Subject, "short-answers") {
		t.Fatalf("hits = %+v", hits)
	}
	if hits[0].Kind != FactUser {
		t.Fatalf("kind = %s", hits[0].Kind)
	}

	// 增量：无变化时不应重新解析。
	stats, err = idx.Rebuild(ctx, false)
	if err != nil || stats.Unchanged != 2 || stats.Added != 0 {
		t.Fatalf("incremental stats = %+v err = %v", stats, err)
	}

	// 删掉派生索引后仍然能召回（重建即可）。
	for _, name := range []string{postingsName, vectorsName, manifestName} {
		os.Remove(filepath.Join(idx.Dir(), name))
	}
	if _, err := idx.Recall(ctx, "简短回复", 5); err != nil {
		t.Fatal(err)
	}
	stats, err = idx.Rebuild(ctx, true)
	if err != nil || stats.Added != 2 {
		t.Fatalf("rebuild after delete = %+v err = %v", stats, err)
	}
}

func TestTokenizeChineseBigram(t *testing.T) {
	tokens := tokenize("用户偏好简短回复")
	joined := strings.Join(tokens, "|")
	for _, want := range []string{"用户", "户偏", "偏好", "简短", "回复"} {
		if !strings.Contains(joined, want) {
			t.Errorf("tokenize missing %q in %s", want, joined)
		}
	}
}
