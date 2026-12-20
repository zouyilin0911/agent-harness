// Package loop 实现 Agent 的 Turn 执行循环（ReAct 风格）。
package loop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/zouyilin0911/agent-harness/internal/blob"
	"github.com/zouyilin0911/agent-harness/internal/event"
	"github.com/zouyilin0911/agent-harness/internal/llm"
	"github.com/zouyilin0911/agent-harness/internal/logx"
	"github.com/zouyilin0911/agent-harness/internal/memory"
	"github.com/zouyilin0911/agent-harness/internal/schema"
	"github.com/zouyilin0911/agent-harness/internal/tools"
)

// 类型化结束原因，供 sub 等调用方用 errors.Is 判断。
var (
	ErrMaxSteps       = errors.New("max steps reached")
	ErrBudgetExceeded = errors.New("token budget exceeded")
)

// Options 是 Engine 装配参数。
type Options struct {
	RunID         string
	AgentID       string
	ParentAgentID string
	Model         string
	SystemPrompt  string
	// EnvNotice 是会话级环境信息（工作目录、平台、日期），只在会话的第一条
	// user 消息里注入一次，**不能**放进 SystemPrompt：SystemPrompt 是所有会话
	// 共享的前缀，里面只要有随会话变化的值（cwd），跨会话就永远无法命中缓存。
	EnvNotice string
	Provider  llm.Provider
	Tools     *tools.Registry
	Memory    memory.Store
	Bus       *event.Bus
	MaxSteps  int
	// MaxTokens 是本次 run 的**累计** token 预算（成本闸，0 表示不限）。
	// 注意它不等于上下文长度：每一步都会重发全量历史，累计用量通常是
	// 单次上下文的十几到二十几倍，所以两者必须分开配置。
	MaxTokens int
	// ContextLimit 是单次请求的上下文估算上限（模型窗口闸），默认 DefaultContextLimit。
	ContextLimit int
	// CompactAtTokens 是压缩触发的绝对 token 水位，默认 DefaultCompactAtTokens。
	// 它通常远小于 ContextLimit：ContextLimit 是「模型装不下」的硬边界，
	// 而这里是「再大就不划算了」的成本边界——每多 1K 上下文，后面每一步都要再付一次。
	CompactAtTokens int
	// CompactThreshold 是可选的相对水位：CompactAtTokens 未设置时按
	// ContextLimit × CompactThreshold 折算。两者都没有时才用内置默认值。
	CompactThreshold float64
	// CompactKeepRecent 是压缩后尾部保留的消息条数，默认 10。
	CompactKeepRecent int
	// ToolResultChars 是写入 memory 前对单条工具结果的裁剪长度，默认 6000。
	ToolResultChars int
	// ServerTools 是需要声明的服务端工具（如 DeepSeek web_search）。
	ServerTools      []llm.ServerTool
	Temperature      float64
	RequestMaxTokens int
	// Blobs 是可选的工具结果外置存储：超过 ToolResultChars 的结果落盘，
	// 上下文只留头尾 + read_blob 指针。nil 时退化为就地截断。
	Blobs *blob.Store

	// RecordAssistant 为 true 时，llm.response 事件里带上模型回复原文
	// （content + tool_calls）。默认关闭：tool args 里可能有整段文件内容，
	// 常态开启会把事件日志撑大；只有要跑评测/回放时才开。
	RecordAssistant bool
}

const (
	// DefaultContextLimit 是单次请求上下文估算上限的默认值（模型窗口闸）。
	DefaultContextLimit = 120000
	// DefaultResponseReserveTokens 是没显式配置 RequestMaxTokens 时，为输出预留的空间。
	DefaultResponseReserveTokens = 8192
	// DefaultCompactAtTokens 是默认压缩水位的绝对下限（成本闸）。
	// 未显式配置时优先按 DefaultCompactThreshold 取窗口的 80%。
	DefaultCompactAtTokens = 40000
	// DefaultCompactThreshold 是默认压缩水位占上下文窗口的比例。
	// 取 0.8：每次压缩都会重写历史、作废该请求的整段前缀缓存，所以水位贴近窗口；
	// 但也要留出压缩后继续生成的余量（120K 窗口下 96K 触发）。
	DefaultCompactThreshold = 0.8
	// DefaultCompactKeepRecent 是压缩后默认保留的最近消息条数。
	DefaultCompactKeepRecent = 10
	// DefaultToolResultChars 是工具结果进入 memory 前的默认裁剪长度。
	DefaultToolResultChars = 6000
)

