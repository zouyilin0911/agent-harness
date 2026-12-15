package memory

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zouyilin0911/agent-harness/internal/schema"
)

func appendMessages(t *testing.T, store Store, contents ...string) {
	t.Helper()
	ctx := context.Background()
	for _, content := range contents {
		if err := store.Append(ctx, schema.Message{Role: schema.RoleUser, Content: content}); err != nil {
			t.Fatalf("append %q: %v", content, err)
		}
	}
}

func visibleContents(t *testing.T, store Store) []string {
	t.Helper()
	msgs, err := store.Messages(context.Background())
	if err != nil {
		t.Fatalf("Messages: %v", err)
	}
	out := make([]string, len(msgs))
	for i, msg := range msgs {
		out[i] = msg.Content
	}
	return out
}

func countLines(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		t.Fatalf("read %s: %v", path, err)
	}
	lines := 0
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) != "" {
			lines++
		}
	}
	return lines
}

// 压缩后 Messages() 与旧行为等价，但 messages.jsonl 的原始条数一条不少。
func TestFoldKeepsRawLogAppendOnly(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "runs", "run-1", "messages.jsonl")
	store, err := NewJSONLStore(path)
	if err != nil {
		t.Fatalf("NewJSONLStore: %v", err)
	}
	appendMessages(t, store, "m1", "m2", "m3", "m4", "m5", "m6")

	stats, err := Compact(ctx, store, CompactPolicy{KeepRecentMessages: 2})
	if err != nil {
		t.Fatalf("Compact: %v", err)
	}
	if !stats.Compacted || stats.Mode != "fold" {
		t.Fatalf("stats = %+v, want a fold compaction", stats)
	}

	// 投影：digest + 最近 2 条，与旧实现一致。
	got := visibleContents(t, store)
	if len(got) != 3 {
		t.Fatalf("visible = %v, want 3 messages", got)
	}
	if !strings.HasPrefix(got[0], compactMarker) {
		t.Fatalf("first message is not the digest: %q", got[0])
	}
	if got[1] != "m5" || got[2] != "m6" {
		t.Fatalf("tail = %v, want m5,m6", got[1:])
	}

	// 原始流水不缩水：6 条消息仍在文件里，fold 记录另存。
	if raw := countLines(t, path); raw != 6 {
		t.Fatalf("raw messages = %d lines, want 6 (append-only)", raw)
	}
	if folds := countLines(t, path+".folds"); folds != 1 {
		t.Fatalf("fold records = %d, want 1", folds)
	}
	if store.Len() != 3 {
		t.Fatalf("Len = %d, want 3 (visible)", store.Len())
	}
}

// 折叠后继续追加：新消息必须排在 digest 之后，而不是被折叠掉。
func TestFoldThenAppend(t *testing.T) {
	ctx := context.Background()
	store := NewMemStore()
	appendMessages(t, store, "m1", "m2", "m3", "m4")
	if _, err := Compact(ctx, store, CompactPolicy{KeepRecentMessages: 1}); err != nil {
		t.Fatalf("Compact: %v", err)
	}
	appendMessages(t, store, "m5")

	got := visibleContents(t, store)
	if len(got) != 3 || got[1] != "m4" || got[2] != "m5" {
		t.Fatalf("visible = %v, want digest,m4,m5", got)
	}
}

// 二次压缩：上一轮摘要要被承接进新摘要，原始偏移按"扣除摘要"累加。
func TestSecondFoldCarriesDigestForward(t *testing.T) {
	ctx := context.Background()
	store := NewMemStore()
	appendMessages(t, store, "m1", "m2", "m3", "m4", "m5", "m6")

	if _, err := Compact(ctx, store, CompactPolicy{KeepRecentMessages: 2}); err != nil {
		t.Fatalf("first Compact: %v", err)
	}
	appendMessages(t, store, "m7", "m8")
	stats, err := Compact(ctx, store, CompactPolicy{KeepRecentMessages: 2})
	if err != nil {
		t.Fatalf("second Compact: %v", err)
	}
	if !stats.Compacted {
		t.Fatal("second compaction did nothing")
	}

	got := visibleContents(t, store)
	if len(got) != 3 || got[1] != "m7" || got[2] != "m8" {
		t.Fatalf("visible = %v, want digest,m7,m8", got)
	}
	// 新摘要必须承接旧摘要的内容（旧摘要里的用户请求不该丢）。
	if !strings.Contains(got[0], "earlier summary carried forward") {
		t.Fatalf("digest did not carry the previous summary forward:\n%s", got[0])
	}
	// 折叠状态：6+2 条原始消息，投影 3 条 → 折叠了 7 条（含被替换的旧摘要）。
	if store.Len() != 3 {
		t.Fatalf("Len = %d, want 3", store.Len())
	}
}

