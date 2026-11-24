package memory

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/zouyilin0911/ai_agent/internal/schema"
)

func TestCompactDropsHeadAndKeepsRecent(t *testing.T) {
	ctx := context.Background()
	store := NewMemStore()
	msgs := []schema.Message{
		{Role: schema.RoleUser, Content: "build a word counter skill"},
		{Role: schema.RoleAssistant, ToolCalls: []schema.ToolCall{
			{ID: "call-1", Name: "write_file", Arguments: map[string]any{"path": "main.py"}},
		}},
		{Role: schema.RoleTool, ToolCallID: "call-1", Name: "write_file", Content: strings.Repeat("a", 4000)},
		{Role: schema.RoleAssistant, Content: "wrote the script"},
		{Role: schema.RoleUser, Content: "now run it"},
		{Role: schema.RoleAssistant, ToolCalls: []schema.ToolCall{
			{ID: "call-2", Name: "exec", Arguments: map[string]any{"command": "python3 main.py"}},
		}},
		{Role: schema.RoleTool, ToolCallID: "call-2", Name: "exec", Content: "42 words"},
	}
	for _, msg := range msgs {
		if err := store.Append(ctx, msg); err != nil {
			t.Fatalf("append: %v", err)
		}
	}

	stats, err := Compact(ctx, store, CompactPolicy{KeepRecentMessages: 3})
	if err != nil {
		t.Fatalf("Compact: %v", err)
	}
	if !stats.Compacted {
		t.Fatal("expected compaction to happen")
	}
	if stats.Dropped == 0 || stats.CountAfter >= stats.CountBefore {
		t.Fatalf("unexpected stats: %+v", stats)
	}

	got, err := store.Messages(ctx)
	if err != nil {
		t.Fatalf("messages: %v", err)
	}
	if len(got) != 4 { // 1 条摘要 + 3 条窗口
		t.Fatalf("len = %d, want 4: %+v", len(got), got)
	}
	digest := got[0]
	if digest.Role != schema.RoleUser {
		t.Fatalf("digest role = %q, want user", digest.Role)
	}
	for _, want := range []string{compactMarker, "build a word counter skill", "write_file"} {
		if !strings.Contains(digest.Content, want) {
			t.Fatalf("digest missing %q: %s", want, digest.Content)
		}
	}
	// 窗口第一条不能是孤立的 tool 消息。
	if got[1].Role == schema.RoleTool {
		t.Fatalf("window starts with an orphan tool message: %+v", got[1])
	}
}

func TestCompactNoopBelowTarget(t *testing.T) {
	ctx := context.Background()
	store := NewMemStore()
	if err := store.Append(ctx, schema.Message{Role: schema.RoleUser, Content: "hi"}); err != nil {
		t.Fatalf("append: %v", err)
	}
	stats, err := Compact(ctx, store, CompactPolicy{TargetTokens: 10000, KeepRecentMessages: 1})
	if err != nil {
		t.Fatalf("Compact: %v", err)
	}
	if stats.Compacted {
		t.Fatalf("expected no compaction, got %+v", stats)
	}
	if store.Len() != 1 {
		t.Fatalf("Len = %d, want 1", store.Len())
	}
}

// 条数不够切窗口时，历史必须「整条移出 + 折进摘要」，而不是就地裁剪。
// 就地裁剪会让 provider 的前缀缓存永久失效（命中点前移），所以这是硬约束：
// 压缩后保留下来的消息内容必须与压缩前逐字节一致。
func TestCompactFoldsInsteadOfMutatingHistory(t *testing.T) {
	ctx := context.Background()
	store := NewMemStore()
	big := strings.Repeat("x", 20000)
	msgs := []schema.Message{
		{Role: schema.RoleUser, Content: "read it"},
		{Role: schema.RoleAssistant, Content: "done"},
		{Role: schema.RoleTool, Content: big},
		{Role: schema.RoleAssistant, Content: "ok"},
		{Role: schema.RoleUser, Content: "next"},
	}
	for _, msg := range msgs {
		if err := store.Append(ctx, msg); err != nil {
			t.Fatalf("append: %v", err)
		}
	}

	// KeepRecentMessages 比总条数还多：旧实现会走「就地裁剪」分支。
	stats, err := Compact(ctx, store, CompactPolicy{KeepRecentMessages: 10})
	if err != nil {
		t.Fatalf("Compact: %v", err)
	}
	if !stats.Compacted {
		t.Fatal("expected compaction to happen")
	}

	got, err := store.Messages(ctx)
	if err != nil {
		t.Fatalf("messages: %v", err)
	}
	if len(got) != 1+minKeepRecent {
		t.Fatalf("len = %d, want %d: %+v", len(got), 1+minKeepRecent, got)
	}
	// 保留的消息内容必须原样：没有被裁掉、没有插进 clipped 标记。
	if got[1].Content != "ok" || got[2].Content != "next" {
		t.Fatalf("surviving messages were mutated: %+v", got[1:])
	}
	if strings.Contains(got[0].Content, "clipped") {
		t.Fatalf("digest should not carry a clip marker: %s", got[0].Content)
	}
	// 巨大的旧工具结果整条被移出窗口（折进摘要），不是截断后留在原位。
	for _, msg := range got {
		if len(msg.Content) >= len(big) {
			t.Fatalf("oversized tool result still in window: %d bytes", len(msg.Content))
		}
	}
	if stats.TokensAfter >= stats.TokensBefore {
		t.Fatalf("tokens did not drop: %+v", stats)
	}
}

func TestCompactPersistsToJSONL(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "run", "messages.jsonl")
	store, err := NewJSONLStore(path)
	if err != nil {
		t.Fatalf("NewJSONLStore: %v", err)
	}
	for i := 0; i < 6; i++ {
		if err := store.Append(ctx, schema.Message{Role: schema.RoleUser, Content: strings.Repeat("q", 100)}); err != nil {
			t.Fatalf("append: %v", err)
		}
	}
	if _, err := Compact(ctx, store, CompactPolicy{KeepRecentMessages: 2}); err != nil {
		t.Fatalf("Compact: %v", err)
	}
	reopened, err := NewJSONLStore(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if reopened.Len() != 3 {
		t.Fatalf("reopened Len = %d, want 3", reopened.Len())
	}
}

func TestClipToolResultKeepsHeadAndTail(t *testing.T) {
	content := "HEAD-" + strings.Repeat("中", 5000) + "-TAIL"
	clipped, ok := ClipToolResult(content, 600)
	if !ok {
		t.Fatal("expected clipping")
	}
	if len(clipped) >= len(content) {
		t.Fatalf("clipped length %d >= original %d", len(clipped), len(content))
	}
	if !strings.HasPrefix(clipped, "HEAD-") {
		t.Fatalf("head lost: %q", clipped[:20])
	}
	if !strings.HasSuffix(clipped, "-TAIL") {
		t.Fatalf("tail lost: %q", clipped[len(clipped)-20:])
	}
	if !utf8.ValidString(clipped) {
		t.Fatal("clipped string is not valid UTF-8")
	}
}

func TestClipToolResultNoChange(t *testing.T) {
	content := "short"
	if got, ok := ClipToolResult(content, 100); ok || got != content {
		t.Fatalf("ClipToolResult = %q, %v; want unchanged", got, ok)
	}
}
