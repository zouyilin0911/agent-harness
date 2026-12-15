package llm

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zouyilin0911/agent-harness/internal/schema"
)

// okServer 返回一个总是成功的 OpenAI 兼容 mock。
func okServer(t *testing.T, label string) (*httptest.Server, *int32) {
	t.Helper()
	var calls int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"` + label + `"}}],"usage":{"prompt_tokens":10,"completion_tokens":2,"total_tokens":12}}`))
	}))
	return server, &calls
}

// failServer 返回一个总是返回 503 的 mock（可恢复错误）。
func failServer(t *testing.T) (*httptest.Server, *int32) {
	t.Helper()
	var calls int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":{"message":"down"}}`))
	}))
	return server, &calls
}

func simpleReq() Request {
	return Request{Messages: []schema.Message{{Role: schema.RoleUser, Content: "hi"}}}
}

// 主模型正常时，直接命中，不切换到备用。
func TestModelRouterPrimarySucceeds(t *testing.T) {
	primary, pCalls := okServer(t, "primary")
	defer primary.Close()
	backup, bCalls := okServer(t, "backup")
	defer backup.Close()

	router := NewModelRouter([]RoutedCandidate{
		{Name: "primary", Model: "m1", Priority: 0, Provider: NewOpenAI(primary.URL, "", "m1")},
		{Name: "backup", Model: "m2", Priority: 1, Provider: NewOpenAI(backup.URL, "", "m2")},
	}, 0)

	resp, err := router.Chat(context.Background(), simpleReq())
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if resp.Message.Content != "primary" {
		t.Fatalf("content = %q, want primary", resp.Message.Content)
	}
	if atomic.LoadInt32(pCalls) != 1 {
		t.Fatalf("primary calls = %d, want 1", atomic.LoadInt32(pCalls))
	}
	if atomic.LoadInt32(bCalls) != 0 {
		t.Fatalf("backup calls = %d, want 0 (should not fallback)", atomic.LoadInt32(bCalls))
	}
}

// 主模型 503（可恢复）→ 切换到下一优先级模型。
func TestModelRouterFallsBackOnRetryable(t *testing.T) {
	primary, _ := failServer(t)
	defer primary.Close()
	backup, bCalls := okServer(t, "backup")
	defer backup.Close()

	router := NewModelRouter([]RoutedCandidate{
		{Name: "primary", Model: "m1", Priority: 0, Provider: NewOpenAI(primary.URL, "", "m1")},
		{Name: "backup", Model: "m2", Priority: 1, Provider: NewOpenAI(backup.URL, "", "m2")},
	}, 0)

	var attempts []Attempt
	router.SetOnAttempt(func(a Attempt) { attempts = append(attempts, a) })

	resp, err := router.Chat(context.Background(), simpleReq())
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if resp.Message.Content != "backup" {
		t.Fatalf("content = %q, want backup", resp.Message.Content)
	}
	if atomic.LoadInt32(bCalls) != 1 {
		t.Fatalf("backup calls = %d, want 1", atomic.LoadInt32(bCalls))
	}
	// 打点应有两条：primary 的 fallback + backup 的 primary。
	if len(attempts) != 2 {
		t.Fatalf("attempts = %d, want 2", len(attempts))
	}
	if attempts[0].FallbackReason != "fallback" || attempts[1].FallbackReason != "primary" {
		t.Fatalf("attempt reasons = %q, %q", attempts[0].FallbackReason, attempts[1].FallbackReason)
	}
}

