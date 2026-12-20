package engine

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/zouyilin0911/agent-harness/internal/schema"
)

func TestSessionStoreCursorMonotonic(t *testing.T) {
	s := NewSessionStore()
	th, _ := s.CreateThread("", "m", "medium", "default", nil)

	i1 := s.AppendItem(th.ID, "tu1", "assistant_message", "in_progress", nil)
	i2 := s.AppendItem(th.ID, "tu1", "tool_call", "completed", nil)
	if i1.Cursor != 1 || i2.Cursor != 2 {
		t.Fatalf("cursors = %d, %d; want 1, 2", i1.Cursor, i2.Cursor)
	}
	if s.Cursor(th.ID) != 2 {
		t.Fatalf("cursor = %d, want 2", s.Cursor(th.ID))
	}
}

func TestSessionStoreItemsAfter(t *testing.T) {
	s := NewSessionStore()
	th, _ := s.CreateThread("", "", "", "", nil)
	for i := 0; i < 5; i++ {
		s.AppendItem(th.ID, "tu", "assistant_message", "completed", map[string]any{"n": i})
	}
	got := s.ItemsAfter(th.ID, 2, 0)
	if len(got) != 3 || got[0].Cursor != 3 {
		t.Fatalf("ItemsAfter(2) = %d items, first cursor %d", len(got), got[0].Cursor)
	}
	if limited := s.ItemsAfter(th.ID, 0, 2); len(limited) != 2 {
		t.Fatalf("limit=2 returned %d", len(limited))
	}
}

func TestSessionStoreTurnIdempotency(t *testing.T) {
	s := NewSessionStore()
	th, _ := s.CreateThread("", "", "", "", nil)
	id1, fresh1 := s.ResolveTurn(th.ID, "cm_abc")
	id2, fresh2 := s.ResolveTurn(th.ID, "cm_abc")
	if id1 != id2 {
		t.Fatalf("same client_message_id gave different turns: %s vs %s", id1, id2)
	}
	if !fresh1 || fresh2 {
		t.Fatalf("fresh flags = %t, %t; want true, false", fresh1, fresh2)
	}
	id3, fresh3 := s.ResolveTurn(th.ID, "")
	if id3 == id1 || !fresh3 {
		t.Fatalf("new turn without id should be fresh and distinct")
	}
}

// TestSessionStoreTurnIdempotencyScopedToThread 回归 P1-1：client_message_id
// 只在 thread 内唯一，不同 thread 用同一 id 必须得到不同的 turn。
func TestSessionStoreTurnIdempotencyScopedToThread(t *testing.T) {
	s := NewSessionStore()
	a, _ := s.CreateThread("", "", "", "", nil)
	b, _ := s.CreateThread("", "", "", "", nil)

	idA, freshA := s.ResolveTurn(a.ID, "cm_shared")
	idB, freshB := s.ResolveTurn(b.ID, "cm_shared")
	if idA == idB {
		t.Fatalf("two threads with same client_message_id got same turn %s", idA)
	}
	if !freshA || !freshB {
		t.Fatalf("both should be fresh: %t, %t", freshA, freshB)
	}
	// 同一 thread 内重复仍幂等。
	idA2, freshA2 := s.ResolveTurn(a.ID, "cm_shared")
	if idA2 != idA || freshA2 {
		t.Fatalf("same thread replay: got %s fresh=%t, want %s fresh=false", idA2, freshA2, idA)
	}
}

func TestSessionStorePinnedOrder(t *testing.T) {
	s := NewSessionStore()
	a, _ := s.CreateThread("", "", "", "", nil)
	b, _ := s.CreateThread("", "", "", "", nil)
	c, _ := s.CreateThread("", "", "", "", nil)
	s.PinThread(c.ID, true)

	list := s.ListThreads()
	if list[0].ID != c.ID {
		t.Fatalf("pinned thread not first: %s", list[0].ID)
	}
	if len(list) != 3 {
		t.Fatalf("want 3 threads, got %d", len(list))
	}
	_ = a
	_ = b
}

