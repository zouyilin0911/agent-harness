package insight

import (
	"fmt"
	"sort"
	"time"

	"github.com/zouyilin0911/agent-harness/internal/schema"
)

// Price 是前端 PRICE 常量在 CLI 侧的等价表（¥ / 百万 token）。
// 与 client/web/src/main.ts 保持一致；daemon 只报 token，不嵌价格。
type Price struct {
	In    float64 `json:"in"`
	Cache float64 `json:"cache"`
	Out   float64 `json:"out"`
}

// DefaultPrices 对齐前端示意价。未知模型回退到 flash。
var DefaultPrices = map[string]Price{
	"deepseek-v4.1-flash": {In: 1.6, Cache: 0.16, Out: 4.0},
	"deepseek-v4.1-pro":   {In: 8, Cache: 0.8, Out: 16},
}

func priceFor(model string) Price {
	if p, ok := DefaultPrices[model]; ok {
		return p
	}
	return DefaultPrices["deepseek-v4.1-flash"]
}

// ModelUsage 对齐协议 usage.summary.by_model[]。
type ModelUsage struct {
	Model       string `json:"model"`
	TotalTokens int    `json:"total_tokens"`
	Calls       int    `json:"calls"`
}

// TrendBucket 对齐协议 usage.summary.trend[]。
type TrendBucket struct {
	Bucket       string `json:"bucket"`
	TotalTokens  int    `json:"total_tokens"`
	CachedTokens int    `json:"cached_tokens"`
}

// Summary 对齐协议 usage.summary（protocol-v1 §5.4）。
type Summary struct {
	Range        string        `json:"range"`
	Total        schema.Usage  `json:"total"`
	CacheHitRate float64       `json:"cache_hit_rate"`
	ByModel      []ModelUsage  `json:"by_model"`
	Trend        []TrendBucket `json:"trend"`
	EstimatedCNY float64       `json:"estimated_cny"`
	Calls        int           `json:"calls"`
}

// UsageSummary 从调用日志聚合用量。只统计 llm.response（usage 落在这类事件上），
// 按 run 关联模型；成本用本地价格表按模型加权估算。
func UsageSummary(calls []Call, rawRange string, now time.Time) Summary {
	r := parseRange(rawRange)
	models := responseModel(calls)
	s := Summary{Range: string(r), ByModel: []ModelUsage{}, Trend: []TrendBucket{}}
	byModel := make(map[string]*ModelUsage)
	trend := make(map[string]*TrendBucket)

	for _, c := range calls {
		if c.Kind != "llm.response" || c.Usage == nil || !r.within(c.Time, now) {
			continue
		}
		u := *c.Usage
		s.Total.Add(u)
		s.Calls++

		model := models[c.RunID]
		if model == "" {
			model = c.Model
		}
		if model == "" {
			model = "(unknown)"
		}
		mu := byModel[model]
		if mu == nil {
			mu = &ModelUsage{Model: model}
			byModel[model] = mu
		}
		mu.TotalTokens += u.TotalTokens
		mu.Calls++

		bucket := bucketKey(c.Time, r)
		tb := trend[bucket]
		if tb == nil {
			tb = &TrendBucket{Bucket: bucket}
			trend[bucket] = tb
		}
		tb.TotalTokens += u.TotalTokens
		tb.CachedTokens += u.CachedTokens
	}

	s.CacheHitRate = s.Total.CacheHitRate()
	for _, mu := range byModel {
		s.ByModel = append(s.ByModel, *mu)
	}
	sort.Slice(s.ByModel, func(i, j int) bool { return s.ByModel[i].TotalTokens > s.ByModel[j].TotalTokens })
	for _, tb := range trend {
		s.Trend = append(s.Trend, *tb)
	}
	sort.Slice(s.Trend, func(i, j int) bool { return s.Trend[i].Bucket < s.Trend[j].Bucket })

	// 成本：按每个模型的 token 占比把总量拆到各模型价，再套用公式。
	// 与前端 renderUsage 的算法一致，保证 CLI / Web 口径相同。
	if total := s.Total.TotalTokens; total > 0 {
		in, cache, out := 0.0, 0.0, 0.0
		for _, m := range s.ByModel {
			p := priceFor(m.Model)
			w := float64(m.TotalTokens) / float64(total)
			in += p.In * w
			cache += p.Cache * w
			out += p.Out * w
		}
		if len(s.ByModel) == 0 {
			p := priceFor("")
			in, cache, out = p.In, p.Cache, p.Out
		}
		uncached := float64(s.Total.UncachedPromptTokens())
		s.EstimatedCNY = (uncached*in + float64(s.Total.CachedTokens)*cache + float64(s.Total.CompletionTokens)*out) / 1e6
	}
	return s
}

// bucketKey 按窗口粒度生成时间桶：24h 按小时，其余按天。
func bucketKey(t time.Time, r Range) string {
	if r == Range24h {
		return t.UTC().Format("2006-01-02T15:00Z")
	}
	return t.UTC().Format("2006-01-02")
}

// FormatSummaryCNY 用固定人民币符号输出金额，避免格式化字符串散落各处。
func FormatSummaryCNY(v float64) string { return fmt.Sprintf("¥%.3f", v) }
