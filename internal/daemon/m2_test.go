package daemon

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zouyilin0911/agent-harness/internal/engine"
	"github.com/zouyilin0911/agent-harness/internal/protocol"
)

// memSink 是并发安全的 ByteSink，收集写出的 JSONL 字节。
type memSink struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (m *memSink) Write(b []byte) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.buf.Write(b)
}

func (m *memSink) decodeFrames(t *testing.T) []protocol.Frame {
	t.Helper()
	m.mu.Lock()
	data := m.buf.String()
	m.buf.Reset()
	m.mu.Unlock()
	var out []protocol.Frame
	for _, line := range bytes.Split(bytes.TrimSpace([]byte(data)), []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		f, err := protocol.Decode(line)
		if err != nil {
			t.Fatalf("decode written frame failed: %v (%s)", err, line)
		}
		out = append(out, f)
	}
	return out
}

// reqLines 是预置请求行源；读完后阻塞直到 done 关闭，再返回 io.EOF。
// 这样连接在处理 turn 期间保持存活，订阅不会被 defer 清理。
type reqLines struct {
	lines []string
	idx   int
	done  chan struct{}
}

func (r *reqLines) ReadLine() ([]byte, error) {
	if r.idx < len(r.lines) {
		line := r.lines[r.idx]
		r.idx++
		return []byte(line), nil
	}
	if r.done != nil {
		<-r.done
		r.done = nil
	}
	return nil, io.EOF
}

func TestM2TurnFlow(t *testing.T) {
	caps := protocol.CapabilitySet{Threads: true, Turns: true, Events: true, Config: true}
	s := NewServer(Config{IdleTimeout: 0, ServerName: "harnessd", Version: "0.1"}, caps, nil)
	s.SetRunner(&engine.FakeRunner{Chunks: []string{"hel", "lo"}})

	th, _ := s.store.CreateThread("", "m", "medium", "default", nil)

	initReq := map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize",
		"params": map[string]any{"protocol_version": 1}}
	subReq := map[string]any{"jsonrpc": "2.0", "id": 2, "method": "event.subscribe",
		"params": map[string]any{"thread_id": th.ID, "after_cursor": 0}}
	turnReq := map[string]any{"jsonrpc": "2.0", "id": 3, "method": "turn.start",
		"params": map[string]any{"thread_id": th.ID, "input": "hi", "client_message_id": "cm_1"}}

	done := make(chan struct{})
	src := &reqLines{lines: []string{toJSON(initReq), toJSON(subReq), toJSON(turnReq)}, done: done}
	sink := &memSink{}
	conn := NewJSONLConn(src, sink)
	// HandleConn 在请求读完后阻塞在 done；开一个 goroutine 等 turn.completed 后关闭 done。
	handled := make(chan struct{})
	go func() {
		_ = s.HandleConn("conn-1", conn)
		close(handled)
	}()
	// 轮询 sink 直到出现 turn.completed 通知。
	deadline := time.Now().Add(2 * time.Second)
	for {
		sink.mu.Lock()
		text := sink.buf.String()
		sink.mu.Unlock()
		if strings.Contains(text, `"method":"turn.completed"`) || time.Now().After(deadline) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	close(done)
	<-handled

	frames := sink.decodeFrames(t)
	var notifMethods []string
	for _, f := range frames {
		if f.Kind == protocol.KindNotification {
			notifMethods = append(notifMethods, f.Notification.Method)
		}
	}
	want := []string{
		"item/completed", "thread.state", "turn.started", "item/started",
		"item/delta", "item/delta",
		"item/completed", "thread.state", "turn.completed",
	}
	if !sliceEqual(notifMethods, want) {
		t.Fatalf("notifications = %v, want %v", notifMethods, want)
	}
	// 首个通知 item/completed 必须是用户消息（发送后本人立即可见，不必等刷新回放）。
	var firstNotif protocol.Frame
	for _, f := range frames {
		if f.Kind == protocol.KindNotification {
			firstNotif = f
			break
		}
	}
	var firstParams struct {
		Item engine.Item `json:"item"`
	}
	if err := json.Unmarshal(firstNotif.Notification.Params, &firstParams); err != nil {
		t.Fatalf("unmarshal first notification: %v", err)
	}
	if firstParams.Item.Type != "user_message" || firstParams.Item.Payload["text"] != "hi" {
		t.Fatalf("first item = %+v, want user_message text=hi", firstParams.Item)
	}

	last := frames[len(frames)-1]
	if last.Kind != protocol.KindNotification || last.Notification.Method != "turn.completed" {
		t.Fatalf("last frame = %+v", last)
	}
	var payload map[string]any
	_ = json.Unmarshal(last.Notification.Params, &payload)
	if payload["finish_reason"] != "completed" {
		t.Fatalf("finish_reason = %v, want completed", payload["finish_reason"])
	}
}

func toJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func sliceEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
