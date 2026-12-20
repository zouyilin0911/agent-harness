package insight

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zouyilin0911/agent-harness/internal/config"
	"github.com/zouyilin0911/agent-harness/internal/schema"
)

func sampleCalls(now time.Time) []Call {
	allow := true
	deny := false
	return []Call{
		{Time: now.Add(-2 * time.Hour), RunID: "r1", Kind: "llm.request", Model: "deepseek-v4.1-flash"},
		{Time: now.Add(-2*time.Hour + time.Second), RunID: "r1", Kind: "llm.response", Usage: &schema.Usage{PromptTokens: 1000, CompletionTokens: 100, TotalTokens: 1100, CachedTokens: 400}},
		{Time: now.Add(-1 * time.Hour), RunID: "r2", Kind: "llm.request", Model: "deepseek-v4.1-pro"},
		{Time: now.Add(-1*time.Hour + time.Second), RunID: "r2", Kind: "llm.response", Usage: &schema.Usage{PromptTokens: 2000, CompletionTokens: 200, TotalTokens: 2200, CachedTokens: 0}},
		{Time: now.Add(-30 * time.Minute), RunID: "r1", Kind: "tool.call", Tool: "delete", Step: 2},
		{Time: now.Add(-30*time.Minute + 20*time.Millisecond), RunID: "r1", Kind: "tool.result", Tool: "delete", Step: 2, IsError: true},
		{Time: now.Add(-10 * time.Minute), RunID: "r1", Kind: "approval.decision", Tool: "delete", Category: "delete", Level: "medium", Allow: &deny, DecidedBy: "human(remote)"},
		{Time: now.Add(-9 * time.Minute), RunID: "r2", Kind: "approval.decision", Tool: "write", Category: "write", Allow: &allow, Grant: "session"},
		{Time: now.Add(-9*time.Minute - 5*time.Second), RunID: "r2", Kind: "tool.call", Tool: "write", Step: 1},
		// 窗口外的老数据，应被 24h 过滤但 all 保留。
		{Time: now.Add(-48 * time.Hour), RunID: "r0", Kind: "llm.response", Usage: &schema.Usage{TotalTokens: 9999}},
	}
}

func TestUsageSummary(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	calls := sampleCalls(now)

	s24 := UsageSummary(calls, "24h", now)
	if s24.Calls != 2 {
		t.Fatalf("24h calls = %d, want 2", s24.Calls)
	}
	if s24.Total.TotalTokens != 3300 {
		t.Fatalf("24h total tokens = %d, want 3300", s24.Total.TotalTokens)
	}
	if s24.Total.CachedTokens != 400 {
		t.Fatalf("24h cached tokens = %d, want 400", s24.Total.CachedTokens)
	}
	wantRate := 400.0 / 3000.0
	if math.Abs(s24.CacheHitRate-wantRate) > 1e-9 {
		t.Fatalf("cache hit rate = %f, want %f", s24.CacheHitRate, wantRate)
	}
	if len(s24.ByModel) != 2 {
		t.Fatalf("by_model = %d, want 2", len(s24.ByModel))
	}
	// 按 token 降序：pro(2200) 在 flash(1100) 前。
	if s24.ByModel[0].Model != "deepseek-v4.1-pro" {
		t.Fatalf("top model = %s, want pro", s24.ByModel[0].Model)
	}

	sAll := UsageSummary(calls, "all", now)
	if sAll.Calls != 3 || sAll.Total.TotalTokens != 13299 {
		t.Fatalf("all calls/tokens = %d/%d, want 3/13299", sAll.Calls, sAll.Total.TotalTokens)
	}
	if sAll.EstimatedCNY <= 0 {
		t.Fatalf("estimated cost should be positive, got %f", sAll.EstimatedCNY)
	}
}

func TestMonitorSnapshot(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	calls := sampleCalls(now)
	s := MonitorSnapshot(calls, now, "local", "/data")

	// 最近 10 分钟内 r1(-9m) 与 r2(-9m) 都活跃。
	if s.ThreadsActive != 2 {
		t.Fatalf("threads_active = %d, want 2", s.ThreadsActive)
	}
	if s.BackgroundRunning != 0 {
		t.Fatalf("background_running = %d, want 0", s.BackgroundRunning)
	}
	if len(s.Tools) != 2 {
		t.Fatalf("tools = %d, want 2", len(s.Tools))
	}
	// 工具按名字排序：delete 在前。
	d := s.Tools[0]
	if d.Name != "delete" || d.Calls != 1 || d.Errors != 1 {
		t.Fatalf("delete stat = %+v, want calls=1 errors=1", d)
	}
	if d.AvgMS <= 0 {
		t.Fatalf("delete avg_ms = %d, want > 0", d.AvgMS)
	}
}

func TestAuditList(t *testing.T) {
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	calls := sampleCalls(now)

	all := AuditList(calls, "", 0)
	// 2 条 approval.decision + 2 条 tool.call = 4。
	if len(all) != 4 {
		t.Fatalf("audit entries = %d, want 4", len(all))
	}
	// 倒序：最新的是 r2 的 allow 审批（-9m）。
	if all[0].Kind != "approval.decision" || all[0].Allow == nil || !*all[0].Allow {
		t.Fatalf("first entry should be the newest allow approval, got %+v", all[0])
	}
	// kind 过滤只留审批。
	approvals := AuditList(calls, "approval.decision", 0)
	if len(approvals) != 2 {
		t.Fatalf("approval entries = %d, want 2", len(approvals))
	}
	// limit 截断。
	if got := AuditList(calls, "", 1); len(got) != 1 {
		t.Fatalf("limit=1 entries = %d, want 1", len(got))
	}
}

func TestLoadCallsSkipsBadLines(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "calls.jsonl")
	content := `{"time":"2026-12-18T10:00:00Z","run_id":"r1","kind":"llm.response","usage":{"total_tokens":10}}
{bad json line}
{"time":"2026-12-18T11:00:00Z","run_id":"r2","kind":"tool.call","tool":"read"}
`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	calls, err := LoadCalls(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 {
		t.Fatalf("loaded %d calls, want 2 (bad line skipped)", len(calls))
	}
	if !calls[0].Time.Before(calls[1].Time) {
		t.Fatal("calls should be sorted by time")
	}
}

func TestLoadCallsMissingFile(t *testing.T) {
	calls, err := LoadCalls(filepath.Join(t.TempDir(), "nope.jsonl"))
	if err != nil {
		t.Fatalf("missing file should be empty, got err: %v", err)
	}
	if len(calls) != 0 {
		t.Fatalf("missing file should return empty slice, got %d", len(calls))
	}
}

func TestConfigSnapshotMasksKey(t *testing.T) {
	cfg := config.Default()
	cfg.LLM.APIKey = "sk-super-secret-4f2a"
	v := ConfigSnapshot(cfg)
	if v.Credentials.MaskedTail != "…4f2a" {
		t.Fatalf("masked tail = %q, want …4f2a", v.Credentials.MaskedTail)
	}
	if !v.Credentials.Configured {
		t.Fatal("configured should be true")
	}
	// 明文不得出现在任何字段里。
	blob, _ := json.Marshal(v)
	if strings.Contains(string(blob), "sk-super-secret") {
		t.Fatal("plaintext key leaked into ConfigView")
	}
}
