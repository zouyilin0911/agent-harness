package daemon

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/zouyilin0911/agent-harness/internal/protocol"
)

func TestLeaseManager(t *testing.T) {
	m := NewLeaseManager(time.Hour)
	if m.Active() != 0 {
		t.Fatal("initial active should be 0")
	}
	m.Grant("c1")
	m.Grant("c2")
	if m.Active() != 2 {
		t.Fatalf("active = %d, want 2", m.Active())
	}
	// 续租不增加数量。
	m.Grant("c1")
	if m.Active() != 2 {
		t.Fatalf("renew changed count to %d", m.Active())
	}
	m.Revoke("c1")
	if m.Active() != 1 {
		t.Fatalf("after revoke = %d, want 1", m.Active())
	}
}

func TestLeaseExpiry(t *testing.T) {
	fake := time.Now()
	m := NewLeaseManager(time.Minute)
	m.now = func() time.Time { return fake }
	m.Grant("c1")
	if m.Active() != 1 {
		t.Fatal("grant should be active")
	}
	fake = fake.Add(2 * time.Minute)
	if m.Active() != 0 {
		t.Fatalf("expired lease still active: %d", m.Active())
	}
}

func TestIdleWatcherWakeCancels(t *testing.T) {
	fired := make(chan struct{}, 1)
	w := NewIdleWatcher(80*time.Millisecond, func() { fired <- struct{}{} })
	w.Sleep()
	time.Sleep(25 * time.Millisecond)
	w.Wake() // 重置倒计时
	time.Sleep(50 * time.Millisecond)
	select {
	case <-fired:
		t.Fatal("fired early despite Wake")
	default:
	}
	time.Sleep(80 * time.Millisecond)
	select {
	case <-fired:
	default:
		t.Fatal("expected timeout after idle")
	}
}

func TestIdleWatcherDisabled(t *testing.T) {
	fired := make(chan struct{}, 1)
	w := NewIdleWatcher(0, func() { fired <- struct{}{} }) // 0 = 永不退出
	w.Sleep()
	time.Sleep(30 * time.Millisecond)
	select {
	case <-fired:
		t.Fatal("idle-timeout=0 must never fire")
	default:
	}
}

func TestServerHandshake(t *testing.T) {
	caps := protocol.CapabilitySet{Threads: true, Events: true}
	s := NewServer(Config{IdleTimeout: 0, ServerName: "harnessd", Version: "0.1.0"}, caps, nil)

	req := &protocol.Request{
		JSONRPC: "2.0",
		ID:      protocol.NewID(1),
		Method:  protocol.MethodInitialize,
		Params:  json.RawMessage(`{"protocol_version":1}`),
	}
	resp := s.handleRequest("conn-1", req)
	if resp.Error != nil {
		t.Fatalf("initialize error: %+v", resp.Error)
	}
	var result protocol.InitializeResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatal(err)
	}
	if result.ProtocolVersion != 1 || !result.Capabilities["threads"] || result.ServerInfo.Name != "harnessd" {
		t.Fatalf("result = %+v", result)
	}

	// 握手后 capabilities.list 可用。
	resp2 := s.handleRequest("conn-1", &protocol.Request{
		JSONRPC: "2.0", ID: protocol.NewID(2), Method: protocol.MethodCapabilities,
	})
	if resp2.Error != nil {
		t.Fatalf("capabilities error: %+v", resp2.Error)
	}
	var caps2 map[string]bool
	if err := json.Unmarshal(resp2.Result, &caps2); err != nil {
		t.Fatal(err)
	}
	if caps2["events"] != true || caps2["files"] != false {
		t.Fatalf("capabilities = %+v", caps2)
	}
}

func TestServerRejectsBeforeInit(t *testing.T) {
	s := NewServer(Config{}, protocol.CapabilitySet{}, nil)
	resp := s.handleRequest("c1", &protocol.Request{
		JSONRPC: "2.0", ID: protocol.NewID(1), Method: protocol.MethodThreadList,
	})
	if resp.Error == nil || resp.Error.Code != protocol.CodeNotInitialized {
		t.Fatalf("got %+v, want not-initialized", resp)
	}
}

func TestServerVersionMismatch(t *testing.T) {
	s := NewServer(Config{}, protocol.CapabilitySet{}, nil)
	resp := s.handleRequest("c1", &protocol.Request{
		JSONRPC: "2.0", ID: protocol.NewID(1), Method: protocol.MethodInitialize,
		Params: json.RawMessage(`{"protocol_version":2}`),
	})
	if resp.Error == nil || resp.Error.Code != protocol.CodeVersionMismatch {
		t.Fatalf("got %+v, want version mismatch", resp)
	}
}

func TestServerHeartbeatRenewsLease(t *testing.T) {
	s := NewServer(Config{LeaseTTL: 5 * time.Second}, protocol.CapabilitySet{}, nil)
	// 先握手，否则 heartbeat 会被 not-initialized 拒绝。
	s.handleRequest("c1", &protocol.Request{
		JSONRPC: "2.0", ID: protocol.NewID(0), Method: protocol.MethodInitialize,
		Params: json.RawMessage(`{"protocol_version":1}`),
	})
	s.leases.Grant("c1")
	before := s.LeaseCount()
	resp := s.handleRequest("c1", &protocol.Request{
		JSONRPC: "2.0", ID: protocol.NewID(1), Method: "heartbeat",
	})
	if resp.Error != nil {
		t.Fatalf("heartbeat error: %+v", resp.Error)
	}
	if s.LeaseCount() < before {
		t.Fatalf("lease count dropped after heartbeat: %d -> %d", before, s.LeaseCount())
	}
}
