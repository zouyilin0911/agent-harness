package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/zouyilin0911/agent-harness/internal/policy"
	"github.com/zouyilin0911/agent-harness/internal/protocol"
)

func TestM3TicketReplayOnSubscribe(t *testing.T) {
	caps := protocol.CapabilitySet{Threads: true, Events: true, Approval: true}
	s := NewServer(Config{IdleTimeout: 0}, caps, nil)
	s.handleRequest("c1", &protocol.Request{
		JSONRPC: "2.0", ID: protocol.NewID(0), Method: protocol.MethodInitialize,
		Params: json.RawMessage(`{"protocol_version":1}`),
	})
	th, _ := s.store.CreateThread("", "", "", "", nil)

	// 手动建一个未决 ticket（模拟断线前发出的审批）。
	conn := &capturedConn{frameSrc: &reqLines{}}
	s.mu.Lock()
	s.connOf["c1"] = conn
	s.subs[th.ID] = map[string]Conn{"c1": conn}
	s.mu.Unlock()

	auth := s.broker.Authorizer(th.ID, "tu_replay")
	go func() {
		_, _ = auth.Authorize(context.Background(), policy.Request{Tool: "delete", Summary: "delete old.txt?"})
	}()
	deadline := time.Now().Add(time.Second)
	for s.broker.PendingCount() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if s.broker.PendingCount() != 1 {
		t.Fatal("expected 1 pending ticket")
	}
	// 找到 ticket。
	conn.mu.Lock()
	var ticket string
	for _, n := range conn.notifs {
		if n.Method == "server.request/approval" {
			var p struct {
				Ticket string `json:"ticket"`
			}
			_ = json.Unmarshal(n.Params, &p)
			ticket = p.Ticket
		}
	}
	conn.mu.Unlock()

	// 模拟重连：新连接 event.subscribe 同 thread → 应重放未决 ticket。
	conn2 := &capturedConn{frameSrc: &reqLines{}}
	s.mu.Lock()
	s.connOf["c2"] = conn2
	s.subs[th.ID]["c2"] = conn2
	s.mu.Unlock()
	resp := s.handleRequest("c2", &protocol.Request{
		JSONRPC: "2.0", ID: protocol.NewID(9), Method: protocol.MethodEventSubscribe,
		Params: json.RawMessage(mustJSON(map[string]any{"thread_id": th.ID, "after_cursor": 0})),
	})
	if resp.Error != nil {
		t.Fatalf("event.subscribe error: %+v", resp.Error)
	}
	if !containsMethod(conn2.methods(), "server.request/approval") {
		t.Fatalf("ticket not replayed on reconnect; methods=%v", conn2.methods())
	}
	// 重放的 ticket 必须与原 ticket 相同（幂等）。
	conn2.mu.Lock()
	var replayTicket string
	for _, n := range conn2.notifs {
		if n.Method == "server.request/approval" {
			var p struct {
				Ticket string `json:"ticket"`
			}
			_ = json.Unmarshal(n.Params, &p)
			replayTicket = p.Ticket
		}
	}
	conn2.mu.Unlock()
	if replayTicket != ticket {
		t.Fatalf("replayed ticket %s != original %s", replayTicket, ticket)
	}

	// 解决后 PendingCount 归零，再次 subscribe 不再重放。
	if ok, _ := s.broker.Resolve(ticket, "allow", "once"); !ok {
		t.Fatal("resolve failed")
	}
	conn3 := &capturedConn{frameSrc: &reqLines{}}
	s.mu.Lock()
	s.connOf["c3"] = conn3
	s.subs[th.ID]["c3"] = conn3
	s.mu.Unlock()
	s.handleRequest("c3", &protocol.Request{
		JSONRPC: "2.0", ID: protocol.NewID(10), Method: protocol.MethodEventSubscribe,
		Params: json.RawMessage(mustJSON(map[string]any{"thread_id": th.ID, "after_cursor": 0})),
	})
	if containsMethod(conn3.methods(), "server.request/approval") {
		t.Fatalf("resolved ticket should not replay; methods=%v", conn3.methods())
	}
}
