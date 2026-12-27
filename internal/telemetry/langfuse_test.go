package telemetry

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zouyilin0911/agent-harness/internal/config"
	"github.com/zouyilin0911/agent-harness/internal/schema"
)

type captured struct {
	header http.Header
	body   otlpPayload
	raw    string
}

func captureServer(t *testing.T, status int) (*httptest.Server, *[]captured) {
	t.Helper()
	var mu sync.Mutex
	var got []captured
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var p otlpPayload
		_ = json.Unmarshal(b, &p)
		mu.Lock()
		got = append(got, captured{header: r.Header.Clone(), body: p, raw: string(b)})
		mu.Unlock()
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	return srv, &got
}

func flatten(p otlpPayload) []otlpSpan {
	var out []otlpSpan
	for _, rs := range p.ResourceSpans {
		for _, ss := range rs.ScopeSpans {
			out = append(out, ss.Spans...)
		}
	}
	return out
}

func attrValue(sp otlpSpan, key string) string {
	for _, a := range sp.Attributes {
		if a.Key == key {
			if a.Value.StringValue != "" {
				return a.Value.StringValue
			}
			return a.Value.IntValue
		}
	}
	return ""
}

func sampleEvents() []schema.Event {
	base := time.Date(2026, 12, 27, 8, 0, 0, 0, time.UTC)
	ev := func(seq int, d time.Duration, kind schema.EventKind, data any) schema.Event {
		return schema.Event{
			RunID: "run-1", AgentID: "main", Seq: int64(seq), Kind: kind,
			Time: base.Add(d), Data: schema.MarshalData(data),
		}
	}
	return []schema.Event{
		ev(1, 0, schema.KindRunStarted, map[string]any{"task": "say hi", "model": "deepseek-v4.1-flash"}),
		ev(2, 10*time.Millisecond, schema.KindLLMRequest, map[string]any{"step": 1, "model": "deepseek-v4.1-flash", "provider": "openai", "estimated_tokens": 200}),
		ev(3, 120*time.Millisecond, schema.KindLLMResponse, map[string]any{
			"step": 1, "tool_calls": 1, "content_len": 0, "cache_hit_percent": 50.0,
			"usage": schema.Usage{PromptTokens: 1000, CompletionTokens: 100, TotalTokens: 1100, CachedTokens: 500},
		}),
		ev(4, 130*time.Millisecond, schema.KindToolCall, map[string]any{
			"step": 1, "call_id": "call_1", "tool": "write",
			"arguments": map[string]any{"path": "a.txt", "api_key": "sk-lf-secret1234567890"},
		}),
		ev(5, 150*time.Millisecond, schema.KindApprovalDecision, map[string]any{
			"step": 1, "tool": "write", "allow": true, "decided_by": "human(remote)",
		}),
		ev(6, 160*time.Millisecond, schema.KindToolResult, map[string]any{
			"step": 1, "call_id": "call_1", "tool": "write", "content": "written", "is_error": false,
		}),
		ev(7, 200*time.Millisecond, schema.KindRunFinished, map[string]any{
			"summary": "done", "steps": 1, "finish_reason": "completed",
			"usage": schema.Usage{TotalTokens: 1100},
		}),
	}
}

func TestLangfuseSinkSpanTree(t *testing.T) {
	srv, got := captureServer(t, http.StatusOK)
	cfg := config.TelemetryConfig{
		Enabled: true, Endpoint: srv.URL, PublicKey: "pk-lf-local-dev",
		SecretKey: "sk-lf-local-dev", SessionID: "th-abc",
	}
	sink, err := NewLangfuseSink(cfg, "run-1", "th-other")
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range sampleEvents() {
		if err := sink.Emit(ev); err != nil {
			t.Fatal(err)
		}
	}
	if err := sink.Close(); err != nil {
		t.Fatal(err)
	}
	if len(*got) == 0 {
		t.Fatal("no OTLP request sent")
	}
	first := (*got)[0]
	wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte("pk-lf-local-dev:sk-lf-local-dev"))
	if first.header.Get("Authorization") != wantAuth {
		t.Fatalf("auth = %q, want %q", first.header.Get("Authorization"), wantAuth)
	}
	if first.header.Get("x-langfuse-ingestion-version") != "4" {
		t.Fatalf("missing ingestion version header")
	}

	spans := flatten(first.body)
	byName := make(map[string]otlpSpan)
	var gen, tool, approval otlpSpan
	for _, sp := range spans {
		byName[sp.Name] = sp
		if attrValue(sp, "langfuse.observation.type") == "generation" {
			gen = sp
		}
		if attrValue(sp, "langfuse.observation.type") == "tool" {
			tool = sp
		}
		if strings.HasPrefix(sp.Name, "approval ") {
			approval = sp
		}
		if attrValue(sp, "langfuse.session.id") != "th-abc" {
			t.Fatalf("span %q missing session id: %q", sp.Name, attrValue(sp, "langfuse.session.id"))
		}
		if sp.StartTimeUnixNano == "" || sp.EndTimeUnixNano == "" {
			t.Fatalf("span %q missing timestamps", sp.Name)
		}
		if sp.TraceID != gen.TraceID || len(sp.TraceID) != 32 || len(sp.SpanID) != 16 {
			t.Fatalf("span %q invalid trace/span ids", sp.Name)
		}
	}
	root, ok := byName["harness run"]
	if !ok {
		t.Fatal("root span missing")
	}
	if root.ParentSpanID != "" {
		t.Fatalf("root should have no parent, got %q", root.ParentSpanID)
	}
	if gen.SpanID == "" || gen.ParentSpanID != root.SpanID {
		t.Fatalf("generation parent = %q, want %q", gen.ParentSpanID, root.SpanID)
	}
	if attrValue(gen, "gen_ai.usage.total_tokens") != "1100" {
		t.Fatalf("generation usage = %q", attrValue(gen, "gen_ai.usage.total_tokens"))
	}
	if tool.SpanID == "" || tool.ParentSpanID != gen.SpanID {
		t.Fatalf("tool parent = %q, want generation %q", tool.ParentSpanID, gen.SpanID)
	}
	if approval.SpanID == "" || approval.ParentSpanID != tool.SpanID {
		t.Fatalf("approval parent = %q, want tool %q", approval.ParentSpanID, tool.SpanID)
	}
	if strings.Contains(first.raw, "sk-lf-secret1234567890") {
		t.Fatal("secret leaked into OTLP payload")
	}
}

