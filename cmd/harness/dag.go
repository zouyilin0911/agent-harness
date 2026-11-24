package main

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/zouyilin0911/ai_agent/internal/board"
	"github.com/zouyilin0911/ai_agent/internal/event"
	"github.com/zouyilin0911/ai_agent/internal/llm"
	"github.com/zouyilin0911/ai_agent/internal/logx"
	"github.com/zouyilin0911/ai_agent/internal/schema"
	"github.com/zouyilin0911/ai_agent/internal/sub"
	"github.com/zouyilin0911/ai_agent/internal/super"
	"github.com/zouyilin0911/ai_agent/internal/tools"
)

// runDAGMode 走 super.Orchestrator：planner 产计划，每个计划节点跑一个 sub agent。
func runDAGMode(
	ctx context.Context,
	bus *event.Bus,
	runID string,
	task string,
	model string,
	workDir string,
	provider llm.Provider,
	registry *tools.Registry,
	maxSteps int,
	maxTokens int,
	fake bool,
	logCtx context.Context,
	skillSection string,
) (string, error) {
	planner := fakePlanner()
	if !fake {
		planner = llmPlanner(provider, model)
	}
	plannedTasks := 0
	countingPlanner := func(ctx context.Context, task string) ([]super.PlanStep, error) {
		steps, err := planner(ctx, task)
		if err == nil {
			plannedTasks = len(steps)
		}
		return steps, err
	}

	childTools := registry.Without(tools.SpawnAgentToolName)
	// 子 agent 与主编排共享同一预算口径：DAG 模式下主循环不自己跑模型，
	// 步数预算应完整下放给子 agent，而不是减半（减半会导致"写了文件还要自校验"的任务超步数）。
	childSteps := maxSteps
	if childSteps <= 0 {
		childSteps = 12
	}
	emit := func(kind schema.EventKind, data map[string]any) {
		if err := bus.Emit(schema.Event{
			RunID:   runID,
			AgentID: "main",
			Kind:    kind,
			Data:    schema.MarshalData(data),
		}); err != nil {
			logx.Errorf(logCtx, "emit %s failed: %v", kind, err)
		}
	}

	runner := func(ctx context.Context, t board.Task, in map[board.TaskID]any) (any, error) {
		budget := maxTokens
		if plannedTasks > 0 {
			budget = maxTokens / plannedTasks
		}
		if budget <= 0 {
			budget = 1
		}
		childID := sub.NextAgentID("main")
		upstream := formatUpstream(in)
		prompt := t.Prompt
		if upstream != "" {
			prompt += "\n\nupstream results:\n" + upstream
		}
		emit(schema.KindAgentSpawned, map[string]any{
			"child_agent_id": childID,
			"task_id":        string(t.ID),
			"subject":        t.Subject,
			"max_steps":      childSteps,
			"max_tokens":     budget,
		})

		childProvider := provider
		if fake {
			summary := fmt.Sprintf("fake sub-agent result for %s: %s", t.ID, t.Subject)
			childProvider = llm.NewFakeProvider(llm.Response{Message: schema.Message{
				Role: schema.RoleAssistant,
				ToolCalls: []schema.ToolCall{
					{ID: "call-1", Name: tools.FinishToolName, Arguments: map[string]any{"summary": summary}},
				},
			}})
		}
		childPrompt := fmt.Sprintf("you are a sub-agent for task %s (%s) running in %s. use the provided tools, then call finish with a concise summary. all file paths are relative to the working directory and must not escape it.", t.ID, t.Subject, workDir)
		if skillSection != "" {
			childPrompt += "\n\n" + skillSection
		}
		result := sub.Run(ctx, sub.Config{
			RunID:         runID,
			ParentAgentID: "main",
			AgentID:       childID,
			SystemPrompt:  childPrompt,
			Provider:      childProvider,
			Bus:           bus,
			Tools:         childTools,
			MaxSteps:      childSteps,
			MaxTokens:     budget,
		}, prompt)

		finished := map[string]any{
			"child_agent_id": childID,
			"task_id":        string(t.ID),
			"steps":          result.Steps,
			"usage":          result.Usage,
			"finish_reason":  result.FinishReason,
		}
		if result.Err != nil {
			finished["error"] = result.Err.Error()
		}
		emit(schema.KindAgentFinished, finished)
		if result.Err != nil {
			return nil, fmt.Errorf("task %s failed: %w", t.ID, result.Err)
		}
		return result, nil
	}

	orchestrator := &super.Orchestrator{
		Planner:    countingPlanner,
		TaskRunner: runner,
		Bus:        bus,
		RunID:      runID,
		AgentID:    "main",
	}
	return orchestrator.Run(ctx, task)
}

func formatUpstream(in map[board.TaskID]any) string {
	if len(in) == 0 {
		return ""
	}
	ids := make([]board.TaskID, 0, len(in))
	for id := range in {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	var b strings.Builder
	for _, id := range ids {
		fmt.Fprintf(&b, "- %s: %s\n", id, dagSummary(in[id]))
	}
	return strings.TrimRight(b.String(), "\n")
}

func dagSummary(value any) string {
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
	default:
		return fmt.Sprint(value)
	}
}
