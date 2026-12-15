package eval

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zouyilin0911/agent-harness/internal/schema"
)

func mkEvent(seq int64, kind schema.EventKind, data any) schema.Event {
	raw, _ := json.Marshal(data)
	return schema.Event{RunID: "run-1", AgentID: "main", Seq: seq, Kind: kind, Data: raw}
}

func TestTraceFromEventsCollectsMetrics(t *testing.T) {
	events := []schema.Event{
		mkEvent(1, schema.KindLLMRequest, map[string]any{"step": 1}),
		mkEvent(2, schema.KindLLMResponse, map[string]any{"step": 1, "cache_break": false}),
		mkEvent(3, schema.KindToolCall, map[string]any{"step": 1, "call_id": "c1", "tool": "read", "arguments": map[string]any{"path": "a.txt"}}),
		mkEvent(4, schema.KindToolResult, map[string]any{"step": 1, "call_id": "c1", "is_error": false}),
		mkEvent(5, schema.KindMemoryCompacted, map[string]any{"dropped": 4}),
		mkEvent(6, schema.KindLLMRequest, map[string]any{"step": 2}),
		mkEvent(7, schema.KindLLMResponse, map[string]any{"step": 2, "cache_break": true}),
		mkEvent(8, schema.KindToolCall, map[string]any{"step": 2, "call_id": "c2", "tool": "write", "arguments": map[string]any{"path": "b.txt", "content": "x"}}),
		mkEvent(9, schema.KindToolResult, map[string]any{"step": 2, "call_id": "c2", "is_error": true}),
		mkEvent(10, schema.KindRunFinished, map[string]any{
			"steps": 2, "finish_reason": "finished",
			"usage": schema.Usage{PromptTokens: 100, CompletionTokens: 20, TotalTokens: 120, CachedTokens: 80},
		}),
	}

	trace, err := TraceFromEvents(events)
	if err != nil {
		t.Fatalf("TraceFromEvents: %v", err)
	}
	if trace.Steps != 2 || trace.FinishReason != "finished" {
		t.Fatalf("trace = %+v", trace)
	}
	if got := trace.ToolNames(); len(got) != 2 || got[0] != "read" || got[1] != "write" {
		t.Fatalf("tools = %v", got)
	}
	if trace.Tools[0].IsError || !trace.Tools[1].IsError {
		t.Fatalf("is_error pairing wrong: %+v", trace.Tools)
	}
	if trace.CacheBreaks != 1 || !trace.Compacted {
		t.Fatalf("cache_breaks=%d compacted=%v", trace.CacheBreaks, trace.Compacted)
	}
	if trace.Usage.TotalTokens != 120 {
		t.Fatalf("usage = %+v", trace.Usage)
	}
	if trace.RunID != "run-1" {
		t.Fatalf("run id = %q", trace.RunID)
	}
}

// 参数按键序不同但语义相同，不能算差异。
func TestCanonicalArgumentsIgnoreKeyOrder(t *testing.T) {
	a := json.RawMessage(`{"a":1,"b":{"x":2,"y":3}}`)
	b := json.RawMessage(`{"b":{"y":3,"x":2},"a":1}`)
	if !sameArguments(a, b) {
		t.Fatal("key order should not matter")
	}
	if sameArguments(a, json.RawMessage(`{"a":2,"b":{"x":2,"y":3}}`)) {
		t.Fatal("value change must be detected")
	}
}

func TestLoadTraceRequiresContiguousSeq(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "events.jsonl")
	lines := []string{
		`{"run_id":"r","agent_id":"main","seq":1,"kind":"llm.request","data":{}}`,
		`{"run_id":"r","agent_id":"main","seq":3,"kind":"run.finished","data":{}}`,
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadTrace(path); err == nil || !strings.Contains(err.Error(), "Seq=3") {
		t.Fatalf("err = %v, want a seq gap error", err)
	}
}

// 没有 run.finished（中途崩溃）时退回请求数，仍然可比。
func TestTraceFallsBackToRequestCount(t *testing.T) {
	trace, err := TraceFromEvents([]schema.Event{
		mkEvent(1, schema.KindLLMRequest, map[string]any{"step": 1}),
		mkEvent(2, schema.KindLLMRequest, map[string]any{"step": 2}),
	})
	if err != nil {
		t.Fatalf("TraceFromEvents: %v", err)
	}
	if trace.Steps != 2 {
		t.Fatalf("steps = %d, want 2", trace.Steps)
	}
}
