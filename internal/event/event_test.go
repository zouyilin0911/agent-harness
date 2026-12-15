package event

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/zouyilin0911/agent-harness/internal/schema"
)

func TestReplayIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "runs", "run-1", "events.jsonl")
	sink, err := NewJSONLSink(path)
	if err != nil {
		t.Fatalf("NewJSONLSink: %v", err)
	}
	bus := NewBus()
	bus.AddSink(sink)

	kinds := []schema.EventKind{
		schema.KindRunStarted,
		schema.KindLLMRequest,
		schema.KindRunFinished,
	}
	for i, kind := range kinds {
		if err := bus.Emit(schema.Event{
			RunID:   "run-1",
			AgentID: "main",
			Kind:    kind,
			Data:    schema.MarshalData(map[string]any{"index": i}),
		}); err != nil {
			t.Fatalf("Emit %d: %v", i, err)
		}
	}
	if err := bus.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	first, err := Replay(path)
	if err != nil {
		t.Fatalf("Replay first: %v", err)
	}
	if len(first) != 3 {
		t.Fatalf("事件数 = %d，期望 3", len(first))
	}
	for i, ev := range first {
		if ev.Seq != int64(i+1) {
			t.Errorf("第 %d 条 Seq = %d，期望 %d", i, ev.Seq, i+1)
		}
		if ev.Kind != kinds[i] {
			t.Errorf("第 %d 条 Kind = %s，期望 %s", i, ev.Kind, kinds[i])
		}
		if ev.RunID != "run-1" || ev.AgentID != "main" {
			t.Errorf("第 %d 条归属字段错误: %+v", i, ev)
		}
		if ev.Time.IsZero() {
			t.Errorf("第 %d 条缺少 Time", i)
		}
	}

	second, err := Replay(path)
	if err != nil {
		t.Fatalf("Replay second: %v", err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("重复 Replay 结果不一致")
	}
}

func TestReplayRejectsSeqGap(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	content := `{"run_id":"r","agent_id":"a","seq":1,"kind":"run.started","time":"2026-01-01T00:00:00Z"}` + "\n" +
		`{"run_id":"r","agent_id":"a","seq":3,"kind":"run.finished","time":"2026-01-01T00:00:01Z"}` + "\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if _, err := Replay(path); err == nil {
		t.Fatal("Seq 不连续时 Replay 应返回错误")
	}
}
