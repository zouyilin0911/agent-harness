// Package super 提供 DAG 计划编排：planner 产计划，scheduler 跑任务，最后做确定性汇总。
package super

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/zouyilin0911/agent-harness/internal/board"
	"github.com/zouyilin0911/agent-harness/internal/event"
	"github.com/zouyilin0911/agent-harness/internal/sched"
	"github.com/zouyilin0911/agent-harness/internal/sub"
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

	// board.Add 允许前向声明，所以"依赖了不存在的 step"不会在这里报错，
	// 要拖到 sched 的 b.Validate 才说 "edge source ... does not exist"，
	// 而且不带是哪一步写错的上下文。自定义 planner 常常绕过 parsePlan，
	// 所以引用完整性在这里统一校验一次，报错直接指向 step.id。
	for _, step := range steps {
		for _, dep := range step.BlockedBy {
			if dep == step.ID {
				return "", fmt.Errorf("super: step %q depends on itself", step.ID)
			}
			if !seen[dep] {
				return "", fmt.Errorf("super: step %q blocked_by unknown step %q", step.ID, dep)
			}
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
		b.WriteString(fenceSummary(truncate(extractSummary(result), 600)))
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n"), nil
}

// fenceSummary 把子 agent 摘要包进代码块，围栏长度取内容里最长反引号串 +1（至少 3）。
//
// 目的：摘要里的 ``` 无法提前闭合围栏，HTML 标签也不会被当成标记渲染。
// 只加围栏、不改写内容——改内容会让"模型当时到底说了什么"失真。
func fenceSummary(summary string) string {
	summary = strings.TrimSpace(summary)
	if summary == "" {
		return "```\n(empty)\n```"
	}
	fence := strings.Repeat("`", maxBacktickRun(summary)+1)
	if len(fence) < 3 {
		fence = "```"
	}
	return fence + "\n" + summary + "\n" + fence
}

// maxBacktickRun 返回内容中最长的连续反引号个数。
func maxBacktickRun(s string) int {
	longest, run := 0, 0
	for _, r := range s {
		if r == '`' {
			run++
			if run > longest {
				longest = run
			}
			continue
		}
		run = 0
	}
	return longest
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
