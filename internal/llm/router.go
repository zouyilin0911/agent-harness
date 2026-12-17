package llm

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/zouyilin0911/agent-harness/internal/logx"
)

// MaxFallbackPriceRatio 是切换到备选模型时允许的价格倍率上限。
// 超过即视为「向上跨档兜底」，拒绝切换，防止账单失控。
const MaxFallbackPriceRatio = 1.5

// routedModel 是候选池里的一个模型后端，附带元数据。
type routedModel struct {
	name         string
	model        string
	priority     int
	priceRatio   float64
	contextLimit int
	provider     *OpenAI
	breaker      *breakerState
}

// ModelRouter 按 priority 顺序在多个模型间做故障转移。
//
// 它实现 Provider 接口，对上层（sub.Run / loop.Engine）完全透明。
// 切换语义：错误分类为 ClassRetryable 时，依次尝试下一个优先级的模型；
// 其余错误（配额/鉴权/参数错/上下文超长）不切换，直接返回。
type ModelRouter struct {
	models   []*routedModel // 已按 priority 升序排序
	maxRatio float64

	// 打点回调：每次尝试结束都会调用（成功或失败），供上层记录
	// selected_model / fallback_reason / attempts。可为 nil。
	onAttempt func(Attempt)
}

// Attempt 是一次模型尝试的结果，用于打点。
type Attempt struct {
	Model          string
	ProviderName   string
	FallbackReason string // "primary" / "fallback" / 错误分类
	Attempts       int
	Err            error
}

// NewModelRouter 从候选模型列表构建路由。candidates 须已含 priority 字段。
// 价格倍率上限默认 MaxFallbackPriceRatio；传 0 使用默认值。
func NewModelRouter(candidates []RoutedCandidate, maxRatio float64) *ModelRouter {
	if maxRatio <= 0 {
		maxRatio = MaxFallbackPriceRatio
	}
	models := make([]*routedModel, 0, len(candidates))
	for _, c := range candidates {
		name := c.Name
		if name == "" {
			name = c.Model
		}
		models = append(models, &routedModel{
			name:         name,
			model:        c.Model,
			priority:     c.Priority,
			priceRatio:   c.PriceRatio,
			contextLimit: c.ContextLimit,
			provider:     c.Provider,
			breaker:      newBreaker(),
		})
	}
	sort.SliceStable(models, func(i, j int) bool { return models[i].priority < models[j].priority })
	return &ModelRouter{models: models, maxRatio: maxRatio}
}

// RoutedCandidate 是构建路由的输入：一个模型 + 其优先级与价格倍率。
type RoutedCandidate struct {
	Name         string
	Model        string
	Priority     int
	PriceRatio   float64
	ContextLimit int // 该模型的上下文窗口上限（token），0 = 未声明
	Provider     *OpenAI
}

// Name 实现 Provider。
func (*ModelRouter) Name() string { return "router" }

// ContextLimit 返回候选池里的最小上下文窗口（token）。
//
// 用途：loop 的压缩水位与硬边界应按「切换后实际可能用到的模型」的窗口来定，
// 而不是主模型的全局阈值。取最小值是最保守的做法——保证无论切到哪个候选
// 模型都塞得下。若所有候选都未声明（值为 0），返回 0 表示「未约束」，
// 调用方应回退到全局配置。
func (r *ModelRouter) ContextLimit() int {
	limit := 0
	for _, m := range r.models {
		if m.contextLimit <= 0 {
			continue
		}
		if limit == 0 || m.contextLimit < limit {
			limit = m.contextLimit
		}
	}
	return limit
}

// SetOnAttempt 设置打点回调（非并发安全，应在启动时调用一次）。
func (r *ModelRouter) SetOnAttempt(fn func(Attempt)) { r.onAttempt = fn }

// Chat 实现 Provider：按优先级依次尝试，可恢复错误切换到下一模型。
func (r *ModelRouter) Chat(ctx context.Context, req Request) (*Response, error) {
	if len(r.models) == 0 {
		return nil, errors.New("llm: router has no models")
	}
	attempts := 0
	attempted := false
	var lastErr error
	for _, m := range r.models {
		if !m.breaker.allow() {
			continue // 熔断打开，跳过
		}
		// 价格护栏：只对「实际切换到的」模型检查倍率，首个实际尝试的模型不限制。
		// 用 attempted 而非 attempts>0——后者在首个模型被熔断跳过时会漏检高价模型。
		if attempted && m.priceRatio > r.maxRatio {
			return nil, fmt.Errorf("llm: refusing to fallback to %s (price ratio %.2f exceeds %.2f)", m.name, m.priceRatio, r.maxRatio)
		}
		attempted = true
		attempts++
		resp, err := m.provider.Chat(ctx, req)
		if err == nil {
			m.breaker.onSuccess()
			r.emit(Attempt{Model: m.model, ProviderName: m.name, FallbackReason: "primary", Attempts: attempts})
			return resp, nil
		}
		if ctx.Err() != nil {
			// 用户取消：不再切换。
			r.emit(Attempt{Model: m.model, ProviderName: m.name, FallbackReason: "canceled", Attempts: attempts, Err: err})
			return nil, err
		}
		lastErr = err
		cls := Classify(err)
		if cls != ClassRetryable {
			// 不可恢复：不切换，直接失败；配额/鉴权是重要运营信号，显式告警。
			if cls == ClassQuota || cls == ClassAuth {
				logx.Warnf(ctx, "llm: model %s (%s) %s, not switching: %v", m.name, m.model, cls, err)
			}
			r.emit(Attempt{Model: m.model, ProviderName: m.name, FallbackReason: string(cls), Attempts: attempts, Err: err})
			return nil, err
		}
		m.breaker.onFailure()
		r.emit(Attempt{Model: m.model, ProviderName: m.name, FallbackReason: "fallback", Attempts: attempts, Err: err})
	}
	if lastErr != nil {
		// 保留最后一个模型的具体错误，便于线上定位（配额/鉴权/5xx 区分）。
		return nil, fmt.Errorf("llm: all models exhausted, last error: %w", lastErr)
	}
	return nil, errors.New("llm: all models exhausted (all breakers open)")
}

func (r *ModelRouter) emit(a Attempt) {
	if r.onAttempt != nil {
		r.onAttempt(a)
	}
}

// 确保 ModelRouter 实现 Provider。
var _ Provider = (*ModelRouter)(nil)