func TestEmitItemDeltaAccumulates(t *testing.T) {
	s := NewSessionStore()
	th, _ := s.CreateThread("", "", "", "", nil)
	var events []struct {
		method string
		params map[string]any
	}
	notify := func(method string, params any) {
		events = append(events, struct {
			method string
			params map[string]any
		}{method, params.(map[string]any)})
	}

	s.EmitItem(th.ID, "tu1", schema.Event{Kind: schema.KindRunStarted, Data: nil}, notify)
	ev := schema.Event{Kind: schema.KindLLMResponse, Data: json.RawMessage(`{"delta":"hello "}`)}
	s.EmitItem(th.ID, "tu1", ev, notify)
	ev2 := schema.Event{Kind: schema.KindLLMResponse, Data: json.RawMessage(`{"delta":"world"}`)}
	s.EmitItem(th.ID, "tu1", ev2, notify)

	if len(events) != 3 {
		t.Fatalf("events = %d, want 3 (started + 2 deltas)", len(events))
	}
	s.CompleteTurnItems(th.ID, "tu1", notify)
	// CompleteTurnItems 推一条 item/completed。
	if events[len(events)-1].method != "item/completed" {
		t.Fatalf("last event = %s, want item/completed", events[len(events)-1].method)
	}
	completed := events[len(events)-1].params["item"].(Item)
	text, _ := completed.Payload["text"].(string)
	if text != "hello world" {
		t.Fatalf("accumulated text = %q, want %q", text, "hello world")
	}
	if completed.Status != "completed" {
		t.Fatalf("status = %s, want completed", completed.Status)
	}
}

func TestSessionStoreFinishToolBecomesAssistantText(t *testing.T) {
	// 场景1：真实模型只有 finish 工具结果，无 assistant.content → 应推出答案文本。
	s := NewSessionStore()
	th, _ := s.CreateThread("", "m", "medium", "default", nil)
	var deltas []string
	notify := func(method string, params any) {
		if method == "item/delta" {
			deltas = append(deltas, params.(map[string]any)["delta"].(string))
		}
	}
	finishData, _ := json.Marshal(map[string]any{"tool": "finish", "content": "收到", "is_error": false})
	s.EmitItem(th.ID, "tu_finish", schema.Event{Kind: schema.KindToolResult, Data: finishData}, notify)
	if len(deltas) != 1 || deltas[0] != "收到" {
		t.Fatalf("finish-only deltas = %v, want [收到]", deltas)
	}

	// 场景2：已有 assistant 文本时，finish 兜底不应重复追加。
	s2 := NewSessionStore()
	th2, _ := s2.CreateThread("", "m", "medium", "default", nil)
	var deltas2 []string
	notify2 := func(method string, params any) {
		if method == "item/delta" {
			deltas2 = append(deltas2, params.(map[string]any)["delta"].(string))
		}
	}
	contentData, _ := json.Marshal(map[string]any{"assistant": schema.Message{Role: schema.RoleAssistant, Content: "已有文本"}})
	s2.EmitItem(th2.ID, "tu_both", schema.Event{Kind: schema.KindLLMResponse, Data: contentData}, notify2)
	s2.EmitItem(th2.ID, "tu_both", schema.Event{Kind: schema.KindToolResult, Data: finishData}, notify2)
	if len(deltas2) != 1 || deltas2[0] != "已有文本" {
		t.Fatalf("deltas with prior text = %v, want [已有文本] (no duplicate)", deltas2)
	}
}

func TestSessionStoreStreamingDeltaNoDuplicate(t *testing.T) {
	s := NewSessionStore()
	th, _ := s.CreateThread("", "m", "medium", "default", nil)
	var deltas []string
	notify := func(method string, params any) {
		if method == "item/delta" {
			deltas = append(deltas, params.(map[string]any)["delta"].(string))
		}
	}
	// 流式：3 个 delta + 完整 response（content 相同）→ 不应重复追加整段。
	for _, d := range []string{"你", "好", "！"} {
		data, _ := json.Marshal(map[string]any{"delta": d})
		s.EmitItem(th.ID, "tu_stream", schema.Event{Kind: schema.KindLLMDelta, Data: data}, notify)
	}
	full, _ := json.Marshal(map[string]any{"assistant": schema.Message{Role: schema.RoleAssistant, Content: "你好！"}})
	s.EmitItem(th.ID, "tu_stream", schema.Event{Kind: schema.KindLLMResponse, Data: full}, notify)
	if got := strings.Join(deltas, ""); got != "你好！" {
		t.Fatalf("streamed text = %q, want 你好！ (no duplicate)", got)
	}
	// 非流式：整段 content 应照常追加（多步累积）。
	s2 := NewSessionStore()
	th2, _ := s2.CreateThread("", "m", "medium", "default", nil)
	var deltas2 []string
	notify2 := func(method string, params any) {
		if method == "item/delta" {
			deltas2 = append(deltas2, params.(map[string]any)["delta"].(string))
		}
	}
	for _, d := range []string{"第一", "第二"} {
		data, _ := json.Marshal(map[string]any{"assistant": schema.Message{Role: schema.RoleAssistant, Content: d}})
		s2.EmitItem(th2.ID, "tu_sync", schema.Event{Kind: schema.KindLLMResponse, Data: data}, notify2)
	}
	if got := strings.Join(deltas2, ""); got != "第一第二" {
		t.Fatalf("sync text = %q, want 第一第二", got)
	}
}
