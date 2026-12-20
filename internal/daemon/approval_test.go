package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/zouyilin0911/agent-harness/internal/policy"
)

func TestApprovalBrokerResolve(t *testing.T) {
	var events []struct {
		method string
		params map[string]any
	}
	notify := func(threadID, method string, params any) {
		events = append(events, struct {
			method string
			params map[string]any
		}{method, params.(map[string]any)})
	}
	b := NewApprovalBroker(time.Minute, notify)
	auth := b.Authorizer("th1", "tu1")

	// 异步发起授权（会阻塞等 resolve）。
	type result struct {
		d   policy.Decision
		err error
	}
	ch := make(chan result, 1)
	go func() {
		d, err := auth.Authorize(context.Background(), policy.Request{Tool: "delete", Summary: "delete x?"})
		ch <- result{d, err}
	}()

	// 等待反向请求发出。
	deadline := time.Now().Add(time.Second)
	for b.PendingCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if b.PendingCount() != 1 {
		t.Fatal("no pending ticket after Authorize")
	}
	if len(events) == 0 || events[0].method != "server.request/approval" {
		t.Fatalf("first event = %v, want server.request/approval", events)
	}
	ticket := events[0].params["ticket"].(string)
	if ticket == "" || events[0].params["thread_id"] != "th1" {
		t.Fatalf("bad approval request params: %+v", events[0].params)
	}

	// resolve 放行。
	ok, err := b.Resolve(ticket, "allow", "once")
	if err != nil || !ok {
		t.Fatalf("resolve failed: ok=%t err=%v", ok, err)
	}
	r := <-ch
	if r.err != nil || !r.d.Allow || r.d.DecidedBy != "human(remote)" || r.d.Grant != policy.GrantOnce {
		t.Fatalf("decision = %+v err=%v", r.d, r.err)
	}
	// 推了 approval.decision 通知。
	if events[len(events)-1].method != "approval.decision" {
		t.Fatalf("last event = %s, want approval.decision", events[len(events)-1].method)
	}
}

func TestApprovalBrokerDenyAndIdempotency(t *testing.T) {
	b := NewApprovalBroker(time.Minute, nil)
	auth := b.Authorizer("th1", "tu1")
	ch := make(chan policy.Decision, 1)
	go func() {
		d, _ := auth.Authorize(context.Background(), policy.Request{Tool: "delete"})
		ch <- d
	}()
	deadline := time.Now().Add(time.Second)
	for b.PendingCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	// 从 broker 内部拿 ticket（nil notify 场景）。
	b.mu.Lock()
	var ticket string
	for k := range b.pending {
		ticket = k
	}
	b.mu.Unlock()
	if ticket == "" {
		t.Fatal("no ticket")
	}

	ok, _ := b.Resolve(ticket, "deny", "once")
	if !ok {
		t.Fatal("first resolve should succeed")
	}
	d := <-ch
	if d.Allow {
		t.Fatal("deny should produce Allow=false")
	}
	// 重复 resolve 失败（幂等）。
	if ok2, _ := b.Resolve(ticket, "allow", "once"); ok2 {
		t.Fatal("second resolve should fail (ticket used)")
	}
}

func TestApprovalBrokerReplay(t *testing.T) {
	var events []string
	notify := func(threadID, method string, params any) {
		events = append(events, method+":"+threadID)
	}
	b := NewApprovalBroker(time.Minute, notify)
	auth := b.Authorizer("th1", "tu1")
	go func() {
		_, _ = auth.Authorize(context.Background(), policy.Request{Tool: "delete"})
	}()
	deadline := time.Now().Add(time.Second)
	for b.PendingCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	events = nil // 清掉初次请求事件
	b.ReplayForThread("th1")
	if len(events) != 1 || events[0] != "server.request/approval:th1" {
		t.Fatalf("replay events = %v, want 1 replay for th1", events)
	}
	// 别的 thread 不重放。
	events = nil
	b.ReplayForThread("th2")
	if len(events) != 0 {
		t.Fatalf("replay for th2 = %v, want none", events)
	}
}

func TestApprovalBrokerExpiry(t *testing.T) {
	b := NewApprovalBroker(30*time.Millisecond, nil)
	auth := b.Authorizer("th1", "tu1")
	start := time.Now()
	d, err := auth.Authorize(context.Background(), policy.Request{Tool: "delete"})
	if err != nil {
		t.Fatalf("expiry should not return error: %v", err)
	}
	if d.Allow || d.DecidedBy != "system" || d.Reason != "approval expired" {
		t.Fatalf("decision = %+v, want system/expired", d)
	}
	if elapsed := time.Since(start); elapsed < 20*time.Millisecond {
		t.Fatalf("returned too early: %v", elapsed)
	}
}
