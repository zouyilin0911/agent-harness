package schema

import "testing"

func TestUsageCacheHitRate(t *testing.T) {
	cases := []struct {
		name string
		u    Usage
		want float64
	}{
		{"no prompt tokens", Usage{}, 0},
		{"no cached tokens", Usage{PromptTokens: 1000}, 0},
		{"half cached", Usage{PromptTokens: 1000, CachedTokens: 500}, 0.5},
		{"all cached", Usage{PromptTokens: 1000, CachedTokens: 1000}, 1},
		{"cached exceeds prompt (dirty provider data)", Usage{PromptTokens: 100, CachedTokens: 300}, 1},
		{"negative cached", Usage{PromptTokens: 100, CachedTokens: -5}, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.u.CacheHitRate(); got != tc.want {
				t.Fatalf("CacheHitRate() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestUsageUncachedPromptTokens(t *testing.T) {
	u := Usage{PromptTokens: 1000, CachedTokens: 800}
	if got := u.UncachedPromptTokens(); got != 200 {
		t.Fatalf("UncachedPromptTokens() = %d, want 200", got)
	}
	// 脏数据不应算出负数。
	u = Usage{PromptTokens: 100, CachedTokens: 300}
	if got := u.UncachedPromptTokens(); got != 0 {
		t.Fatalf("UncachedPromptTokens() = %d, want 0", got)
	}
}

func TestUsageAddAccumulatesCacheFields(t *testing.T) {
	total := Usage{}
	for _, step := range []Usage{
		{PromptTokens: 1000, CompletionTokens: 100, TotalTokens: 1100},
		{PromptTokens: 1200, CompletionTokens: 120, TotalTokens: 1320, CachedTokens: 1000},
		{PromptTokens: 1400, CompletionTokens: 140, TotalTokens: 1540, CachedTokens: 1100},
	} {
		total.Add(step)
	}
	if total.PromptTokens != 3600 || total.CachedTokens != 2100 {
		t.Fatalf("accumulated = %+v", total)
	}
	// 2100 / 3600 ≈ 58.3%
	if got := total.CacheHitRate(); got < 0.583 || got > 0.584 {
		t.Fatalf("CacheHitRate() = %v, want ~0.583", got)
	}
}
