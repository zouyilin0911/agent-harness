package main

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/zouyilin0911/ai_agent/internal/schema"
)

// stripANSI 去掉 termio 的颜色转义，断言只看文本。
var ansiPattern = regexp.MustCompile("\x1b\\[[0-9;]*m")

func stripANSI(s string) string { return ansiPattern.ReplaceAllString(s, "") }

func traceEvent(t *testing.T, kind schema.EventKind, data map[string]any) schema.Event {
	t.Helper()
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return schema.Event{RunID: "r1", AgentID: "main", Kind: kind, Time: time.Now(), Data: raw}
}

func TestTraceSinkRendersToolAndLLMLines(t *testing.T) {
	var buf bytes.Buffer
	sink := newTraceSink(&buf)

	events := []schema.Event{
		traceEvent(t, schema.KindToolCall, map[string]any{
			"step": 1, "call_id": "c1", "tool": "read",
			"arguments": json.RawMessage(`{"path":"a.txt"}`),
		}),
		traceEvent(t, schema.KindToolResult, map[string]any{
			"step": 1, "call_id": "c1", "tool": "read", "content": strings.Repeat("x", 2048),
		}),
		traceEvent(t, schema.KindLLMRequest, map[string]any{
			"step": 2, "model": "deepseek-chat", "message_count": 12,
			"estimated_tokens": 8100, "context_limit": 120000, "tool_count": 10, "temperature": 0.7,
		}),
		traceEvent(t, schema.KindLLMResponse, map[string]any{
			"step": 2,
			"usage": map[string]any{
				"prompt_tokens": 8000, "completion_tokens": 312, "total_tokens": 8312,
				"cached_tokens": 5000,
			},
			"cumulative_tokens": 41000, "cache_hit_percent": 62.5,
		}),
	}
	for _, ev := range events {
		if err := sink.Emit(ev); err != nil {
			t.Fatalf("emit %s: %v", ev.Kind, err)
		}
	}

	out := stripANSI(buf.String())
	for _, want := range []string{
		"→ read",
		`{"path":"a.txt"}`,
		"← read",
		"2.0KB",
		"#2 deepseek-chat",
		"msgs=12",
		"est=8.1K",
		"ctx=120K",
		"tools=10",
		"temp=0.7",
		"in=8K",
		"out=312",
		"cache=62.5%",
		"cum=41K",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("trace missing %q:\n%s", want, out)
		}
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

func TestTraceSinkMarksChildAgents(t *testing.T) {
	var buf bytes.Buffer
	sink := newTraceSink(&buf)
	ev := traceEvent(t, schema.KindToolCall, map[string]any{"call_id": "c1", "tool": "list"})
	ev.AgentID = "main-sub-1"
	sink.Emit(ev)

	if !strings.Contains(buf.String(), "[main-sub-1]") {
		t.Fatalf("child agent prefix missing:\n%s", buf.String())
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
