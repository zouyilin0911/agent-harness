// Package loop 实现 Agent 的 Turn 执行循环（ReAct 风格）。
package loop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/zouyilin0911/ai_agent/internal/event"
	"github.com/zouyilin0911/ai_agent/internal/llm"
	"github.com/zouyilin0911/ai_agent/internal/logx"
	"github.com/zouyilin0911/ai_agent/internal/memory"
	"github.com/zouyilin0911/ai_agent/internal/schema"
	"github.com/zouyilin0911/ai_agent/internal/tools"
)

// 类型化结束原因，供 sub 等调用方用 errors.Is 判断。
var (
	ErrMaxSteps       = errors.New("max steps reached")
	ErrBudgetExceeded = errors.New("token budget exceeded")
)

// Options 是 Engine 装配参数。
type Options struct {
	RunID            string
	AgentID          string
	ParentAgentID    string
	Model            string
	SystemPrompt     string
	Provider         llm.Provider
	Tools            *tools.Registry
	Memory           memory.Store
	Bus              *event.Bus
	MaxSteps         int
	MaxTokens        int
	Temperature      float64
	RequestMaxTokens int
}

// Result 是一次 Run 的结果摘要。
type Result struct {
	Output       string
	Steps        int
	ToolCalls    []string
	Usage        schema.Usage
	FinishReason string
	Duration     time.Duration
}

// Engine 执行单个任务。
type Engine struct {
	runID            string
	agentID          string
	parentAgentID    string
	model            string
	systemPrompt     string
	provider         llm.Provider
	tools            *tools.Registry
	memory           memory.Store
	bus              *event.Bus
	maxSteps         int
	maxTokens        int
	temperature      float64
	requestMaxTokens int
	emitErr          error
	runCtx           context.Context
	usageMu          sync.Mutex
	usage            schema.Usage
}

// New 创建 Engine 并校验必要依赖。
func New(opts Options) (*Engine, error) {
	if opts.RunID == "" {
		return nil, errors.New("loop: runID is required")
	}
	if opts.Provider == nil {
		return nil, errors.New("loop: provider is required")
	}
	if opts.Tools == nil {
		return nil, errors.New("loop: tools registry is required")
	}
	if opts.Memory == nil {
		return nil, errors.New("loop: memory store is required")
	}
	if opts.Bus == nil {
		return nil, errors.New("loop: event bus is required")
	}
	if opts.AgentID == "" {
		opts.AgentID = "main"
	}
	if opts.MaxSteps <= 0 {
		opts.MaxSteps = 12
	}
	if opts.MaxTokens <= 0 {
		opts.MaxTokens = 200000
	}
	return &Engine{
		runID:            opts.RunID,
		agentID:          opts.AgentID,
		parentAgentID:    opts.ParentAgentID,
		model:            opts.Model,
		systemPrompt:     opts.SystemPrompt,
		provider:         opts.Provider,
		tools:            opts.Tools,
		memory:           opts.Memory,
		bus:              opts.Bus,
		maxSteps:         opts.MaxSteps,
		maxTokens:        opts.MaxTokens,
		temperature:      opts.Temperature,
		requestMaxTokens: opts.RequestMaxTokens,
	}, nil
}

