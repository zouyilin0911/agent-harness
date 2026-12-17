package llm

import (
	"testing"
	"time"
)

// 熔断器在失败率超过阈值且样本足够后打开。
func TestBreakerOpensAfterFailures(t *testing.T) {
	b := newBreaker()
	for i := 0; i < 5; i++ {
		b.onFailure()
	}
	if !b.open {
		t.Fatal("breaker should open after 5 consecutive failures")
	}
	if b.allow() {
		t.Fatal("breaker should reject while open (before cooldown)")
	}
}

// 冷却结束后进入半开，连续成功后关闭。
func TestBreakerRecoversAfterCooldown(t *testing.T) {
	b := newBreaker()
	for i := 0; i < 5; i++ {
		b.onFailure()
	}
	if !b.open {
		t.Fatal("breaker should be open")
	}
	// 手动推进冷却时间，模拟冷却结束进入半开。
	b.mu.Lock()
	b.cooldown = 0
	b.openedAt = time.Now().Add(-20 * time.Second) // 超过第一档 10s 冷却
	b.mu.Unlock()
	if !b.allow() {
		t.Fatal("breaker should allow probing after cooldown")
	}
	// 连续成功关闭。
	b.onSuccess()
	b.onSuccess()
	if b.open {
		t.Fatal("breaker should close after 2 consecutive successes")
	}
}

// 单个失败不会立即打开（样本不足）。
func TestBreakerNeedsMinSamples(t *testing.T) {
	b := newBreaker()
	b.onFailure()
	b.onSuccess()
	if b.open {
		t.Fatal("breaker should not open on a single failure")
	}
}

// 低失败率下不应熔断：成功必须计入失败率的分母。
// 回归测试：此前 onSuccess 不计 requests，95 成功 + 5 失败仍会被判 100% 失败率。
func TestBreakerDoesNotOpenOnLowFailureRate(t *testing.T) {
	b := newBreaker()
	for i := 0; i < 95; i++ {
		b.onSuccess()
	}
	for i := 0; i < 5; i++ {
		b.onFailure()
	}
	if b.open {
		t.Fatal("breaker must not open at 5% failure rate")
	}
}

// 半开态下探测失败会重置成功计数并重新进入冷却。
func TestBreakerHalfOpenFailureRetries(t *testing.T) {
	b := newBreaker()
	for i := 0; i < 5; i++ {
		b.onFailure()
	}
	// 推进到半开。
	b.mu.Lock()
	b.cooldown = 0
	b.openedAt = time.Now().Add(-20 * time.Second)
	b.mu.Unlock()
	b.onSuccess() // 半开第 1 次成功
	if b.halfOpenSuccesses != 1 {
		t.Fatalf("halfOpenSuccesses = %d, want 1", b.halfOpenSuccesses)
	}
	b.onFailure() // 半开探测失败 → 重置并重新冷却
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.halfOpenSuccesses != 0 {
		t.Fatalf("halfOpenSuccesses = %d, want 0 after failure", b.halfOpenSuccesses)
	}
	if !b.open {
		t.Fatal("breaker should stay open after half-open failure")
	}
}
