package super

import (
	"context"
	"strings"
	"testing"

	"github.com/zouyilin0911/agent-harness/internal/board"
	"github.com/zouyilin0911/agent-harness/internal/sub"
)

func noopRunner() TaskRunner {
	return func(context.Context, board.Task, map[board.TaskID]any) (any, error) {
		return sub.Result{Summary: "ok"}, nil
	}
}

// 引用不存在的依赖要在编排层就报错，并指出是哪一步写错的，
// 而不是拖到 sched 的 b.Validate 说 "edge source ... does not exist"。
func TestOrchestratorRejectsUnknownBlockedBy(t *testing.T) {
	o := &Orchestrator{
		Planner: func(context.Context, string) ([]PlanStep, error) {
			return []PlanStep{
				{ID: "A"},
				{ID: "B", BlockedBy: []string{"A", "ghost"}},
			}, nil
		},
		TaskRunner: noopRunner(),
	}
	_, err := o.Run(context.Background(), "task")
	if err == nil || !strings.Contains(err.Error(), `step "B"`) || !strings.Contains(err.Error(), `"ghost"`) {
		t.Fatalf("err = %v, want a step-scoped unknown-dependency error", err)
	}
}

func TestOrchestratorRejectsSelfDependency(t *testing.T) {
	o := &Orchestrator{
		Planner: func(context.Context, string) ([]PlanStep, error) {
			return []PlanStep{{ID: "A", BlockedBy: []string{"A"}}}, nil
		},
		TaskRunner: noopRunner(),
	}
	_, err := o.Run(context.Background(), "task")
	if err == nil || !strings.Contains(err.Error(), "depends on itself") {
		t.Fatalf("err = %v, want a self-dependency error", err)
	}
}

// 子 agent 摘要里的围栏与 HTML 不能破坏外层 markdown。
func TestSummarizeFencesChildOutput(t *testing.T) {
	steps := []PlanStep{{ID: "A", Subject: "one"}, {ID: "B", Subject: "two"}}
	results := map[board.TaskID]any{
		"A": sub.Result{Summary: "text with ``` inside\n```go\nfunc x() {}\n```"},
		"B": sub.Result{Summary: "<script>alert(1)</script>"},
	}
	out, err := summarize(steps, results)
	if err != nil {
		t.Fatalf("summarize: %v", err)
	}

	// 含 ``` 的摘要必须用更长的围栏包住，否则内部围栏会提前闭合。
	if !strings.Contains(out, "````\ntext with ``` inside") {
		t.Fatalf("inner fence not neutralised:/n%s", out)
	}
	// HTML 摘要也必须在代码块里，否则会被当成标记渲染。
	if !strings.Contains(out, "```\n<script>alert(1)</script>\n```") {
		t.Fatalf("html summary not fenced:/n%s", out)
	}
}

func TestFenceSummaryGrowsWithContent(t *testing.T) {
	cases := map[string]string{
		"plain":     "```\nplain\n```",
		"with ```":  "````\nwith ```\n````",
		"with ````": "`````\nwith ````\n`````",
	}
	for summary, want := range cases {
		if got := fenceSummary(summary); got != want {
			t.Fatalf("fenceSummary(%q) =\n%q\nwant\n%q", summary, got, want)
		}
	}
	if got := fenceSummary("   "); !strings.Contains(got, "(empty)") {
		t.Fatalf("empty summary = %q", got)
	}
}