// Result 是一次 Run 的结果摘要。
type Result struct {
	Output       string
	Steps        int
	ToolCalls    []string
	Usage        schema.Usage
	FinishReason string
	Duration     time.Duration
	// ContextTokens 是最后一次请求的上下文估算 token（不是累计用量）。
	// 它反映"当前上下文占了多少"，与 Usage.TotalTokens（累计花了多少）互补。
	ContextTokens int
	// ContextLimit 是单次请求的上下文硬上限，0 表示未设限。
	ContextLimit int
}

// ContextPercent 返回当前上下文占硬上限的百分比；未设限时返回 0。
func (r *Result) ContextPercent() float64 {
	if r == nil || r.ContextLimit <= 0 {
		return 0
	}
	return float64(r.ContextTokens) / float64(r.ContextLimit) * 100
}

// minPromptForCacheWarn 是「提示缓存没命中」的门槛。
//
// 取 1024 是因为 OpenAI 与 Anthropic 的最小可缓存长度都在 1024~2048 之间，
// DeepSeek 是 64 token 起；低于这个量的请求本来就进不了缓存，报警只会变噪音。
const minPromptForCacheWarn = 1024

// 缓存断裂判定阈值，口径对齐 Claude Code 的 cache break detection：
// 命中数跌幅超过 5% 且绝对量超过 2000 token 才算真断裂。
const (
	cacheBreakMinTokens = 2000
	cacheBreakRatio     = 0.05
)

// percent 把 [0,1] 的比率转成保留一位小数的百分数，便于直接写进日志与事件。
func percent(rate float64) float64 {
	return math.Round(rate*1000) / 10
}

