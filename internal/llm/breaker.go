package llm

import (
	"sync"
	"time"
)

// breakerState 是单个模型的进程内熔断器。
//
// 触发：滑动窗口（默认 60s）内失败率 > 50%，且样本数达到最小值。
// 冷却：阶梯式 10s → 30s → 60s → 120s → 300s，封顶。
// 恢复：冷却结束后进入半开，放少量探测流量，连续 2 次成功转关闭。
type breakerState struct {
	mu sync.Mutex

	failures  int // 当前窗口失败数
	requests  int // 当前窗口请求数
	windowDur time.Duration
	windowAt  time.Time

	open     bool
	openedAt time.Time
	// halfOpenSuccesses 半开态下的连续成功次数，达到 halfOpenThreshold 才关闭。
	halfOpenSuccesses int

	cooldowns []time.Duration
	cooldown  int // 当前冷却档位

	minSamples        int
	halfOpenThreshold int
}

// newBreaker 创建默认参数的熔断器。
func newBreaker() *breakerState {
	return &breakerState{
		windowDur:         60 * time.Second,
		cooldowns:         []time.Duration{10 * time.Second, 30 * time.Second, 60 * time.Second, 120 * time.Second, 300 * time.Second},
		minSamples:        5,
		halfOpenThreshold: 2,
	}
}

// allow 报告当前是否允许请求通过（关闭态或半开态放行，打开态拒绝）。
func (b *breakerState) allow() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.open {
		return true
	}
	// 冷却结束 → 进入半开，放行探测流量。
	if time.Since(b.openedAt) >= b.currentCooldown() {
		return true
	}
	return false
}

// onSuccess 记录一次成功；半开态连续成功达到阈值会关闭熔断。
func (b *breakerState) onSuccess() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.rollWindowLocked()
	if b.open {
		b.halfOpenSuccesses++
		if b.halfOpenSuccesses >= b.halfOpenThreshold {
			b.failures = 0
			b.requests = 0
			b.open = false
			b.cooldown = 0
			b.halfOpenSuccesses = 0
		}
		return
	}
	// 关闭态的成功必须计入分母，否则失败率恒为 100%，
	// 「95 次成功 + 5 次失败」也会被误判为故障而熔断。
	b.requests++
}

// onFailure 记录一次失败；失败率超阈值会打开熔断。
func (b *breakerState) onFailure() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.rollWindowLocked()
	if b.open {
		// 半开态探测失败：重置成功计数，重新开始冷却。
		b.halfOpenSuccesses = 0
		b.openedAt = time.Now()
		if b.cooldown < len(b.cooldowns)-1 {
			b.cooldown++
		}
		return
	}
	b.failures++
	b.requests++
	if b.requests >= b.minSamples && float64(b.failures)/float64(b.requests) > 0.5 {
		b.open = true
		b.openedAt = time.Now()
		b.halfOpenSuccesses = 0
		if b.cooldown < len(b.cooldowns)-1 {
			b.cooldown++
		}
	}
}

func (b *breakerState) currentCooldown() time.Duration {
	if b.cooldown >= len(b.cooldowns) {
		return b.cooldowns[len(b.cooldowns)-1]
	}
	return b.cooldowns[b.cooldown]
}

// rollWindowLocked 窗口过期则清零计数（调用方需持锁）。
func (b *breakerState) rollWindowLocked() {
	if b.windowAt.IsZero() {
		b.windowAt = time.Now()
		return
	}
	if time.Since(b.windowAt) >= b.windowDur {
		b.failures = 0
		b.requests = 0
		b.windowAt = time.Now()
	}
}
