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

// steerableRunner 阻塞直到 ctx 取消，并记录收到的 turn.steer 指令。
type steerableRunner struct {
	started chan struct{}
	once    sync.Once
	mu      sync.Mutex
	steers  []string
}

func (r *steerableRunner) Run(ctx context.Context, _ engine.RunRequest, _ engine.EmitFunc) (engine.RunResult, error) {
	r.once.Do(func() { close(r.started) })
	<-ctx.Done()
	return engine.RunResult{Canceled: true}, nil
}
func (r *steerableRunner) Steer(turnID, instruction string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.steers = append(r.steers, instruction)
	return nil
}
func (r *steerableRunner) Close() error { return nil }

func TestM5TurnSteer(t *testing.T) {
	runner := &steerableRunner{started: make(chan struct{})}
	s := NewServer(Config{IdleTimeout: time.Hour, ServerName: "test"}, protocol.CapabilitySet{}, nil)
	s.SetRunner(runner)

	initFrame := protocol.Frame{Kind: protocol.KindRequest, Request: &protocol.Request{
		ID: protocol.NewID(0), Method: protocol.MethodInitialize, Params: json.RawMessage(`{"protocol_version":1}`),
	}}
	if r := s.dispatch("", initFrame); r != nil && r.Error != nil {
		t.Fatalf("init: %+v", r.Error)
	}

	th, _ := s.store.CreateThread("", "", "", "", nil)
	startParams, _ := json.Marshal(map[string]any{"thread_id": th.ID, "input": "long task", "client_message_id": "cm_steer"})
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
	select {
	case <-runner.started:
	case <-time.After(2 * time.Second):
		t.Fatal("runner did not start")
	}

	// turn.steer：追加指令到运行中的轮
	steerParams, _ := json.Marshal(map[string]any{
		"thread_id": th.ID, "turn_id": startResult.TurnID, "instruction": "改成只读检查，不要写文件",
	})
	steerFrame := protocol.Frame{Kind: protocol.KindRequest, Request: &protocol.Request{
		ID: protocol.NewID(2), Method: protocol.MethodTurnSteer, Params: steerParams,
	}}
	resp2 := s.dispatch("", steerFrame)
	if resp2 == nil || resp2.Error != nil {
		t.Fatalf("turn.steer: %+v", resp2)
	}
	var steerResult struct {
		Steered bool   `json:"steered"`
		TurnID  string `json:"turn_id"`
	}
	b2, _ := json.Marshal(resp2.Result)
	_ = json.Unmarshal(b2, &steerResult)
	if !steerResult.Steered || steerResult.TurnID != startResult.TurnID {
		t.Fatalf("steer result = %s", b2)
	}

	runner.mu.Lock()
	gotSteers := append([]string(nil), runner.steers...)
	runner.mu.Unlock()
	if len(gotSteers) != 1 || gotSteers[0] != "改成只读检查，不要写文件" {
		t.Fatalf("runner steers = %v", gotSteers)
	}

	// 时间线里应多一条 user_message item（刷新/回放可见）
	items := s.store.ItemsAfter(th.ID, 0, 0)
	var found bool
	for _, it := range items {
		if it.Type == "user_message" && it.TurnID == startResult.TurnID {
			if txt, _ := it.Payload["text"].(string); txt == "改成只读检查，不要写文件" {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("steer instruction not appended as user_message item: %+v", items)
	}

	// 空指令应被拒绝
	emptyParams, _ := json.Marshal(map[string]any{"thread_id": th.ID, "turn_id": startResult.TurnID, "instruction": "  "})
	emptyResp := s.dispatch("", protocol.Frame{Kind: protocol.KindRequest, Request: &protocol.Request{
		ID: protocol.NewID(3), Method: protocol.MethodTurnSteer, Params: emptyParams,
	}})
	if emptyResp == nil || emptyResp.Error == nil {
		t.Fatalf("empty instruction should be rejected: %+v", emptyResp)
	}

	// 收尾：取消当前轮，避免 goroutine 泄漏。
	cancelParams, _ := json.Marshal(map[string]any{"thread_id": th.ID, "turn_id": startResult.TurnID})
	s.dispatch("", protocol.Frame{Kind: protocol.KindRequest, Request: &protocol.Request{
		ID: protocol.NewID(4), Method: protocol.MethodTurnCancel, Params: cancelParams,
	}})
}