// 配额耗尽（不可恢复）→ 不切换，直接失败。
func TestModelRouterDoesNotFallbackOnQuota(t *testing.T) {
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"insufficient_quota"}}`))
	}))
	defer primary.Close()
	backup, bCalls := okServer(t, "backup")
	defer backup.Close()

	router := NewModelRouter([]RoutedCandidate{
		{Name: "primary", Model: "m1", Priority: 0, Provider: NewOpenAI(primary.URL, "", "m1")},
		{Name: "backup", Model: "m2", Priority: 1, Provider: NewOpenAI(backup.URL, "", "m2")},
	}, 0)

	_, err := router.Chat(context.Background(), simpleReq())
	if err == nil {
		t.Fatal("Chat: want error on quota, got nil")
	}
	if Classify(err) != ClassQuota {
		t.Fatalf("class = %q, want quota", Classify(err))
	}
	if atomic.LoadInt32(bCalls) != 0 {
		t.Fatalf("backup calls = %d, want 0 (must not fallback on quota)", atomic.LoadInt32(bCalls))
	}
}

// 价格护栏：切换到高倍率模型会被拒绝。
func TestModelRouterRefusesExpensiveFallback(t *testing.T) {
	primary, _ := failServer(t)
	defer primary.Close()
	backup, bCalls := okServer(t, "expensive")
	defer backup.Close()

	router := NewModelRouter([]RoutedCandidate{
		{Name: "primary", Model: "m1", Priority: 0, PriceRatio: 1.0, Provider: NewOpenAI(primary.URL, "", "m1")},
		{Name: "expensive", Model: "m2", Priority: 1, PriceRatio: 3.0, Provider: NewOpenAI(backup.URL, "", "m2")},
	}, 0)

	_, err := router.Chat(context.Background(), simpleReq())
	if err == nil {
		t.Fatal("Chat: want error on expensive fallback, got nil")
	}
	if atomic.LoadInt32(bCalls) != 0 {
		t.Fatalf("backup calls = %d, want 0 (must refuse expensive fallback)", atomic.LoadInt32(bCalls))
	}
}

// 熔断：主模型连续失败后被打开，后续请求跳过主模型直接走备用。
//
// 注意：openai 内部对 503 还会重试 2 次（maxRetries=2），所以 primary 的
// HTTP 调用次数 = router 尝试次数 × 3。这里验证的是「熔断打开后 router
// 不再尝试 primary」，即 primary 的 router 层尝试次数稳定后不再增长。
func TestModelRouterCircuitBreakerOpens(t *testing.T) {
	// 缩短重试延迟，避免测试因退避 sleep 而变慢。
	old := retryDelays
	retryDelays = []time.Duration{time.Millisecond, time.Millisecond}
	defer func() { retryDelays = old }()

	primary, pCalls := failServer(t)
	defer primary.Close()
	backup, bCalls := okServer(t, "backup")
	defer backup.Close()

	router := NewModelRouter([]RoutedCandidate{
		{Name: "primary", Model: "m1", Priority: 0, Provider: NewOpenAI(primary.URL, "", "m1")},
		{Name: "backup", Model: "m2", Priority: 1, Provider: NewOpenAI(backup.URL, "", "m2")},
	}, 0)

	// 连续多次请求让主模型熔断（minSamples=5，失败率>50%）。
	// 前几次会打到 primary（每次内部重试 3 次），熔断打开后应只走 backup。
	for i := 0; i < 10; i++ {
		resp, err := router.Chat(context.Background(), simpleReq())
		if err != nil {
			t.Fatalf("Chat iter %d: %v", i, err)
		}
		if resp.Message.Content != "backup" {
			t.Fatalf("iter %d content = %q, want backup", i, resp.Message.Content)
		}
	}
	// 熔断打开后，primary 的 HTTP 调用应停止增长。
	// 打开前最多 minSamples 次 router 尝试 × 3 次内部重试 = 15 次。
	if got := atomic.LoadInt32(pCalls); got > 15 {
		t.Fatalf("primary calls = %d, want <= 15 (breaker should open after minSamples)", got)
	}
	if got := atomic.LoadInt32(bCalls); got != 10 {
		t.Fatalf("backup calls = %d, want 10", got)
	}
}

// ContextLimit 返回候选池里最小的已声明窗口；全部未声明时返回 0。
func TestModelRouterContextLimit(t *testing.T) {
	primary, _ := okServer(t, "primary")
	defer primary.Close()
	backup, _ := okServer(t, "backup")
	defer backup.Close()

	// 最小窗口 = backup 的 64000（primary 128000 更大）。
	router := NewModelRouter([]RoutedCandidate{
		{Name: "primary", Model: "m1", Priority: 0, ContextLimit: 128000, Provider: NewOpenAI(primary.URL, "", "m1")},
		{Name: "backup", Model: "m2", Priority: 1, ContextLimit: 64000, Provider: NewOpenAI(backup.URL, "", "m2")},
	}, 0)
	if got := router.ContextLimit(); got != 64000 {
		t.Fatalf("ContextLimit = %d, want 64000", got)
	}

	// 全部未声明 → 0，调用方应回退到全局。
	unset := NewModelRouter([]RoutedCandidate{
		{Name: "a", Model: "m1", Priority: 0, Provider: NewOpenAI(primary.URL, "", "m1")},
		{Name: "b", Model: "m2", Priority: 1, Provider: NewOpenAI(backup.URL, "", "m2")},
	}, 0)
	if got := unset.ContextLimit(); got != 0 {
		t.Fatalf("ContextLimit (all unset) = %d, want 0", got)
	}

	// 部分声明：跳过 0 值，取已声明里的最小。
	partial := NewModelRouter([]RoutedCandidate{
		{Name: "a", Model: "m1", Priority: 0, ContextLimit: 0, Provider: NewOpenAI(primary.URL, "", "m1")},
		{Name: "b", Model: "m2", Priority: 1, ContextLimit: 32000, Provider: NewOpenAI(backup.URL, "", "m2")},
	}, 0)
	if got := partial.ContextLimit(); got != 32000 {
		t.Fatalf("ContextLimit (partial) = %d, want 32000", got)
	}
}
