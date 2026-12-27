package daemon

import (
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/zouyilin0911/agent-harness/internal/protocol"
)

// TestSystemPinPreventsIdleExit 验证系统级 pin 存在时 daemon 不空闲退出，
// 最后一个 pin 释放后重新进入倒计时并触发 onClose。
func TestSystemPinPreventsIdleExit(t *testing.T) {
	closed := make(chan struct{}, 1)
	s := NewServer(Config{IdleTimeout: 120 * time.Millisecond, LeaseTTL: time.Minute},
		protocol.CapabilitySet{}, func() {
			select {
			case closed <- struct{}{}:
			default:
			}
		})
	defer s.idle.Stop()

	s.Pin("automations")
	s.Pin("channel:feishu")
	s.Pin("automations") // 幂等
	if got := s.Pinned(); len(got) != 2 || got[0] != "automations" || got[1] != "channel:feishu" {
		t.Fatalf("pinned = %v, want [automations channel:feishu]", got)
	}
	s.ObserveIdle()

	select {
	case <-closed:
		t.Fatal("daemon exited while system pins were active")
	case <-time.After(260 * time.Millisecond):
	}

	s.Unpin("automations")
	if got := s.Pinned(); len(got) != 1 || got[0] != "channel:feishu" {
		t.Fatalf("pinned = %v, want [channel:feishu]", got)
	}
	select {
	case <-closed:
		t.Fatal("daemon exited while one pin remained")
	case <-time.After(260 * time.Millisecond):
	}

	s.Unpin("channel:feishu")
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("daemon did not exit after last pin released")
	}
}

// TestMonitorSnapshotExposesPins 验证 monitor.snapshot 的 system.pins 可见。
func TestMonitorSnapshotExposesPins(t *testing.T) {
	s := NewServer(Config{}, protocol.CapabilitySet{}, nil)
	initServer(t, s)
	snapshotPins := func() string {
		resp := s.dispatch("", protocol.Frame{Kind: protocol.KindRequest, Request: &protocol.Request{
			ID: protocol.NewID(1), Method: protocol.MethodMonitorSnapshot,
		}})
		if resp == nil || resp.Error != nil {
			t.Fatalf("monitor.snapshot: %+v", resp)
		}
		var view struct {
			System map[string]any `json:"system"`
		}
		b, _ := json.Marshal(resp.Result)
		if err := json.Unmarshal(b, &view); err != nil {
			t.Fatal(err)
		}
		got, _ := view.System["pins"].(string)
		return got
	}
	if got := snapshotPins(); got != "none" {
		t.Fatalf("monitor.snapshot pins = %q, want none", got)
	}
	s.Pin("automations")
	if got := snapshotPins(); got != "automations" {
		t.Fatalf("monitor.snapshot pins = %q, want automations", got)
	}
	s.Unpin("automations")
	if got := snapshotPins(); got != "none" {
		t.Fatalf("monitor.snapshot pins = %q, want none", got)
	}
}

// TestEvaluateIdleConcurrentPinUnpin 验证并发 Pin/Unpin 不会让 Hold 覆盖 Unhold
// 导致最后一个 pin 释放后仍卡住空闲退出。
func TestEvaluateIdleConcurrentPinUnpin(t *testing.T) {
	closed := make(chan struct{}, 1)
	s := NewServer(Config{IdleTimeout: 60 * time.Millisecond, LeaseTTL: time.Minute},
		protocol.CapabilitySet{}, func() {
			select {
			case closed <- struct{}{}:
			default:
			}
		})
	defer s.idle.Stop()

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				s.Pin("pin")
				s.Unpin("pin")
				s.ObserveIdle()
				_ = n
			}
		}(i)
	}
	wg.Wait()
	s.Unpin("pin")
	s.ObserveIdle()

	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("daemon did not exit after concurrent pins released")
	}
}