// Run 执行任务直到 finish、纯文本回复、步数上限、token 预算或错误。
func (e *Engine) Run(ctx context.Context, task string) (*Result, error) {
	result := &Result{}
	started := time.Now()
	defer func() { result.Duration = time.Since(started) }()
	e.emitErr = nil
	e.usageMu.Lock()
	e.usage = schema.Usage{}
	e.usageMu.Unlock()

	logCtx := logx.With(ctx, "run_id", e.runID, "agent_id", e.agentID)
	e.runCtx = logCtx
	logx.Infof(logCtx, "run started: model=%s max_steps=%d max_tokens=%d", e.model, e.maxSteps, e.maxTokens)

	e.emit(schema.KindRunStarted, map[string]any{
		"task":       task,
		"run_id":     e.runID,
		"agent_id":   e.agentID,
		"model":      e.model,
		"max_steps":  e.maxSteps,
		"max_tokens": e.maxTokens,
	})

	if err := ctx.Err(); err != nil {
		return e.fail(result, "canceled", fmt.Errorf("canceled: %w", err))
	}
	if err := e.memory.Append(ctx, schema.Message{Role: schema.RoleUser, Content: task}); err != nil {
		return e.fail(result, "memory error", fmt.Errorf("append user message failed: %w", err))
	}

	lastKey := ""
	repeats := 0

	for step := 1; step <= e.maxSteps; step++ {
		result.Steps = step
		if err := ctx.Err(); err != nil {
			return e.fail(result, "canceled", fmt.Errorf("canceled: %w", err))
		}
		if e.emitErr != nil {
			return e.fail(result, "event store failed", e.emitErr)
		}

		history, err := e.memory.Messages(ctx)
		if err != nil {
			return e.fail(result, "memory error", fmt.Errorf("read memory failed: %w", err))
		}
		messages := make([]schema.Message, 0, len(history)+1)
		if e.systemPrompt != "" {
			messages = append(messages, schema.Message{Role: schema.RoleSystem, Content: e.systemPrompt})
		}
		messages = append(messages, history...)

		specs := e.tools.Specs()
		estimatedTokens := 0
		for _, msg := range messages {
			estimatedTokens += memory.EstimateMessageTokens(msg)
		}
		e.emit(schema.KindLLMRequest, map[string]any{
			"step":             step,
			"model":            e.model,
			"provider":         e.provider.Name(),
			"message_count":    len(messages),
			"tool_count":       len(specs),
			"estimated_tokens": estimatedTokens,
		})

		resp, err := e.provider.Chat(ctx, llm.Request{
			Messages:    messages,
			Tools:       specs,
			Temperature: e.temperature,
			MaxTokens:   e.requestMaxTokens,
		})
		if err != nil {
			if ctx.Err() != nil {
				return e.fail(result, "canceled", fmt.Errorf("canceled: %w", ctx.Err()))
			}
			return e.fail(result, "llm error", fmt.Errorf("llm chat failed: %w", err))
		}
		if resp == nil {
			return e.fail(result, "llm error", errors.New("llm returned a nil response"))
		}

		result.Usage.Add(resp.Usage)
		e.setUsage(result.Usage)
		e.emit(schema.KindLLMResponse, map[string]any{
			"step":        step,
			"usage":       resp.Usage,
			"tool_calls":  len(resp.Message.ToolCalls),
			"content_len": len(resp.Message.Content),
		})

		assistant := resp.Message
		assistant.Role = schema.RoleAssistant
		if err := e.memory.Append(ctx, assistant); err != nil {
			return e.fail(result, "memory error", fmt.Errorf("append assistant message failed: %w", err))
		}
		if e.maxTokens > 0 && result.Usage.TotalTokens > e.maxTokens {
			return e.fail(result, "token budget exceeded", fmt.Errorf("token budget exceeded: used %d, limit %d: %w", result.Usage.TotalTokens, e.maxTokens, ErrBudgetExceeded))
		}

		if len(assistant.ToolCalls) == 0 {
			if strings.TrimSpace(assistant.Content) == "" {
				logx.Warnf(logCtx, "assistant returned empty content without tool calls")
			}
			if e.emitErr != nil {
				return e.fail(result, "event store failed", e.emitErr)
			}
			result.Output = assistant.Content
			result.FinishReason = "assistant"
			e.emitRunFinished(result)
			if e.emitErr != nil {
				return e.fail(result, "event store failed", e.emitErr)
			}
			logx.Infof(logCtx, "run finished: reason=assistant steps=%d total_tokens=%d", result.Steps, result.Usage.TotalTokens)
			return result, nil
		}

		for _, call := range assistant.ToolCalls {
			if err := ctx.Err(); err != nil {
				return e.fail(result, "canceled", fmt.Errorf("canceled: %w", err))
			}

			key, keyErr := toolCallKey(call)
			if keyErr != nil {
				return e.fail(result, "tool error", keyErr)
			}
			if key == lastKey {
				repeats++
			} else {
				lastKey = key
				repeats = 1
			}
			if repeats >= 3 {
				return e.fail(result, "stuck detected", fmt.Errorf("stuck detected: repeated tool call %q with identical arguments %d times", call.Name, repeats))
			}

			e.emit(schema.KindToolCall, map[string]any{
				"step":      step,
				"call_id":   call.ID,
				"tool":      call.Name,
				"arguments": call.Arguments,
			})
			toolResult := e.tools.Execute(ctx, call.Name, call.Arguments)
			result.ToolCalls = append(result.ToolCalls, call.Name)
			e.emit(schema.KindToolResult, map[string]any{
				"step":      step,
				"call_id":   call.ID,
				"tool":      call.Name,
				"content":   toolResult.Content,
				"is_error":  toolResult.IsError,
				"truncated": toolResult.Truncated,
			})

			if err := e.memory.Append(ctx, schema.Message{
				Role:       schema.RoleTool,
				Content:    toolResult.Content,
				ToolCallID: call.ID,
				Name:       call.Name,
			}); err != nil {
				return e.fail(result, "memory error", fmt.Errorf("append tool message failed: %w", err))
			}

			if call.Name == tools.FinishToolName {
				result.Output = toolResult.Content
				result.FinishReason = "finish"
				if e.emitErr != nil {
					return e.fail(result, "event store failed", e.emitErr)
				}
				e.emitRunFinished(result)
				if e.emitErr != nil {
					return e.fail(result, "event store failed", e.emitErr)
				}
				logx.Infof(logCtx, "run finished: reason=finish steps=%d tool_calls=%d total_tokens=%d", result.Steps, len(result.ToolCalls), result.Usage.TotalTokens)
				return result, nil
			}
		}

		if err := ctx.Err(); err != nil {
			return e.fail(result, "canceled", fmt.Errorf("canceled: %w", err))
		}
		if e.emitErr != nil {
			return e.fail(result, "event store failed", e.emitErr)
		}
	}

	return e.fail(result, "max steps reached", fmt.Errorf("max steps reached: %d: %w", e.maxSteps, ErrMaxSteps))
}

