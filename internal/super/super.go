// Package super 提供 DAG 计划编排：planner 产计划，scheduler 跑任务，最后做确定性汇总。
package super

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/zouyilin0911/ai_agent/internal/board"
	"github.com/zouyilin0911/ai_agent/internal/event"
	"github.com/zouyilin0911/ai_agent/internal/sched"
	"github.com/zouyilin0911/ai_agent/internal/sub"
)

// PlanStep 是 planner 产出的一步计划。
type PlanStep struct {
	ID        string   `json:"id"`
	Subject   string   `json:"subject"`
	Prompt    string   `json:"prompt"`
	BlockedBy []string `json:"blocked_by,omitempty"`
}

// Planner 把用户任务拆成 DAG 计划。
type Planner func(ctx context.Context, task string) ([]PlanStep, error)

// TaskRunner 执行单个 DAG 任务；in 为已完成前驱的结果。
type TaskRunner func(ctx context.Context, t board.Task, in map[board.TaskID]any) (any, error)

// Orchestrator 串联 planner、sched 与最终汇总。
type Orchestrator struct {
	Planner    Planner
	TaskRunner TaskRunner
	Bus        *event.Bus
	RunID      string
	AgentID    string
}

// Run 执行完整 DAG 并返回确定性汇总。
func (o *Orchestrator) Run(ctx context.Context, task string) (string, error) {
	if o.Planner == nil {
		return "", errors.New("super: planner is required")
	}
	if o.TaskRunner == nil {
		return "", errors.New("super: task runner is required")
	}
	steps, err := o.Planner(ctx, task)
	if err != nil {
		return "", fmt.Errorf("super: plan failed: %w", err)
	}
	if len(steps) == 0 {
		return "", errors.New("super: planner returned no steps")
	}

	seen := make(map[string]bool, len(steps))
	b := board.New()
	for _, step := range steps {
		if strings.TrimSpace(step.ID) == "" {
			return "", errors.New("super: plan step id must not be empty")
		}
		if seen[step.ID] {
			return "", fmt.Errorf("super: duplicate plan step id %q", step.ID)
		}
		seen[step.ID] = true
		blockedBy := make([]board.TaskID, 0, len(step.BlockedBy))
		for _, id := range step.BlockedBy {
			blockedBy = append(blockedBy, board.TaskID(id))
		}
		subject := step.Subject
		if subject == "" {
			subject = step.ID
		}
		if err := b.Add(board.Task{
			ID:        board.TaskID(step.ID),
			Subject:   subject,
			Prompt:    step.Prompt,
			BlockedBy: blockedBy,
		}); err != nil {
			return "", fmt.Errorf("super: add task %q failed: %w", step.ID, err)
		}
	}

	scheduler := &sched.Scheduler{
		Bus:     o.Bus,
		RunID:   o.RunID,
		AgentID: o.AgentID,
	}
	results, err := scheduler.Run(ctx, b, sched.Runner(o.TaskRunner))
	if err != nil {
		return "", fmt.Errorf("super: schedule failed: %w", err)
	}
	if !b.Settled() {
		return "", errors.New("super: board did not settle")
	}
	for _, task := range b.Tasks() {
		if task.Status != board.Completed {
			return "", fmt.Errorf("super: task %q finished with status %s", task.ID, task.Status)
		}
	}
	return summarize(steps, results)
}

func summarize(steps []PlanStep, results map[board.TaskID]any) (string, error) {
	ordered := append([]PlanStep(nil), steps...)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].ID < ordered[j].ID })
	var b strings.Builder
	b.WriteString("## summary\n")
	for _, step := range ordered {
		result, ok := results[board.TaskID(step.ID)]
		if !ok {
			return "", fmt.Errorf("super: missing result for task %q", step.ID)
		}
		subject := step.Subject
		if subject == "" {
			subject = step.ID
		}
		b.WriteString("\n### ")
		b.WriteString(subject)
		b.WriteString(" [")
		b.WriteString(step.ID)
		b.WriteString("]\n")
		b.WriteString(truncate(extractSummary(result), 600))
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n"), nil
}

func extractSummary(value any) string {
	switch result := value.(type) {
	case sub.Result:
		return result.Summary
	case *sub.Result:
		if result == nil {
			return ""
		}
		return result.Summary
	case string:
		return result
	case nil:
		return ""
	default:
		return fmt.Sprint(value)
	}
}

func truncate(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit])
}
