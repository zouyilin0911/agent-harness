// Package sub 提供同步子 agent：独立 memory、独立事件子树与预算切块。
package sub

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"

	"github.com/zouyilin0911/agent-harness/internal/event"
	"github.com/zouyilin0911/agent-harness/internal/llm"
	"github.com/zouyilin0911/agent-harness/internal/loop"
	"github.com/zouyilin0911/agent-harness/internal/memory"
	"github.com/zouyilin0911/agent-harness/internal/schema"
	"github.com/zouyilin0911/agent-harness/internal/tools"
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
	// EnvNotice 是会话级环境信息（cwd / platform / date），注入首条 user 消息，
	// 与主 agent 一致：SystemPrompt 是跨会话共享的前缀，里面不能有随会话变化的值。
	EnvNotice   string
	Provider    llm.Provider
	Bus         *event.Bus
	Tools       *tools.Registry // 调用方保证已移除 spawn_agent
	Temperature float64
	// MaxSteps <= 0 时用 loop 的默认步数（12）；MaxTokens <= 0 表示不限预算
	// （loop 的语义：0 = 不限，负数归零）。父 agent 要"切一半预算"时显式传值。
	MaxSteps  int
	MaxTokens int
	// 以下为可选项，零值使用 loop 的默认值。
	ContextLimit      int
	CompactAtTokens   int
	CompactThreshold  float64
	CompactKeepRecent int
	ToolResultChars   int
	ServerTools       []llm.ServerTool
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
		err := errors.New("sub: child must not expose spawn_agent")
		return Result{
			AgentID:      agentID,
			Summary:      truncateResultSummary(err.Error()),
			FinishReason: "config error",
			Err:          err,
		}
	}

	engine, err := loop.New(loop.Options{
		RunID:             cfg.RunID,
		AgentID:           agentID,
		ParentAgentID:     parent,
		Model:             cfg.Provider.Name(),
		SystemPrompt:      cfg.SystemPrompt,
		EnvNotice:         cfg.EnvNotice,
		Provider:          cfg.Provider,
		Tools:             cfg.Tools,
		Memory:            memory.NewMemStore(),
		Bus:               cfg.Bus,
		MaxSteps:          cfg.MaxSteps,
		MaxTokens:         cfg.MaxTokens,
		ContextLimit:      cfg.ContextLimit,
		CompactAtTokens:   cfg.CompactAtTokens,
		CompactThreshold:  cfg.CompactThreshold,
		CompactKeepRecent: cfg.CompactKeepRecent,
		ToolResultChars:   cfg.ToolResultChars,
		ServerTools:       cfg.ServerTools,
		Temperature:       cfg.Temperature,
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
		result.FinishReason = subFinishReason(runErr)
		if result.Summary == "" {
			result.Summary = runErr.Error()
		}
	}
	result.Summary = truncateResultSummary(result.Summary)
	return result
}

func subFinishReason(err error) string {
	switch {
	case errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded):
		return "canceled"
	case errors.Is(err, loop.ErrMaxSteps):
		return "max steps"
	case errors.Is(err, loop.ErrBudgetExceeded):
		return "token budget"
	default:
		return "failed"
	}
}

func truncateResultSummary(summary string) string {
	runes := []rune(summary)
	if len(runes) <= maxSummaryRunes {
		return summary
	}
	return string(runes[:maxSummaryRunes])
}
