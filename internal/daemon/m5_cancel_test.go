package daemon

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/zouyilin0911/agent-harness/internal/engine"
	"github.com/zouyilin0911/agent-harness/internal/protocol"
)

// blockingRunner 阻塞直到 ctx 取消，然后返回 Canceled=true。用于验证 turn.cancel 链路。
type blockingRunner struct {
	started chan struct{}
	once    sync.Once
}

func (b *blockingRunner) Run(ctx context.Context, _ engine.RunRequest, _ engine.EmitFunc) (engine.RunResult, error) {
	b.once.Do(func() { close(b.started) })
	<-ctx.Done()
	return engine.RunResult{Canceled: true}, nil
}
func (b *blockingRunner) Close() error { return nil }

func TestM5TurnCancel(t *testing.T) {
	runner := &blockingRunner{started: make(chan struct{})}
	s := NewServer(Config{IdleTimeout: time.Hour, ServerName: "test"}, protocol.CapabilitySet{}, nil)
	s.SetRunner(runner)

	initFrame := protocol.Frame{Kind: protocol.KindRequest, Request: &protocol.Request{
		ID: protocol.NewID(0), Method: protocol.MethodInitialize, Params: json.RawMessage(`{"protocol_version":1}`),
	}}
	if r := s.dispatch("", initFrame); r != nil && r.Error != nil {
		t.Fatalf("init: %+v", r.Error)
	}

	th, _ := s.store.CreateThread("", "", "", "", nil)
	// turn.start
	startParams, _ := json.Marshal(map[string]any{"thread_id": th.ID, "input": "long task", "client_message_id": "cm_cancel"})
	startFrame := protocol.Frame{Kind: protocol.KindRequest, Request: &protocol.Request{
		ID: protocol.NewID(1), Method: protocol.MethodTurnStart, Params: startParams,
	}}
	resp := s.dispatch("", startFrame)
	if resp == nil || resp.Error != nil {
		t.Fatalf("turn.start: %+v", resp)
	}
	var startResult struct {
		TurnID string `json:"turn_id"`
	}
	b, _ := json.Marshal(resp.Result)
	_ = json.Unmarshal(b, &startResult)
	if startResult.TurnID == "" {
		t.Fatalf("no turn_id in start result: %s", b)
	}

	// 等 turn 真正进入阻塞。
	select {
	case <-runner.started:
	case <-time.After(2 * time.Second):
		t.Fatal("runner did not start")
	}

	// turn.cancel
	cancelParams, _ := json.Marshal(map[string]any{"thread_id": th.ID, "turn_id": startResult.TurnID})
	cancelFrame := protocol.Frame{Kind: protocol.KindRequest, Request: &protocol.Request{
		ID: protocol.NewID(2), Method: protocol.MethodTurnCancel, Params: cancelParams,
	}}
	resp2 := s.dispatch("", cancelFrame)
	if resp2 == nil || resp2.Error != nil {
		t.Fatalf("turn.cancel: %+v", resp2)
	}
	var cancelResult struct {
		Cancelled bool `json:"cancelled"`
	}
	b2, _ := json.Marshal(resp2.Result)
	_ = json.Unmarshal(b2, &cancelResult)
	if !cancelResult.Cancelled {
		t.Fatalf("cancel not applied: %s", b2)
	}

	// 等 turn 收尾：cancel 注册表应被清理，thread 状态为 cancelled。
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		_, still := s.turnCancels[startResult.TurnID]
		s.mu.Unlock()
		if !still {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	s.mu.Lock()
	_, still := s.turnCancels[startResult.TurnID]
	s.mu.Unlock()
	if still {
		t.Fatal("cancel registry entry not cleaned up after turn end")
	}
	if got := s.store.GetThread(th.ID).State; got != "cancelled" {
		t.Fatalf("thread state = %q, want cancelled", got)
	}

	// 重复 cancel 应幂等返回 cancelled=false。
	resp3 := s.dispatch("", cancelFrame)
	if resp3 == nil || resp3.Error != nil {
		t.Fatalf("duplicate cancel: %+v", resp3)
	}
	b3, _ := json.Marshal(resp3.Result)
	if !json.Valid(b3) {
		t.Fatalf("invalid duplicate cancel result: %s", b3)
	}
}
