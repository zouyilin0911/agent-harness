package main

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/zouyilin0911/agent-harness/internal/schema"
)

// stripANSI 去掉 termio 的颜色转义，断言只看文本。
var ansiPattern = regexp.MustCompile("\\x1b\\[[0-9;]*m")

func stripANSI(s string) string { return ansiPattern.ReplaceAllString(s, "") }

func traceEvent(t *testing.T, kind schema.EventKind, data map[string]any) schema.Event {
	t.Helper()
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return schema.Event{RunID: "r1", AgentID: "main", Kind: kind, Time: time.Now(), Data: raw}
}

// 工具调用前后各一行：→ tool {args} / ← tool ok size dur。
func TestTraceSinkRendersToolCallAndResult(t *testing.T) {
	var buf bytes.Buffer
	sink := newTraceSink(&buf)

	sink.Emit(traceEvent(t, schema.KindToolCall, map[string]any{
		"step": 1, "call_id": "c1", "tool": "read",
		"arguments": json.RawMessage(`{"path":"a.txt"}`),
	}))
	sink.Emit(traceEvent(t, schema.KindToolResult, map[string]any{
		"step": 1, "call_id": "c1", "tool": "read", "content": strings.Repeat("x", 2048),
	}))

	out := stripANSI(buf.String())
	for _, want := range []string{"→ read", `{"path":"a.txt"}`, "← read", "ok", "2.0KB"} {
		if !strings.Contains(out, want) {
			t.Fatalf("trace missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "#1") {
		t.Fatalf("llm-style step line leaked into trace:\n%s", out)
	}
}

// 普通的大模型调用不打印：llm.request / llm.response 必须完全没有输出。
func TestTraceSinkSilentOnLLMEvents(t *testing.T) {
	var buf bytes.Buffer
	sink := newTraceSink(&buf)

	sink.Emit(traceEvent(t, schema.KindLLMRequest, map[string]any{
		"step": 1, "model": "deepseek-chat", "message_count": 12,
		"estimated_tokens": 8100, "context_limit": 120000, "tool_count": 11, "temperature": 0.2,
	}))
	sink.Emit(traceEvent(t, schema.KindLLMResponse, map[string]any{
		"step": 1, "usage": map[string]any{"prompt_tokens": 8000, "completion_tokens": 120},
		"cumulative_tokens": 8120, "cache_hit_percent": 62.5,
	}))
	sink.Emit(traceEvent(t, schema.KindMemoryCompacted, map[string]any{"dropped": 4}))

	if buf.Len() != 0 {
		t.Fatalf("llm events must stay silent, got:\n%s", buf.String())
	}
}

func TestTraceSinkShowsToolErrors(t *testing.T) {
	var buf bytes.Buffer
	sink := newTraceSink(&buf)
	sink.Emit(traceEvent(t, schema.KindToolCall, map[string]any{"call_id": "c1", "tool": "write"}))
	sink.Emit(traceEvent(t, schema.KindToolResult, map[string]any{
		"call_id": "c1", "tool": "write", "is_error": true,
		"content": "write rejected: data directory is read-only\nmore detail",
	}))

	out := stripANSI(buf.String())
	if !strings.Contains(out, "ERROR") {
		t.Fatalf("missing ERROR marker:\n%s", out)
	}
	if !strings.Contains(out, "read-only") {
		t.Fatalf("missing first line of the error:\n%s", out)
	}
	if strings.Contains(out, "more detail") {
		t.Fatalf("only the first line should be echoed:\n%s", out)
	}
}

func TestTraceSinkShowsApprovalAndChildAgent(t *testing.T) {
	var buf bytes.Buffer
	sink := newTraceSink(&buf)

	approval := traceEvent(t, schema.KindApprovalDecision, map[string]any{
		"tool": "delete", "allow": false, "decided_by": "human", "grant": "session",
	})
	approval.AgentID = "main-sub-1"
	sink.Emit(approval)

	out := stripANSI(buf.String())
	for _, want := range []string{"[main-sub-1]", "approval deny", "tool=delete", "by=human", "grant=session"} {
		if !strings.Contains(out, want) {
			t.Fatalf("trace missing %q:\n%s", want, out)
		}
	}
}

func TestTraceSinkIgnoresUnknownAndBrokenData(t *testing.T) {
	var buf bytes.Buffer
	sink := newTraceSink(&buf)
	if err := sink.Emit(schema.Event{Kind: schema.KindRunStarted, Data: json.RawMessage(`{`)}); err != nil {
		t.Fatalf("broken payload must not fail: %v", err)
	}
	if buf.Len() != 0 {
		t.Fatalf("unexpected output: %s", buf.String())
	}
}