// Engine 执行单个任务。
type Engine struct {
	runID             string
	agentID           string
	parentAgentID     string
	model             string
	systemPrompt      string
	envNotice         string
	provider          llm.Provider
	tools             *tools.Registry
	memory            memory.Store
	bus               *event.Bus
	maxSteps          int
	maxTokens         int
	contextLimit      int
	compactAt         int
	compactKeepRecent int
	toolResultChars   int
	blobs             *blob.Store
	recordAssistant   bool
	serverTools       []llm.ServerTool
	temperature       float64
	requestMaxTokens  int
	emitErr           error
	runCtx            context.Context
	usageMu           sync.Mutex
	usage             schema.Usage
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
	if opts.MaxTokens < 0 {
		opts.MaxTokens = 0
	}
	if opts.ContextLimit <= 0 {
		opts.ContextLimit = DefaultContextLimit
	}
	// 压缩水位的优先级：显式绝对水位 > 显式比例 > 内置默认水位。
	compactAt := opts.CompactAtTokens
	if compactAt <= 0 && opts.CompactThreshold > 0 && opts.CompactThreshold <= 1 {
		compactAt = int(float64(opts.ContextLimit) * opts.CompactThreshold)
	}
	if compactAt <= 0 {
		compactAt = int(float64(opts.ContextLimit) * DefaultCompactThreshold)
		if compactAt < DefaultCompactAtTokens {
			compactAt = DefaultCompactAtTokens
		}
	}
	if compactAt > opts.ContextLimit {
		// 压缩水位不能高过硬上限，否则永远压不到能发出去的程度。
		compactAt = opts.ContextLimit
	}
	// 水位还要给本次请求的输出留位置：压到水位后紧接着就要发请求，
	// 输入占满窗口就没地方生成回复了。上限 = 窗口 - 输出预留 - 10% 缓冲。
	reserve := opts.RequestMaxTokens
	if reserve <= 0 {
		reserve = DefaultResponseReserveTokens
	}
	ceiling := opts.ContextLimit - reserve - opts.ContextLimit/10
	if floor := opts.ContextLimit / 2; ceiling < floor {
		ceiling = floor
	}
	if compactAt > ceiling {
		logx.Warnf(context.Background(), "compact waterline %d tokens is too close to context limit %d; clamped to %d (reserve %d for output)",
			compactAt, opts.ContextLimit, ceiling, reserve)
		compactAt = ceiling
	}
	keepRecent := opts.CompactKeepRecent
	if keepRecent <= 0 {
		keepRecent = DefaultCompactKeepRecent
	}
	toolChars := opts.ToolResultChars
	if toolChars <= 0 {
		toolChars = DefaultToolResultChars
	}
	return &Engine{
		runID:             opts.RunID,
		agentID:           opts.AgentID,
		parentAgentID:     opts.ParentAgentID,
		model:             opts.Model,
		systemPrompt:      opts.SystemPrompt,
		envNotice:         opts.EnvNotice,
		provider:          opts.Provider,
		tools:             opts.Tools,
		memory:            opts.Memory,
		bus:               opts.Bus,
		maxSteps:          opts.MaxSteps,
		maxTokens:         opts.MaxTokens,
		contextLimit:      opts.ContextLimit,
		compactAt:         compactAt,
		compactKeepRecent: keepRecent,
		toolResultChars:   toolChars,
		serverTools:       opts.ServerTools,
		temperature:       opts.Temperature,
		blobs:             opts.Blobs,
		recordAssistant:   opts.RecordAssistant,
		requestMaxTokens:  opts.RequestMaxTokens,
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

	// 无论正常结束、超预算还是出错，都打印一行当前上下文使用量。
	// 注意 ContextTokens 是最后一次请求的上下文估算，不是累计 Usage.TotalTokens。
	// cache_hit 这一项是「省了多少钱」的唯一直接指标：它是累计命中 token 占累计
	// 输入 token 的比例，掉下来往往意味着前缀被改坏了（压缩、换模型、换工具集）。
	result.ContextLimit = e.contextLimit
	defer func() {
		logx.Infof(logCtx, "context used: %d/%d tokens (%.1f%%) (cumulative %d, cache_hit %d/%d = %.1f%%)",
			result.ContextTokens, result.ContextLimit, result.ContextPercent(), result.Usage.TotalTokens,
			result.Usage.CachedTokens, result.Usage.PromptTokens, result.Usage.CacheHitRate()*100)
	}()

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
	// 会话级环境信息只在第一条 user 消息里注入一次：放进 system prompt 会让
	// system prompt 随 cwd 变化，跨会话前缀永远对不上；每轮都注入则白烧 token。
	content := task
	if e.envNotice != "" {
		if history, herr := e.memory.Messages(ctx); herr == nil && len(history) == 0 {
			content = e.envNotice + "\n\n" + task
		}
	}
	if err := e.memory.Append(ctx, schema.Message{Role: schema.RoleUser, Content: content}); err != nil {
		return e.fail(result, "memory error", fmt.Errorf("append user message failed: %w", err))
	}

	lastKey := ""
	repeats := 0
	cacheMissWarned := false
	prevCached := 0

	for step := 1; step <= e.maxSteps; step++ {
		result.Steps = step
		if err := ctx.Err(); err != nil {
			return e.fail(result, "canceled", fmt.Errorf("canceled: %w", err))
		}
		if e.emitErr != nil {
			return e.fail(result, "event store failed", e.emitErr)
		}

		messages, historyLen, estimatedTokens, err := e.prepareMessages(ctx)
		if err != nil {
			return e.fail(result, "memory error", err)
		}
		result.ContextTokens = estimatedTokens
		if e.contextLimit > 0 && estimatedTokens > e.contextLimit {
			return e.fail(result, "context limit exceeded", fmt.Errorf(
				"context limit exceeded: estimated %d tokens > limit %d after compaction (history %d messages); raise harness.context_limit or reduce tool output",
				estimatedTokens, e.contextLimit, historyLen))
		}

		specs := e.tools.Specs()
		e.emit(schema.KindLLMRequest, map[string]any{
			"step":             step,
			"model":            e.model,
			"provider":         e.provider.Name(),
			"message_count":    len(messages),
			"history_messages": historyLen,
			"tool_count":       len(specs),
			"server_tools":     len(e.serverTools),
			"estimated_tokens": estimatedTokens,
			"context_limit":    e.contextLimit,
			"temperature":      e.temperature,
		})

		llmReq := llm.Request{
			Messages:    messages,
			Tools:       specs,
			ServerTools: e.serverTools,
			Temperature: e.temperature,
			MaxTokens:   e.requestMaxTokens,
		}
		var resp *llm.Response
		// 流式优先：provider 实现 StreamingProvider 时逐片 emit delta 供前端实时显示；
		// 失败（网关不支持/网络抖动）则降级同步 Chat，不放弃整个 turn（失败封顶）。
		if sp, ok := e.provider.(llm.StreamingProvider); ok {
			resp, err = sp.ChatStream(ctx, llmReq, func(delta string) {
				e.emit(schema.KindLLMDelta, map[string]any{"step": step, "delta": delta})
			})
			if err != nil && ctx.Err() == nil {
				logx.Warnf(e.logCtxOrBackground(), "stream failed, falling back to sync chat: %v", err)
				resp, err = e.provider.Chat(ctx, llmReq)
			}
		} else {
			resp, err = e.provider.Chat(ctx, llmReq)
		}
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

		// 前缀缓存断裂检测：对话是 append-only，前缀只会变长，命中数理应单调
		// 增长。命中数明显倒退，说明前缀在中途被改过——压缩重写了历史、工具集
		// 变了、换了模型，或缓存 TTL 过期。口径对齐 Claude Code：跌幅 >5% 且
		// 绝对量 >2000 token 才算断裂，避免小请求的抖动误报。
		cacheBreak := prevCached >= cacheBreakMinTokens &&
			prevCached-resp.Usage.CachedTokens > 0 &&
			float64(prevCached-resp.Usage.CachedTokens)/float64(prevCached) > cacheBreakRatio

		responseEvent := map[string]any{
			"step":              step,
			"usage":             resp.Usage,
			"tool_calls":        len(resp.Message.ToolCalls),
			"content_len":       len(resp.Message.Content),
			"server_tool_calls": len(resp.Message.ServerToolCalls) > 0,
			"cumulative_tokens": result.Usage.TotalTokens,

			// 缓存观测：单步命中率 + 累计命中率。单步值用于定位「哪一步断了」，
			// 累计值用于判断整轮会话的真实成本。
			"cached_tokens":            resp.Usage.CachedTokens,
			"cache_hit_percent":        percent(resp.Usage.CacheHitRate()),
			"cumulative_cache_percent": percent(result.Usage.CacheHitRate()),
			"cache_break":              cacheBreak,
		}
		// 只在录制模式下带原文，避免常态日志出现一个恒为 null 的字段。
		if e.recordAssistant {
			responseEvent["assistant"] = resp.Message
		}
		e.emit(schema.KindLLMResponse, responseEvent)
		if cacheBreak {
			logx.Warnf(e.logCtxOrBackground(), "cache break at step %d: cached tokens %d -> %d (prefix was rewritten mid-conversation; check whether a compaction just ran, or tools/model changed)",
				step, prevCached, resp.Usage.CachedTokens)
		}
		if resp.Usage.PromptTokens > 0 {
			prevCached = resp.Usage.CachedTokens
		}
		if resp.Usage.PromptTokens > 0 && resp.Usage.CachedTokens == 0 && !cacheMissWarned &&
			result.Usage.PromptTokens >= minPromptForCacheWarn {
			// 只在「已经跨过缓存门槛、却一次都没命中」时提示一次；第一次请求必然
			// miss，provider 不支持缓存时每步重复提示也没意义，所以只吵一次。
			cacheMissWarned = true
			logx.Warnf(e.logCtxOrBackground(), "cache miss: step=%d prompt=%d tokens, no cached tokens reported (prefix may be unstable, or provider/model has no prompt caching)",
				step, resp.Usage.PromptTokens)
		}

		assistant := resp.Message
		assistant.Role = schema.RoleAssistant
		if err := e.memory.Append(ctx, assistant); err != nil {
			return e.fail(result, "memory error", fmt.Errorf("append assistant message failed: %w", err))
		}
		if e.maxTokens > 0 && result.Usage.TotalTokens > e.maxTokens {
			return e.fail(result, "token budget exceeded", fmt.Errorf(
				"cumulative token budget exceeded: used %d across %d steps, limit %d; note every step resends the whole history, so cumulative usage is far larger than one context (raise harness.max_tokens or rely on compaction, which keeps context small): %w",
				result.Usage.TotalTokens, result.Steps, e.maxTokens, ErrBudgetExceeded))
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
			logx.Infof(logCtx, "run finished: reason=assistant steps=%d total_tokens=%d context_tokens=%d/%d (%.1f%%)",
				result.Steps, result.Usage.TotalTokens, result.ContextTokens, result.ContextLimit, result.ContextPercent())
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

			// 单条工具结果在进入 memory 前先裁剪：read / exec 动辄十几 KB，
			// 原样落进历史意味着之后每一步都要为它再付一次 token。
			// 超阈值的结果落 blob，上下文里只留头尾与指针；
			// 这样第一次进上下文就是预览，不会事后再改（事后改会破坏前缀缓存）。
			content, blobID, clipped := memory.Spill(e.blobs, toolResult.Content, e.toolResultChars)
			e.emit(schema.KindToolResult, map[string]any{
				"step":      step,
				"call_id":   call.ID,
				"tool":      call.Name,
				"content":   content,
				"is_error":  toolResult.IsError,
				"truncated": toolResult.Truncated,
				"clipped":   clipped,
				"blob_id":   blobID,
			})

			if err := e.memory.Append(ctx, schema.Message{
				Role:       schema.RoleTool,
				Content:    content,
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
				logx.Infof(logCtx, "run finished: reason=finish steps=%d tool_calls=%d total_tokens=%d context_tokens=%d/%d (%.1f%%)",
					result.Steps, len(result.ToolCalls), result.Usage.TotalTokens, result.ContextTokens, result.ContextLimit, result.ContextPercent())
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

// prepareMessages 读取历史、拼装 system prompt，并在估算 token 超过压缩水位时压缩历史。
//
// 返回的 estimated 是「本次请求的上下文估算」，不是累计用量。
func (e *Engine) prepareMessages(ctx context.Context) ([]schema.Message, int, int, error) {
	build := func(history []schema.Message) ([]schema.Message, int) {
		msgs := make([]schema.Message, 0, len(history)+1)
		if e.systemPrompt != "" {
			msgs = append(msgs, schema.Message{Role: schema.RoleSystem, Content: e.systemPrompt})
		}
		msgs = append(msgs, history...)
		total := 0
		for _, msg := range msgs {
			total += memory.EstimateMessageTokens(msg)
		}
		return msgs, total
	}

	history, err := e.memory.Messages(ctx)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("read memory failed: %w", err)
	}
	messages, estimated := build(history)
	if !e.shouldCompact(estimated) {
		return messages, len(history), estimated, nil
	}

	_, canFold := e.memory.(memory.Folder)
	_, canRewrite := e.memory.(memory.Rewriter)
	if !canFold && !canRewrite {
		logx.Warnf(e.logCtxOrBackground(), "context at %d tokens but memory store does not support compaction", estimated)
		return messages, len(history), estimated, nil
	}

	// 只压一次。压缩本身会作废压缩点之后的全部前缀缓存，连做两轮等于白付两次
	// 全价重算；压不到位宁可让上游的 context_limit 检查报错，也不反复改写历史。
	stats, cerr := memory.Compact(ctx, e.memory, memory.CompactPolicy{
		TargetTokens:       e.compactAt,
		KeepRecentMessages: e.compactKeepRecent,
	})
	if cerr != nil {
		logx.Warnf(e.logCtxOrBackground(), "compact history failed: %v", cerr)
		return messages, len(history), estimated, nil
	}
	if !stats.Compacted {
		return messages, len(history), estimated, nil
	}
	e.emit(schema.KindMemoryCompacted, map[string]any{
		"dropped":       stats.Dropped,
		"count_before":  stats.CountBefore,
		"count_after":   stats.CountAfter,
		"tokens_before": stats.TokensBefore,
		"tokens_after":  stats.TokensAfter,
		"keep_recent":   e.compactKeepRecent,
		"mode":          stats.Mode,
	})
	logx.Infof(e.logCtxOrBackground(), "compacted history: %d -> %d messages, %d -> %d tokens (appended a fold record; the next request still pays one full-price prefill because the digest moves to the front)",
		stats.CountBefore, stats.CountAfter, stats.TokensBefore, stats.TokensAfter)

	history, err = e.memory.Messages(ctx)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("read memory after compaction failed: %w", err)
	}
	messages, estimated = build(history)
	if estimated > e.compactAt {
		logx.Warnf(e.logCtxOrBackground(), "still above compact waterline after compaction: %d > %d tokens (history %d messages); tool output or a single long message dominates, consider lowering tool_result_chars",
			estimated, e.compactAt, len(history))
	}
	return messages, len(history), estimated, nil
}

func (e *Engine) shouldCompact(estimated int) bool {
	return e.compactAt > 0 && estimated > e.compactAt
}

func (e *Engine) logCtxOrBackground() context.Context {
	if e.runCtx != nil {
		return e.runCtx
	}
	return context.Background()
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
		"run_id":         e.runID,
		"summary":        result.Output,
		"steps":          result.Steps,
		"tool_calls":     result.ToolCalls,
		"usage":          result.Usage,
		"finish_reason":  result.FinishReason,
		"context_tokens": result.ContextTokens,
		"context_limit":  result.ContextLimit,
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