// Usage 返回当前 run 已累计的 token 用量，供 spawn 子 agent 时计算预算。
func (e *Engine) Usage() schema.Usage {
	e.usageMu.Lock()
	defer e.usageMu.Unlock()
	return e.usage
}

// RemainingTokens 返回当前 run 的剩余 token 预算。
func (e *Engine) RemainingTokens() int {
	e.usageMu.Lock()
	defer e.usageMu.Unlock()
	remaining := e.maxTokens - e.usage.TotalTokens
	if remaining < 0 {
		return 0
	}
	return remaining
}

func (e *Engine) setUsage(usage schema.Usage) {
	e.usageMu.Lock()
	e.usage = usage
	e.usageMu.Unlock()
}

func (e *Engine) emitRunFinished(result *Result) {
	e.emit(schema.KindRunFinished, map[string]any{
		"run_id":        e.runID,
		"summary":       result.Output,
		"steps":         result.Steps,
		"tool_calls":    result.ToolCalls,
		"usage":         result.Usage,
		"finish_reason": result.FinishReason,
	})
}

func (e *Engine) fail(result *Result, label string, cause error) (*Result, error) {
	result.FinishReason = label
	data := map[string]any{"error": label}
	if cause != nil {
		data["detail"] = cause.Error()
	}
	e.emit(schema.KindRunError, data)
	if cause == nil {
		cause = errors.New(label)
	}
	return result, cause
}

func (e *Engine) emit(kind schema.EventKind, data any) {
	if e.bus == nil {
		return
	}
	ev := schema.Event{
		RunID:         e.runID,
		AgentID:       e.agentID,
		ParentAgentID: e.parentAgentID,
		Kind:          kind,
		Data:          schema.MarshalData(data),
	}
	if err := e.bus.Emit(ev); err != nil {
		if e.emitErr == nil {
			e.emitErr = err
		}
		logCtx := e.runCtx
		if logCtx == nil {
			logCtx = context.Background()
		}
		logx.Errorf(logCtx, "emit %s failed: %v", kind, err)
	}
}

func toolCallKey(call schema.ToolCall) (string, error) {
	args, err := json.Marshal(call.Arguments)
	if err != nil {
		return "", fmt.Errorf("encode tool arguments failed: %w", err)
	}
	return call.Name + "\x00" + string(args), nil
}