func TestLangfuseSinkApprovalWithoutStep(t *testing.T) {
	srv, got := captureServer(t, http.StatusOK)
	cfg := config.TelemetryConfig{Enabled: true, Endpoint: srv.URL}
	sink, err := NewLangfuseSink(cfg, "run-approval", "th-1")
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 12, 27, 8, 0, 0, 0, time.UTC)
	ev := func(seq int, d time.Duration, kind schema.EventKind, data any) schema.Event {
		return schema.Event{
			RunID: "run-approval", AgentID: "main", Seq: int64(seq), Kind: kind,
			Time: base.Add(d), Data: schema.MarshalData(data),
		}
	}
	// daemon 真实事件顺序：tool.call 带 step，approval.decision 不带 step
	events := []schema.Event{
		ev(1, 0, schema.KindRunStarted, map[string]any{"task": "delete it"}),
		ev(2, 10*time.Millisecond, schema.KindLLMRequest, map[string]any{"step": 1, "model": "fake"}),
		ev(3, 20*time.Millisecond, schema.KindLLMResponse, map[string]any{"step": 1}),
		ev(4, 30*time.Millisecond, schema.KindToolCall, map[string]any{"step": 1, "tool": "delete", "arguments": map[string]any{"path": "a.txt"}}),
		ev(5, 40*time.Millisecond, schema.KindApprovalDecision, map[string]any{"tool": "delete", "allow": true, "decided_by": "human(remote)", "grant": "once"}),
		ev(6, 50*time.Millisecond, schema.KindToolResult, map[string]any{"step": 1, "tool": "delete", "content": "deleted"}),
		ev(7, 60*time.Millisecond, schema.KindRunFinished, map[string]any{"summary": "done", "steps": 1}),
	}
	for _, e := range events {
		if err := sink.Emit(e); err != nil {
			t.Fatal(err)
		}
	}
	if err := sink.Close(); err != nil {
		t.Fatal(err)
	}
	var tool, approval otlpSpan
	for _, sp := range flatten((*got)[0].body) {
		if attrValue(sp, "langfuse.observation.type") == "tool" {
			tool = sp
		}
		if strings.HasPrefix(sp.Name, "approval ") {
			approval = sp
		}
	}
	if tool.SpanID == "" || approval.SpanID == "" {
		t.Fatal("tool or approval span missing")
	}
	if approval.ParentSpanID != tool.SpanID {
		t.Fatalf("approval parent = %q, want tool %q", approval.ParentSpanID, tool.SpanID)
	}
}

func TestLangfuseSinkFailOpen(t *testing.T) {
	srv, _ := captureServer(t, http.StatusInternalServerError)
	cfg := config.TelemetryConfig{Enabled: true, Endpoint: srv.URL}
	sink, err := NewLangfuseSink(cfg, "run-fail", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range sampleEvents() {
		if err := sink.Emit(ev); err != nil {
			t.Fatalf("Emit must not fail: %v", err)
		}
	}
	if err := sink.Close(); err != nil {
		t.Fatalf("Close must not fail: %v", err)
	}
}

func TestLangfuseSinkDisabled(t *testing.T) {
	sink, err := NewLangfuseSink(config.TelemetryConfig{Enabled: false}, "run-x", "")
	if err != nil || sink != nil {
		t.Fatalf("disabled sink = (%v, %v), want (nil, nil)", sink, err)
	}
}

func TestLangfuseSinkSessionFallback(t *testing.T) {
	srv, got := captureServer(t, http.StatusOK)
	cfg := config.TelemetryConfig{Enabled: true, Endpoint: srv.URL}
	sink, err := NewLangfuseSink(cfg, "run-1", "th-1")
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range sampleEvents() {
		_ = sink.Emit(ev)
	}
	_ = sink.Close()
	for _, sp := range flatten((*got)[0].body) {
		if attrValue(sp, "langfuse.session.id") != "th-1" {
			t.Fatalf("session = %q, want th-1", attrValue(sp, "langfuse.session.id"))
		}
	}
}

func TestRedactTruncate(t *testing.T) {
	in := `{"api_key":"sk-lf-abcdefghijklmnop","auth":"Bearer abcdefghijklmnop","env":"TOKEN_HUB_APIKEY=abcdef123456"}`
	out := redactTruncate(in, 2048)
	for _, secret := range []string{"sk-lf-abcdefghijklmnop", "Bearer abcdefghijklmnop", "TOKEN_HUB_APIKEY=abcdef123456"} {
		if strings.Contains(out, secret) {
			t.Fatalf("secret %q not redacted: %s", secret, out)
		}
	}
	if got := redactTruncate(strings.Repeat("x", 100), 10); len([]rune(got)) != 11 {
		t.Fatalf("truncate rune len = %d, want 11", len([]rune(got)))
	}
}
