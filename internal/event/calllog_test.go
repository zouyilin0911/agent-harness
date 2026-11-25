package event

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zouyilin0911/ai_agent/internal/schema"
)

func TestCallLogWritesApprovalDecision(t *testing.T) {
	path := filepath.Join(t.TempDir(), "calls.jsonl")
	sink, err := NewCallLogSink(path)
	if err != nil {
		t.Fatalf("NewCallLogSink: %v", err)
	}
	defer sink.Close()

	payload := []byte(`{"tool":"delete_file","category":"delete","level":"medium","scope":"workspace","targets":["/w/a"],"summary":"delete a?","allow":true,"grant":"session","decided_by":"human"}`)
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
		`"tool":"delete_file"`,
	} {
		if !strings.Contains(line, want) {
			t.Fatalf("approval line missing %s: %s", want, line)
		}
	}
}
