package super

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/zouyilin0911/agent-harness/internal/board"
	"github.com/zouyilin0911/agent-harness/internal/sub"
)

func TestOrchestratorRunsDAGAndSummarizesFanIn(t *testing.T) {
	planner := func(context.Context, string) ([]PlanStep, error) {
		return []PlanStep{
			{ID: "C", Subject: "subject-c", Prompt: "write result", BlockedBy: []string{"A", "B"}},
			{ID: "A", Subject: "subject-a", Prompt: "list workspace"},
			{ID: "B", Subject: "subject-b", Prompt: "write hello"},
		}, nil
	}
	var (
		mu     sync.Mutex
		inputs = make(map[board.TaskID]map[board.TaskID]any)
	)
	runner := func(_ context.Context, task board.Task, in map[board.TaskID]any) (any, error) {
		mu.Lock()
		copied := make(map[board.TaskID]any, len(in))
		for id, value := range in {
			copied[id] = value
		}
		inputs[task.ID] = copied
		mu.Unlock()
		return sub.Result{Summary: "summary-" + string(task.ID)}, nil
	}
	o := &Orchestrator{
		Planner:    planner,
		TaskRunner: runner,
		RunID:      "run-super",
		AgentID:    "main",
	}
	output, err := o.Run(context.Background(), "build a demo")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !strings.Contains(output, "## summary") {
		t.Fatalf("output missing summary header: %q", output)
	}
	for _, subject := range []string{"subject-a", "subject-b", "subject-c"} {
		if !strings.Contains(output, subject) {
			t.Fatalf("output missing %q: %s", subject, output)
		}
	}
	ia := strings.Index(output, "subject-a")
	ib := strings.Index(output, "subject-b")
	ic := strings.Index(output, "subject-c")
	if !(ia < ib && ib < ic) {
		t.Fatalf("summary order is not A,B,C: %q", output)
	}
	mu.Lock()
	fanIn := inputs["C"]
	mu.Unlock()
	if len(fanIn) != 2 {
		t.Fatalf("fan-in C received %d inputs, want 2", len(fanIn))
	}
	if _, ok := fanIn["A"]; !ok {
		t.Fatal("fan-in C missing A result")
	}
	if _, ok := fanIn["B"]; !ok {
		t.Fatal("fan-in C missing B result")
	}
	if len(inputs["A"]) != 0 {
		t.Fatalf("root A should receive empty input, got %v", inputs["A"])
	}
}

func TestOrchestratorPlannerErrors(t *testing.T) {
	o := &Orchestrator{
		Planner: func(context.Context, string) ([]PlanStep, error) {
			return nil, errors.New("planner boom")
		},
		TaskRunner: func(context.Context, board.Task, map[board.TaskID]any) (any, error) {
			return nil, nil
		},
	}
	if _, err := o.Run(context.Background(), "x"); err == nil {
		t.Fatal("expected planner error")
	}

	o.Planner = func(context.Context, string) ([]PlanStep, error) { return nil, nil }
	if _, err := o.Run(context.Background(), "x"); err == nil {
		t.Fatal("expected empty plan error")
	}
}
