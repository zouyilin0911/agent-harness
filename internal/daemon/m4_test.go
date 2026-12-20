package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/zouyilin0911/agent-harness/internal/insight"
	"github.com/zouyilin0911/agent-harness/internal/protocol"
)

// m4Fixture 写一份 calls.jsonl：一条 llm.request（带 model）+ 一条 llm.response（带 usage）
// + 一对 tool.call/tool.result，覆盖 usage 与 monitor 两条聚合路径。
func m4Fixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	logs := filepath.Join(dir, "logs")
	if err := os.MkdirAll(logs, 0o755); err != nil {
		t.Fatal(err)
	}
	lines := []string{
		`{"time":"2026-12-19T10:00:00Z","run_id":"r1","kind":"llm.request","model":"deepseek-v4.1-pro"}`,
		`{"time":"2026-12-19T10:00:01Z","run_id":"r1","kind":"llm.response","usage":{"prompt_tokens":1000,"completion_tokens":200,"total_tokens":1200,"cached_tokens":400}}`,
		`{"time":"2026-12-19T10:00:02Z","run_id":"r1","kind":"tool.call","tool":"list_dir","step":1}`,
		`{"time":"2026-12-19T10:00:03Z","run_id":"r1","kind":"tool.result","tool":"list_dir","step":1}`,
		`{"time":"2026-12-19T10:00:04Z","run_id":"r1","kind":"approval.decision","tool":"delete","category":"file","allow":true,"decided_by":"user","grant":"once"}`,
		`{"time":"2026-12-19T10:00:05Z","run_id":"r1","kind":"run.error","reason":"boom"}`,
	}
	data := ""
	for _, l := range lines {
		data += l + "\n"
	}
	if err := os.WriteFile(filepath.Join(logs, "calls.jsonl"), []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func m4Server(t *testing.T) *Server {
	t.Helper()
	dir := m4Fixture(t)
	caps := protocol.CapabilitySet{Usage: true, Monitor: true, Config: true}
	s := NewServer(Config{ServerName: "harnessd", Version: "0.1"}, caps, nil)
	view := insight.ConfigView{DefaultModel: "deepseek-v4.1-pro", Models: []insight.ModelView{}}
	s.SetInsightSource(dir, "local", &view)
	// 握手解锁方法。
	if resp := s.handleRequest("c1", &protocol.Request{
		JSONRPC: "2.0", ID: protocol.NewID(0), Method: protocol.MethodInitialize,
		Params: json.RawMessage(`{"protocol_version":1}`),
	}); resp.Error != nil {
		t.Fatalf("init error: %+v", resp.Error)
	}
	return s
}

func TestM4UsageSummary(t *testing.T) {
	s := m4Server(t)
	resp := s.handleRequest("c1", &protocol.Request{
		JSONRPC: "2.0", ID: protocol.NewID(1), Method: protocol.MethodUsageSummary,
		Params: json.RawMessage(`{"range":"all"}`),
	})
	if resp.Error != nil {
		t.Fatalf("usage.summary error: %+v", resp.Error)
	}
	var sum insight.Summary
	if err := json.Unmarshal(resp.Result, &sum); err != nil {
		t.Fatal(err)
	}
	if sum.Total.TotalTokens != 1200 || sum.Total.CachedTokens != 400 {
		t.Fatalf("total = %+v, want 1200/400", sum.Total)
	}
	if sum.Calls != 1 {
		t.Fatalf("calls = %d, want 1", sum.Calls)
	}
	if len(sum.ByModel) != 1 || sum.ByModel[0].Model != "deepseek-v4.1-pro" {
		t.Fatalf("by_model = %+v", sum.ByModel)
	}
	if len(sum.Trend) != 1 {
		t.Fatalf("trend = %+v", sum.Trend)
	}
	// cache_hit_rate = cached/prompt = 400/1000 = 0.4
	if sum.CacheHitRate < 0.39 || sum.CacheHitRate > 0.41 {
		t.Fatalf("cache_hit_rate = %f, want ~0.4", sum.CacheHitRate)
	}
}

func TestM4MonitorSnapshot(t *testing.T) {
	s := m4Server(t)
	resp := s.handleRequest("c1", &protocol.Request{
		JSONRPC: "2.0", ID: protocol.NewID(2), Method: protocol.MethodMonitorSnapshot,
	})
	if resp.Error != nil {
		t.Fatalf("monitor.snapshot error: %+v", resp.Error)
	}
	// 直接解到前端形状：system 必须是对象，含 backend/uptime_s。
	var view struct {
		ThreadsActive     int                `json:"threads_active"`
		BackgroundRunning int                `json:"background_running"`
		Tools             []insight.ToolStat `json:"tools"`
		System            map[string]any     `json:"system"`
	}
	if err := json.Unmarshal(resp.Result, &view); err != nil {
		t.Fatal(err)
	}
	if view.System["backend"] != "local" {
		t.Fatalf("system.backend = %v, want local", view.System["backend"])
	}
	if _, ok := view.System["uptime_s"]; !ok {
		t.Fatalf("system missing uptime_s: %+v", view.System)
	}
	if len(view.Tools) != 1 || view.Tools[0].Name != "list_dir" || view.Tools[0].Calls != 1 {
		t.Fatalf("tools = %+v", view.Tools)
	}
	if view.BackgroundRunning != 0 {
		t.Fatalf("background_running = %d, want 0", view.BackgroundRunning)
	}
}

func TestM4AuditList(t *testing.T) {
	s := m4Server(t)
	resp := s.handleRequest("c1", &protocol.Request{
		JSONRPC: "2.0", ID: protocol.NewID(4), Method: protocol.MethodAuditList,
		Params: json.RawMessage(`{"limit":10}`),
	})
	if resp.Error != nil {
		t.Fatalf("audit.list error: %+v", resp.Error)
	}
	var entries []auditView
	if err := json.Unmarshal(resp.Result, &entries); err != nil {
		t.Fatal(err)
	}
	// 3 条审计：approval.decision / tool.call / run.error（tool.result 不是审计事件）。
	if len(entries) != 3 {
		t.Fatalf("entries = %d, want 3: %+v", len(entries), entries)
	}
	// 倒序：最新 run.error 在前。
	if entries[0].Kind != "run.error" {
		t.Fatalf("newest kind = %q, want run.error", entries[0].Kind)
	}
	for _, e := range entries {
		if e.ID == "" {
			t.Fatalf("entry missing id: %+v", e)
		}
	}
	// kind 过滤。
	resp2 := s.handleRequest("c1", &protocol.Request{
		JSONRPC: "2.0", ID: protocol.NewID(5), Method: protocol.MethodAuditList,
		Params: json.RawMessage(`{"kind":"tool.call","limit":10}`),
	})
	var filtered []auditView
	if err := json.Unmarshal(resp2.Result, &filtered); err != nil {
		t.Fatal(err)
	}
	if len(filtered) != 1 || filtered[0].Kind != "tool.call" {
		t.Fatalf("filtered = %+v", filtered)
	}
}

func TestM4ConfigGetUsesInjectedView(t *testing.T) {
	s := m4Server(t)
	resp := s.handleRequest("c1", &protocol.Request{
		JSONRPC: "2.0", ID: protocol.NewID(3), Method: protocol.MethodConfigGet,
	})
	if resp.Error != nil {
		t.Fatalf("config.get error: %+v", resp.Error)
	}
	var view insight.ConfigView
	if err := json.Unmarshal(resp.Result, &view); err != nil {
		t.Fatal(err)
	}
	if view.DefaultModel != "deepseek-v4.1-pro" {
		t.Fatalf("default_model = %q, want injected value", view.DefaultModel)
	}
}
