package daemon

import (
	"encoding/json"
	"testing"

	"github.com/zouyilin0911/agent-harness/internal/engine"
	"github.com/zouyilin0911/agent-harness/internal/protocol"
)

// TestM5UserMessagePreservedVerbatim 验证用户消息从 turn.start 到 history 全程原样：
// 多行、制表符、HTML 标签、引号、反斜杠、emoji 均不得被改写或截断。
// 前端渲染（esc + white-space:pre-wrap）会把这些字符原样显示，链路只要不加工即可。
func TestM5UserMessagePreservedVerbatim(t *testing.T) {
	s := NewServer(Config{}, protocol.CapabilitySet{}, nil)
	s.SetRunner(&engine.FakeRunner{})
	initServer(t, s)

	th, _ := s.store.CreateThread("", "", "", "", nil)
	original := "第一行\n第二行 <script>alert(\"x\")</script>\n\t缩进 & \"引号\" '单引号' \\ 反斜杠 🎉"

	params, _ := json.Marshal(map[string]any{
		"thread_id": th.ID, "input": original, "client_message_id": "cm_verbatim",
	})
	startFrame := protocol.Frame{Kind: protocol.KindRequest, Request: &protocol.Request{
		ID: protocol.NewID(1), Method: protocol.MethodTurnStart, Params: params,
	}}
	resp := s.dispatch("", startFrame)
	if resp == nil || resp.Error != nil {
		t.Fatalf("turn.start: %+v", resp)
	}

	// 立即读 history（user_message 在 turn.start 同步写入，不等 turn 完成）。
	histFrame := protocol.Frame{Kind: protocol.KindRequest, Request: &protocol.Request{
		ID: protocol.NewID(2), Method: protocol.MethodEventHistory,
		Params: json.RawMessage(`{"thread_id":"` + th.ID + `"}`),
	}}
	hresp := s.dispatch("", histFrame)
	if hresp == nil || hresp.Error != nil {
		t.Fatalf("event.history: %+v", hresp)
	}
	var items []engine.Item
	b, _ := json.Marshal(hresp.Result)
	if err := json.Unmarshal(b, &items); err != nil {
		t.Fatalf("unmarshal items: %v (%s)", err, b)
	}
	var echoed string
	found := false
	for _, it := range items {
		if it.Type == "user_message" {
			echoed, _ = it.Payload["text"].(string)
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("no user_message item in history: %+v", items)
	}
	if echoed != original {
		t.Fatalf("user message not verbatim:\n got: %q\nwant: %q", echoed, original)
	}
}
