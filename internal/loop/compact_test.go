package loop

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/zouyilin0911/agent-harness/internal/event"
	"github.com/zouyilin0911/agent-harness/internal/llm"
	"github.com/zouyilin0911/agent-harness/internal/memory"
	"github.com/zouyilin0911/agent-harness/internal/schema"
	"github.com/zouyilin0911/agent-harness/internal/tools"
)

// captureProvider 记录每次请求实际发出的消息，用于断言压缩是否生效。
type captureProvider struct {
	mu      sync.Mutex
	calls   [][]schema.Message
	replies []*llm.Response
	idx     int
}

func (*captureProvider) Name() string { return "capture" }

func (p *captureProvider) Chat(ctx context.Context, req llm.Request) (*llm.Response, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, req.Messages)
	if len(p.replies) == 0 {
		return &llm.Response{Message: schema.Message{Role: schema.RoleAssistant, Content: "done"}}, nil
	}
	resp := p.replies[p.idx]
	if p.idx < len(p.replies)-1 {
		p.idx++
	}
	return resp, nil
}

func (p *captureProvider) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.calls)
}

func (p *captureProvider) firstCall() []schema.Message {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.calls) == 0 {
		return nil
	}
	return p.calls[0]
}

func TestEngineCompactsBeforeLLMCall(t *testing.T) {
	root := t.TempDir()
	bus := event.NewBus()
	sink := event.NewMemorySink()
	bus.AddSink(sink)

	store := memory.NewMemStore()
	ctx := context.Background()
	// 12 条较长的历史，故意把估算 token 顶到压缩水位之上。
	for i := 0; i < 12; i++ {
		role := schema.RoleUser
		if i%2 == 1 {
			role = schema.RoleAssistant
		}
		if err := store.Append(ctx, schema.Message{Role: role, Content: strings.Repeat("h", 400)}); err != nil {
			t.Fatalf("seed append: %v", err)
		}
	}

	registry := tools.NewRegistry()
	registry.MustRegister(tools.NewBuiltinSet(root, nil)...)
	provider := &captureProvider{}

	engine, err := New(Options{
		RunID:             "run-compact",
		AgentID:           "main",
		Model:             "capture",
		SystemPrompt:      "sys",
		Provider:          provider,
		Tools:             registry,
		Memory:            store,
		Bus:               bus,
		MaxSteps:          2,
		MaxTokens:         0,
		ContextLimit:      4000,
		CompactAtTokens:   1200, // 恰好低于种子历史的 1202 token
		CompactKeepRecent: 4,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if _, err := engine.Run(ctx, "final task"); err != nil {
		t.Fatalf("Run: %v", err)
	}

	if provider.callCount() != 1 {
		t.Fatalf("llm calls = %d, want 1", provider.callCount())
	}
	sent := provider.firstCall()
	// system + 摘要 + 4 条窗口 = 6，留一点余量避免把实现细节写死。
	if len(sent) > 8 {
		t.Fatalf("sent %d messages, compaction did not kick in (history len=%d)", len(sent), store.Len())
	}
	if sent[0].Role != schema.RoleSystem {
		t.Fatalf("first message role = %q, want system", sent[0].Role)
	}
	if !strings.Contains(sent[1].Content, "[earlier conversation compacted") {
		t.Fatalf("second message is not the compaction digest: %q", sent[1].Content)
	}

	var compacted bool
	for _, ev := range sink.Events() {
		if ev.Kind == schema.KindMemoryCompacted {
			compacted = true
			break
		}
	}
	if !compacted {
		t.Fatal("memory.compacted event not emitted")
	}
}

func TestEngineFailsWhenContextExceedsLimit(t *testing.T) {
	root := t.TempDir()
	bus := event.NewBus()
	bus.AddSink(event.NewMemorySink())

	store := memory.NewMemStore()
	ctx := context.Background()
	// 3 条超大消息：条数不足以切窗口，裁剪后仍然超限。
	for i := 0; i < 3; i++ {
		if err := store.Append(ctx, schema.Message{Role: schema.RoleUser, Content: strings.Repeat("x", 40000)}); err != nil {
			t.Fatalf("seed append: %v", err)
		}
	}

	registry := tools.NewRegistry()
	registry.MustRegister(tools.NewBuiltinSet(root, nil)...)

	engine, err := New(Options{
		RunID:             "run-overflow",
		AgentID:           "main",
		Model:             "capture",
		SystemPrompt:      "sys",
		Provider:          &captureProvider{},
		Tools:             registry,
		Memory:            store,
		Bus:               bus,
		MaxSteps:          1,
		MaxTokens:         0,
		ContextLimit:      5000,
		CompactAtTokens:   2500,
		CompactKeepRecent: 10,
		ToolResultChars:   6000,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	result, err := engine.Run(ctx, "task")
	if err == nil {
		t.Fatal("expected context limit error")
	}
	if !strings.Contains(err.Error(), "context limit exceeded") {
		t.Fatalf("err = %v", err)
	}
	if result == nil || result.FinishReason != "context limit exceeded" {
		t.Fatalf("result = %+v", result)
	}
}

// 压缩必须留在「追加」一侧：messages.jsonl 的原始条数不减少，
// 模型看到的是投影（摘要 + 未折叠部分）。这样事后还能回放完整会话。
func TestCompactionKeepsRawMessagesOnDisk(t *testing.T) {
	root := t.TempDir()
	bus := event.NewBus()
	sink := event.NewMemorySink()
	bus.AddSink(sink)

	path := filepath.Join(t.TempDir(), "runs", "run-append", "messages.jsonl")
	store, err := memory.NewJSONLStore(path)
	if err != nil {
		t.Fatalf("NewJSONLStore: %v", err)
	}
	ctx := context.Background()
	const seeded = 6
	// 每条 ≈250 token，6 条约 1500，稳稳越过 1200 的压缩水位。
	for i := 0; i < seeded; i++ {
		if err := store.Append(ctx, schema.Message{Role: schema.RoleUser, Content: strings.Repeat("q", 1000)}); err != nil {
			t.Fatalf("seed append: %v", err)
		}
	}

	provider := &captureProvider{replies: []*llm.Response{{Message: schema.Message{Role: schema.RoleAssistant, Content: "done"}}}}
	registry := tools.NewRegistry()
	registry.MustRegister(tools.NewBuiltinSet(root, nil)...)

	engine, err := New(Options{
		RunID:             "run-append",
		AgentID:           "main",
		Model:             "capture",
		SystemPrompt:      "sys",
		Provider:          provider,
		Tools:             registry,
		Memory:            store,
		Bus:               bus,
		MaxSteps:          2,
		ContextLimit:      4000,
		CompactAtTokens:   1200,
		CompactKeepRecent: 2,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := engine.Run(ctx, "final task"); err != nil {
		t.Fatalf("Run: %v", err)
	}

	// 磁盘上仍是全部原始消息（种子 + 本轮 user + assistant 回复）。
	raw := readJSONLines(t, path)
	if len(raw) < seeded+1 {
		t.Fatalf("raw messages = %d lines, want >= %d (append-only)", len(raw), seeded+1)
	}
	// 可见的必须是投影：比原始条数少，且首条是摘要。
	visible, err := store.Messages(ctx)
	if err != nil {
		t.Fatalf("Messages: %v", err)
	}
	if len(visible) >= len(raw) {
		t.Fatalf("visible = %d, raw = %d: compaction did not project anything", len(visible), len(raw))
	}
	if !strings.HasPrefix(visible[0].Content, "[earlier conversation compacted") {
		t.Fatalf("projected head is not the digest: %q", visible[0].Content)
	}

	var mode string
	for _, ev := range sink.Events() {
		if ev.Kind != schema.KindMemoryCompacted {
			continue
		}
		var data map[string]any
		if err := json.Unmarshal(ev.Data, &data); err != nil {
			t.Fatalf("decode event: %v", err)
		}
		if got, _ := data["mode"].(string); got != "" {
			mode = got
		}
	}
	if mode != "fold" {
		t.Fatalf("memory.compacted mode = %q, want fold", mode)
	}
	// fold 记录与消息分离：原始流水里不应出现折叠记录。
	for _, line := range raw {
		if strings.Contains(line, `"after"`) {
			t.Fatalf("fold record leaked into messages.jsonl: %s", line)
		}
	}
}

func readJSONLines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var out []string
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) != "" {
			out = append(out, line)
		}
	}
	return out
}

// 录制开关：默认事件里不带模型原文，开了 RecordAssistant 才带（评测回放依赖它）。
func TestLLMResponseRecordsAssistantOnlyWhenAsked(t *testing.T) {
	runOnce := func(record bool) map[string]any {
		bus := event.NewBus()
		sink := event.NewMemorySink()
		bus.AddSink(sink)
		registry := tools.NewRegistry()
		registry.MustRegister(tools.NewBuiltinSet(t.TempDir(), nil)...)
		engine, err := New(Options{
			RunID:           "run-record",
			AgentID:         "main",
			Model:           "capture",
			SystemPrompt:    "sys",
			Provider:        &captureProvider{replies: []*llm.Response{{Message: schema.Message{Role: schema.RoleAssistant, Content: "hello"}}}},
			Tools:           registry,
			Memory:          memory.NewMemStore(),
			Bus:             bus,
			MaxSteps:        1,
			RecordAssistant: record,
		})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if _, err := engine.Run(context.Background(), "hi"); err != nil {
			t.Fatalf("Run: %v", err)
		}
		for _, ev := range sink.Events() {
			if ev.Kind != schema.KindLLMResponse {
				continue
			}
			var data map[string]any
			if err := json.Unmarshal(ev.Data, &data); err != nil {
				t.Fatalf("decode: %v", err)
			}
			return data
		}
		t.Fatal("no llm.response event")
		return nil
	}

	if data := runOnce(false); data["assistant"] != nil {
		t.Fatalf("assistant must be absent by default: %+v", data["assistant"])
	}
	recorded := runOnce(true)
	assistant, ok := recorded["assistant"].(map[string]any)
	if !ok || assistant["content"] != "hello" {
		t.Fatalf("assistant payload = %+v", recorded["assistant"])
	}
}
