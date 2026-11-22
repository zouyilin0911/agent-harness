// Package sub 提供同步子 agent：独立 memory、独立事件子树与预算切块。
package sub

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/zouyilin0911/ai_agent/internal/event"
	"github.com/zouyilin0911/ai_agent/internal/llm"
	"github.com/zouyilin0911/ai_agent/internal/loop"
	"github.com/zouyilin0911/ai_agent/internal/memory"
	"github.com/zouyilin0911/ai_agent/internal/schema"
	"github.com/zouyilin0911/ai_agent/internal/tools"
)

const maxSummaryRunes = 2000

var agentSeq atomic.Uint64

// Config 是子 agent 的装配参数。
type Config struct {
	RunID         string
	ParentAgentID string
	// AgentID 可由调用方预先生成，便于在 agent.spawned 事件中使用；为空时自动生成。
	AgentID      string
	SystemPrompt string
	Provider     llm.Provider
	Bus          *event.Bus
	Tools        *tools.Registry // 调用方保证已移除 spawn_agent
	Temperature  float64
	MaxSteps     int
	MaxTokens    int
}

// Result 是子 agent 的结构化回传。
type Result struct {
	AgentID      string
	Summary      string
	Steps        int
	ToolCalls    []string
	Usage        schema.Usage
	FinishReason string
	Paths        []string // 暂留空，B4 接 artifact
	Err          error
}

// NextAgentID 生成同一父 agent 下唯一的子 agent ID。
func NextAgentID(parent string) string {
	if parent == "" {
		parent = "main"
	}
	seq := agentSeq.Add(1)
	return fmt.Sprintf("%s/sub-%d", parent, seq)
}

// Run 同步执行一个子 agent，失败不 panic，统一通过 Result.Err 回传。
func Run(ctx context.Context, cfg Config, task string) Result {
	parent := cfg.ParentAgentID
	if parent == "" {
		parent = "main"
	}
	agentID := cfg.AgentID
	if agentID == "" {
		agentID = NextAgentID(parent)
	}
	result := Result{AgentID: agentID, FinishReason: "failed"}
	fail := func(err error) Result {
		result.Err = err
		result.Summary = truncateResultSummary(err.Error())
		return result
	}
	if cfg.RunID == "" {
		return fail(errors.New("sub: runID is required"))
	}
	if cfg.Provider == nil {
		return fail(errors.New("sub: provider is required"))
	}
	if cfg.Bus == nil {
		return fail(errors.New("sub: event bus is required"))
	}
	if cfg.Tools == nil {
		return fail(errors.New("sub: tools registry is required"))
	}
	if _, ok := cfg.Tools.Get(tools.SpawnAgentToolName); ok {
		return Result{
			AgentID:      agentID,
			FinishReason: "config error",
			Err:          errors.New("sub: child must not expose spawn_agent"),
		}
	}

	engine, err := loop.New(loop.Options{
		RunID:         cfg.RunID,
		AgentID:       agentID,
		ParentAgentID: parent,
		Model:         cfg.Provider.Name(),
		SystemPrompt:  cfg.SystemPrompt,
		Provider:      cfg.Provider,
		Tools:         cfg.Tools,
		Memory:        memory.NewMemStore(),
		Bus:           cfg.Bus,
		MaxSteps:      cfg.MaxSteps,
		MaxTokens:     cfg.MaxTokens,
		Temperature:   cfg.Temperature,
	})
	if err != nil {
		return fail(err)
	}

	runResult, runErr := engine.Run(ctx, task)
	if runResult != nil {
		result.Steps = runResult.Steps
		result.ToolCalls = append([]string(nil), runResult.ToolCalls...)
		result.Usage = runResult.Usage
		result.Summary = runResult.Output
		result.FinishReason = runResult.FinishReason
	}
	result.Err = runErr
	if runErr != nil {
		result.FinishReason = subFinishReason(runResult, runErr, ctx)
		if result.Summary == "" {
			result.Summary = runErr.Error()
		}
	}
	result.Summary = truncateResultSummary(result.Summary)
	return result
}

func subFinishReason(runResult *loop.Result, err error, ctx context.Context) string {
	reason := ""
	if runResult != nil {
		reason = runResult.FinishReason
	}
	if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || strings.Contains(reason, "canceled") {
		return "canceled"
	}
	if strings.Contains(reason, "max steps") || strings.Contains(reason, "token budget") {
		return reason
	}
	return "failed"
}

func truncateResultSummary(summary string) string {
	runes := []rune(summary)
	if len(runes) <= maxSummaryRunes {
		return summary
	}
	return string(runes[:maxSummaryRunes])
}
