package eval

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/zouyilin0911/agent-harness/internal/schema"
)

func baseTrace() Trace {
	return Trace{
		Steps:        3,
		Tools:        []ToolStep{{Step: 1, Name: "read", Arguments: json.RawMessage(`{"path":"a"}`)}},
		Usage:        schema.Usage{PromptTokens: 1000, CompletionTokens: 100, TotalTokens: 1100, CachedTokens: 900},
		FinishReason: "finished",
	}
}

func diffByField(diffs []Diff, field string) Diff {
	for _, d := range diffs {
		if d.Field == field {
			return d
		}
	}
	return Diff{}
}

func TestCompareIdenticalPasses(t *testing.T) {
	golden := baseTrace()
	diffs := Compare(golden, golden, DefaultTolerance())
	if failed := Failed(diffs); len(failed) != 0 {
		t.Fatalf("identical traces should pass, failed = %+v", failed)
	}
}

func TestCompareDetectsStepGrowth(t *testing.T) {
	golden := baseTrace()
	got := baseTrace()
	got.Steps = 5
	diffs := Compare(golden, got, DefaultTolerance())
	d := diffByField(diffs, "steps")
	if d.OK {
		t.Fatalf("step growth should fail: %+v", d)
	}
	if !strings.Contains(d.Note, "differs by 2") {
		t.Fatalf("note = %q", d.Note)
	}
}

func TestCompareAllowsStepWithinTolerance(t *testing.T) {
	golden := baseTrace()
	got := baseTrace()
	got.Steps = 4
	tol := DefaultTolerance()
	tol.Steps = 1
	if d := diffByField(Compare(golden, got, tol), "steps"); !d.OK {
		t.Fatalf("steps within tolerance should pass: %+v", d)
	}
}

func TestCompareToolSequence(t *testing.T) {
	golden := baseTrace()
	got := baseTrace()
	got.Tools = append(got.Tools, ToolStep{Step: 2, Name: "write", Arguments: json.RawMessage(`{"path":"b"}`)})
	d := diffByField(Compare(golden, got, DefaultTolerance()), "tools")
	if d.OK || !strings.Contains(d.Note, "2 calls vs 1") {
		t.Fatalf("tool count change should fail: %+v", d)
	}

	// 参数变化同样要抓出来（同一串调用但写错了内容）。
	got = baseTrace()
	got.Tools[0].Arguments = json.RawMessage(`{"path":"other"}`)
	d = diffByField(Compare(golden, got, DefaultTolerance()), "tools")
	if d.OK || !strings.Contains(d.Note, "arguments changed") {
		t.Fatalf("argument change should fail: %+v", d)
	}

	// 显式允许时才放过序列变化。
	tol := DefaultTolerance()
	tol.AllowToolSequenceChange = true
	if d := diffByField(Compare(golden, got, tol), "tools"); !d.OK {
		t.Fatalf("sequence change should be allowed: %+v", d)
	}
}

func TestCompareTokensAndCache(t *testing.T) {
	golden := baseTrace()

	got := baseTrace()
	got.Usage.TotalTokens = 1200 // +9%
	if d := diffByField(Compare(golden, got, DefaultTolerance()), "total_tokens"); !d.OK {
		t.Fatalf("+9%% should be within 10%% tolerance: %+v", d)
	}

	got.Usage.TotalTokens = 1400 // +27%
	d := diffByField(Compare(golden, got, DefaultTolerance()), "total_tokens")
	if d.OK || !strings.Contains(d.Note, "grew") {
		t.Fatalf("+27%% should fail: %+v", d)
	}

	// 缓存命中率 90% -> 80%，掉 10 个百分点，超过 5 的容差。
	got = baseTrace()
	got.Usage.CachedTokens = 800
	d = diffByField(Compare(golden, got, DefaultTolerance()), "cache_hit%")
	if d.OK || !strings.Contains(d.Note, "dropped") {
		t.Fatalf("cache drop should fail: %+v", d)
	}
}

func TestCompareErrorsAndFinish(t *testing.T) {
	golden := baseTrace()

	got := baseTrace()
	got.Errors = []string{"run error: context limit exceeded"}
	diffs := Compare(golden, got, DefaultTolerance())
	if d := diffByField(diffs, "errors"); d.OK {
		t.Fatalf("new error should fail: %+v", d)
	}

	got = baseTrace()
	got.FinishReason = "max steps"
	if d := diffByField(Compare(golden, got, DefaultTolerance()), "finish_reason"); d.OK {
		t.Fatalf("finish reason change should fail: %+v", d)
	}

	got = baseTrace()
	got.Compacted = true
	if d := diffByField(Compare(golden, got, DefaultTolerance()), "compacted"); d.OK {
		t.Fatalf("compaction change should fail: %+v", d)
	}
}

// context_tokens 默认只观测不判定；显式设了容差才当回归拦。
func TestContextTokensIsInformationalByDefault(t *testing.T) {
	golden := baseTrace()
	golden.ContextTokens = 100
	got := baseTrace()
	got.ContextTokens = 200

	if d := diffByField(Compare(golden, got, DefaultTolerance()), "context_tokens"); !d.OK {
		t.Fatalf("context should be informational by default: %+v", d)
	} else if !strings.Contains(d.Note, "informational") {
		t.Fatalf("note = %q", d.Note)
	}

	tol := DefaultTolerance()
	tol.ContextPercent = 20
	d := diffByField(Compare(golden, got, tol), "context_tokens")
	if d.OK || !strings.Contains(d.Note, "grew") {
		t.Fatalf("opt-in gating should fail on +100%%: %+v", d)
	}

	// 旧金标准没有该字段时不算回归。
	old := baseTrace()
	d = diffByField(Compare(old, got, tol), "context_tokens")
	if !d.OK || !strings.Contains(d.Note, "not recorded") {
		t.Fatalf("missing baseline must be skipped: %+v", d)
	}
}
