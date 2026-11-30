package eval

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strings"
)

// Tolerance 是允许的漂移。零值即"完全一致"，但 token 与缓存率天然有抖动，
// 所以默认给一点余量（见 DefaultTolerance）。
type Tolerance struct {
	// Steps 允许的步数差（绝对值）。
	Steps int `json:"steps"`
	// TokensPercent 允许的总 token 增长百分比（0 表示只许持平或下降）。
	TokensPercent float64 `json:"tokens_percent"`
	// CacheHitDrop 允许的缓存命中率下降（百分点）。
	CacheHitDrop float64 `json:"cache_hit_drop"`
	// ExtraErrors 允许新增的 run 级错误条数。
	ExtraErrors int `json:"extra_errors"`
	// AllowToolSequenceChange 为 false（默认）时要求工具调用序列完全一致。
	AllowToolSequenceChange bool `json:"allow_tool_sequence_change"`
}

// DefaultTolerance 是重放对比的保守默认：步数与工具序列必须一致，
// token 允许 +10%（编码/裁剪的小改动），缓存命中率允许掉 5 个百分点。
func DefaultTolerance() Tolerance {
	return Tolerance{Steps: 0, TokensPercent: 10, CacheHitDrop: 5}
}

// Diff 是一项比对结果。
type Diff struct {
	Field string
	Want  string
	Got   string
	OK    bool
	Note  string
}

// Compare 对比金标准与重放结果。
func Compare(golden, got Trace, tol Tolerance) []Diff {
	diffs := []Diff{
		compareSteps(golden, got, tol),
		compareFinish(golden, got),
		compareTools(golden, got, tol),
		compareTokens(golden, got, tol),
		compareCache(golden, got, tol),
		compareErrors(golden, got, tol),
		compareCompaction(golden, got),
	}
	return diffs
}

// Failed 返回所有不通过的项。
func Failed(diffs []Diff) []Diff {
	var out []Diff
	for _, d := range diffs {
		if !d.OK {
			out = append(out, d)
		}
	}
	return out
}

func compareSteps(golden, got Trace, tol Tolerance) Diff {
	diff := Diff{Field: "steps", Want: fmt.Sprintf("%d", golden.Steps), Got: fmt.Sprintf("%d", got.Steps)}
	delta := got.Steps - golden.Steps
	if delta < 0 {
		delta = -delta
	}
	diff.OK = delta <= tol.Steps
	if !diff.OK {
		diff.Note = fmt.Sprintf("differs by %d (tolerance %d)", delta, tol.Steps)
	}
	return diff
}

func compareFinish(golden, got Trace) Diff {
	diff := Diff{Field: "finish_reason", Want: golden.FinishReason, Got: got.FinishReason}
	diff.OK = golden.FinishReason == got.FinishReason
	return diff
}

func compareTools(golden, got Trace, tol Tolerance) Diff {
	want := golden.ToolNames()
	have := got.ToolNames()
	diff := Diff{Field: "tools", Want: compactList(want), Got: compactList(have)}
	if tol.AllowToolSequenceChange {
		diff.OK = true
		diff.Note = "sequence changes allowed"
		return diff
	}
	if len(want) != len(have) {
		diff.Note = fmt.Sprintf("%d calls vs %d", len(have), len(want))
		return diff
	}
	for i := range want {
		if want[i] != have[i] {
			diff.Note = fmt.Sprintf("call %d: %s -> %s", i+1, want[i], have[i])
			return diff
		}
		if !sameArguments(golden.Tools[i].Arguments, got.Tools[i].Arguments) {
			diff.Note = fmt.Sprintf("call %d (%s): arguments changed", i+1, want[i])
			return diff
		}
	}
	diff.OK = true
	return diff
}

func compareTokens(golden, got Trace, tol Tolerance) Diff {
	limit := float64(golden.Usage.TotalTokens) * (1 + tol.TokensPercent/100)
	if golden.Usage.TotalTokens == 0 {
		limit = 0
	}
	diff := Diff{
		Field: "total_tokens",
		Want:  fmt.Sprintf("%d", golden.Usage.TotalTokens),
		Got:   fmt.Sprintf("%d", got.Usage.TotalTokens),
	}
	diff.OK = float64(got.Usage.TotalTokens) <= limit || diff.Got == diff.Want
	if !diff.OK {
		diff.Note = fmt.Sprintf("grew %.0f%% (tolerance %.0f%%)", growth(golden.Usage.TotalTokens, got.Usage.TotalTokens), tol.TokensPercent)
	}
	return diff
}

func compareCache(golden, got Trace, tol Tolerance) Diff {
	want := golden.Usage.CacheHitRate() * 100
	have := got.Usage.CacheHitRate() * 100
	diff := Diff{Field: "cache_hit%", Want: fmt.Sprintf("%.1f", want), Got: fmt.Sprintf("%.1f", have)}
	diff.OK = have >= want-tol.CacheHitDrop
	if !diff.OK {
		diff.Note = fmt.Sprintf("dropped %.1f points (tolerance %.1f)", want-have, tol.CacheHitDrop)
	}
	return diff
}

func compareErrors(golden, got Trace, tol Tolerance) Diff {
	diff := Diff{
		Field: "errors",
		Want:  fmt.Sprintf("%d", len(golden.Errors)),
		Got:   fmt.Sprintf("%d", len(got.Errors)),
	}
	diff.OK = len(got.Errors) <= len(golden.Errors)+tol.ExtraErrors
	if !diff.OK && len(got.Errors) > 0 {
		diff.Note = strings.Join(got.Errors, "; ")
	}
	return diff
}

func compareCompaction(golden, got Trace) Diff {
	diff := Diff{Field: "compacted", Want: fmt.Sprintf("%t", golden.Compacted), Got: fmt.Sprintf("%t", got.Compacted)}
	diff.OK = golden.Compacted == got.Compacted
	return diff
}

func sameArguments(a, b json.RawMessage) bool {
	if len(a) == 0 && len(b) == 0 {
		return true
	}
	return bytes.Equal(canonicalJSON(a), canonicalJSON(b))
}

func growth(before, after int) float64 {
	if before <= 0 {
		return math.Inf(1)
	}
	return (float64(after)/float64(before) - 1) * 100
}

func compactList(names []string) string {
	const max = 8
	if len(names) <= max {
		return strings.Join(names, "→")
	}
	return strings.Join(names[:max], "→") + fmt.Sprintf("→…(%d)", len(names))
}