// 重开进程：折叠状态从 folds 文件恢复，投影与关闭前一致。
func TestFoldSurvivesReopen(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "messages.jsonl")
	store, err := NewJSONLStore(path)
	if err != nil {
		t.Fatalf("NewJSONLStore: %v", err)
	}
	appendMessages(t, store, "m1", "m2", "m3", "m4")
	if _, err := Compact(ctx, store, CompactPolicy{KeepRecentMessages: 1}); err != nil {
		t.Fatalf("Compact: %v", err)
	}
	before := visibleContents(t, store)

	reopened, err := NewJSONLStore(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	after := visibleContents(t, reopened)
	if len(after) != len(before) {
		t.Fatalf("visible after reopen = %v, want %v", after, before)
	}
	for i := range before {
		if before[i] != after[i] {
			t.Fatalf("message %d changed across reopen: %q -> %q", i, before[i], after[i])
		}
	}
}

// 折叠参数必须校验：空摘要、越界条数都要报错且不改状态。
func TestFoldRejectsBadInput(t *testing.T) {
	ctx := context.Background()
	store := NewMemStore()
	appendMessages(t, store, "m1", "m2")

	if err := store.Fold(ctx, "", 1); err == nil {
		t.Fatal("empty digest should be rejected")
	}
	if err := store.Fold(ctx, "digest", 0); err == nil {
		t.Fatal("folded=0 should be rejected")
	}
	if err := store.Fold(ctx, "digest", 5); err == nil {
		t.Fatal("folding more than visible should be rejected")
	}
	if got := visibleContents(t, store); len(got) != 2 {
		t.Fatalf("failed folds must not change state: %v", got)
	}
}

// 只实现 Rewriter 的存储仍能压缩（外部实现的兼容路径）。
type rewriteOnlyStore struct{ inner *MemStore }

func (s rewriteOnlyStore) Append(ctx context.Context, msg schema.Message) error {
	return s.inner.Append(ctx, msg)
}
func (s rewriteOnlyStore) Messages(ctx context.Context) ([]schema.Message, error) {
	return s.inner.Messages(ctx)
}
func (s rewriteOnlyStore) Len() int            { return s.inner.Len() }
func (s rewriteOnlyStore) EstimateTokens() int { return s.inner.EstimateTokens() }
func (s rewriteOnlyStore) Replace(ctx context.Context, msgs []schema.Message) error {
	return s.inner.Replace(ctx, msgs)
}

func TestCompactFallsBackToRewriter(t *testing.T) {
	ctx := context.Background()
	store := rewriteOnlyStore{inner: NewMemStore()}
	appendMessages(t, store, "m1", "m2", "m3", "m4")

	stats, err := Compact(ctx, store, CompactPolicy{KeepRecentMessages: 1})
	if err != nil {
		t.Fatalf("Compact: %v", err)
	}
	if stats.Mode != "rewrite" {
		t.Fatalf("mode = %q, want rewrite", stats.Mode)
	}
	if got := visibleContents(t, store); len(got) != 2 {
		t.Fatalf("visible = %v, want digest+m4", got)
	}
}

// 没实现 Folder 也没实现 Rewriter 的存储要给出明确错误。
type plainStore struct{}

func (plainStore) Append(context.Context, schema.Message) error { return nil }
func (plainStore) Messages(context.Context) ([]schema.Message, error) {
	return nil, nil
}
func (plainStore) Len() int            { return 0 }
func (plainStore) EstimateTokens() int { return 0 }

func TestCompactRejectsPlainStore(t *testing.T) {
	_, err := Compact(context.Background(), plainStore{}, CompactPolicy{})
	if err == nil || !strings.Contains(err.Error(), "neither") {
		t.Fatalf("err = %v, want explicit no-support error", err)
	}
}
