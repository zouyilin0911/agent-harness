package event

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zouyilin0911/agent-harness/internal/schema"
)

func TestCallLogWritesApprovalDecision(t *testing.T) {
	path := filepath.Join(t.TempDir(), "calls.jsonl")
	sink, err := NewCallLogSink(path)
	if err != nil {
		t.Fatalf("NewCallLogSink: %v", err)
	}
	defer sink.Close()

	payload := []byte(`{"tool":"delete","category":"delete","level":"medium","scope":"workspace","targets":["/w/a"],"summary":"delete a?","allow":true,"grant":"session","decided_by":"human"}`)
	if err := sink.Emit(schema.Event{
		RunID:   "run-1",
		AgentID: "main",
		Kind:    schema.KindApprovalDecision,
		Time:    time.Now(),
		Data:    payload,
	}); err != nil {
		t.Fatalf("Emit: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	line := strings.TrimSpace(string(data))
	for _, want := range []string{
		`"kind":"approval.decision"`,
		`"decided_by":"human"`,
		`"allow":true`,
		`"grant":"session"`,
		`"tool":"delete"`,
	} {
		if !strings.Contains(line, want) {
			t.Fatalf("approval line missing %s: %s", want, line)
		}
	}
}

func TestCallLogSinkWithThreadWritesThreadID(t *testing.T) {
	path := filepath.Join(t.TempDir(), "calls.jsonl")
	sink, err := NewCallLogSinkWithThread(path, "th_group_test")
	if err != nil {
		t.Fatal(err)
	}
	defer sink.Close()
	payload := []byte(`{"tool":"delete","allow":true,"decided_by":"human"}`)
	if err := sink.Emit(schema.Event{
		RunID: "tu_1", AgentID: "main", Kind: schema.KindApprovalDecision,
		Time: time.Now(), Data: payload,
	}); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), `"thread_id":"th_group_test"`) {
		t.Fatalf("thread_id not written: %s", data)
	}
}
