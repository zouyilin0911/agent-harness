// Package eval 提供「重放式」回归评测：把一次真实 run 的事件当金标准，
// 用录下来的模型回复重放一遍，比较新旧代码在步数/工具调用/缓存/错误上的差异。
//
// 为什么不直接调模型：改 prompt 或循环后要判断"变好还是变坏"，需要可重复的
// 输入。模型每次都不同，只有把模型输出固定下来，差异才归因于代码改动。
//
// 两个前提：
//  1. 录制时开 loop.Options.RecordAssistant（harness 的 -record），
//     事件里才会带 assistant 原文；否则只能做"指标对比"，不能重放；
//  2. 工具必须能在隔离的临时目录里重跑——评测用内置工具 + 临时工作区，
//     不碰真实项目文件。
package eval

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/zouyilin0911/agent-harness/internal/event"
	"github.com/zouyilin0911/agent-harness/internal/schema"
)

// ToolStep 是一次工具调用的记录（参数按 JSON 保存，便于逐字节比对）。
type ToolStep struct {
	Step      int             `json:"step"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
	IsError   bool            `json:"is_error,omitempty"`

	// callID 只用于把 tool.call 与 tool.result 配对，不进金标准：
	// 每次运行生成的 id 不同，写进比对文件只会产生假差异。
	callID string
}

// Trace 是一次 run 的可比对指标。刻意只放"跨模型也稳定"的量：
// 步数、工具序列、token 用量、缓存命中、错误、结束原因。
type Trace struct {
	RunID string       `json:"run_id"`
	Steps int          `json:"steps"`
	Tools []ToolStep   `json:"tools,omitempty"`
	Usage schema.Usage `json:"usage"`
	// ContextTokens 是最后一次请求的上下文估算（system prompt + 历史）。
	//
	// 单独留这个的理由：重放时 usage 是照录制回放的，token 总数不随 prompt 变长而动；
	// context_tokens 是 loop 按真实消息重算的，prompt/system 改动会直接反映在这里。
	ContextTokens int            `json:"context_tokens"`
	CacheBreaks   int            `json:"cache_breaks"`
	Compacted     bool           `json:"compacted"`
	FinishReason  string         `json:"finish_reason"`
	Errors        []string       `json:"errors,omitempty"`
	Extra         map[string]any `json:"extra,omitempty"`
}

// ToolNames 返回按顺序的工具名列表（比对"做了什么"用）。
func (t Trace) ToolNames() []string {
	out := make([]string, len(t.Tools))
	for i, step := range t.Tools {
		out[i] = step.Name
	}
	return out
}

// LoadTrace 从 events.jsonl 读出指标。
func LoadTrace(path string) (Trace, error) {
	events, err := event.Replay(path)
	if err != nil {
		return Trace{}, err
	}
	trace, err := TraceFromEvents(events)
	if err != nil {
		return Trace{}, fmt.Errorf("eval: %s: %w", path, err)
	}
	return trace, nil
}

// TraceFromEvents 把事件流压成指标（录制文件与内存事件共用一条路径，
// 保证"录制的金标准"和"重放得到的结果"口径一致）。
func TraceFromEvents(events []schema.Event) (Trace, error) {
	trace := Trace{}
	requestCount := 0
	for _, ev := range events {
		switch ev.Kind {
		case schema.KindLLMRequest:
			requestCount++
			if trace.RunID == "" {
				trace.RunID = ev.RunID
			}
		case schema.KindLLMResponse:
			var data struct {
				CacheBreak bool `json:"cache_break"`
			}
			if err := decodeData(ev, &data); err != nil {
				return Trace{}, err
			}
			if data.CacheBreak {
				trace.CacheBreaks++
			}
		case schema.KindToolCall:
			var data struct {
				Step      int             `json:"step"`
				CallID    string          `json:"call_id"`
				Tool      string          `json:"tool"`
				Arguments json.RawMessage `json:"arguments"`
			}
			if err := decodeData(ev, &data); err != nil {
				return Trace{}, err
			}
			trace.Tools = append(trace.Tools, ToolStep{
				Step:      data.Step,
				Name:      data.Tool,
				Arguments: canonicalJSON(data.Arguments),
				callID:    data.CallID,
			})
		case schema.KindToolResult:
			var data struct {
				CallID  string `json:"call_id"`
				IsError bool   `json:"is_error"`
			}
			if err := decodeData(ev, &data); err != nil {
				return Trace{}, err
			}
			markToolError(trace.Tools, data.CallID, data.IsError)
		case schema.KindMemoryCompacted:
			trace.Compacted = true
		case schema.KindRunError:
			var data struct {
				Error  string `json:"error"`
				Detail string `json:"detail"`
			}
			if err := decodeData(ev, &data); err != nil {
				return Trace{}, err
			}
			trace.Errors = append(trace.Errors, strings.TrimSpace(data.Error+" "+data.Detail))
		case schema.KindRunFinished:
			var data struct {
				Steps         int          `json:"steps"`
				Usage         schema.Usage `json:"usage"`
				FinishReason  string       `json:"finish_reason"`
				ContextTokens int          `json:"context_tokens"`
			}
			if err := decodeData(ev, &data); err != nil {
				return Trace{}, err
			}
			trace.Steps = data.Steps
			trace.Usage = data.Usage
			trace.ContextTokens = data.ContextTokens
			trace.FinishReason = data.FinishReason
		}
	}
	if trace.Steps == 0 {
		// 没有 run.finished（中途崩溃/被杀）时退回请求数，仍然可比。
		trace.Steps = requestCount
	}
	return trace, nil
}

// markToolError 按 call_id 回填工具结果状态。
func markToolError(tools []ToolStep, callID string, isError bool) {
	if callID == "" || !isError {
		return
	}
	for i := len(tools) - 1; i >= 0; i-- {
		if tools[i].callID == callID {
			tools[i].IsError = true
			return
		}
	}
}

func decodeData(ev schema.Event, out any) error {
	if len(ev.Data) == 0 {
		return nil
	}
	if err := json.Unmarshal(ev.Data, out); err != nil {
		return fmt.Errorf("decode %s event failed: %w", ev.Kind, err)
	}
	return nil
}

// canonicalJSON 让同义参数（键序不同）比对时不产生假差异。
func canonicalJSON(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return raw
	}
	normalized, err := json.Marshal(sortMaps(value))
	if err != nil {
		return raw
	}
	return normalized
}

func sortMaps(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for k, v := range typed {
			out[k] = sortMaps(v)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for i, v := range typed {
			out[i] = sortMaps(v)
		}
		return out
	default:
		return value
	}
}

// SaveTrace 写金标准文件。
func SaveTrace(path string, trace Trace) error {
	data, err := json.MarshalIndent(trace, "", "  ")
	if err != nil {
		return fmt.Errorf("eval: encode trace failed: %w", err)
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
		return fmt.Errorf("eval: write %s failed: %w", path, err)
	}
	return nil
}

// LoadGolden 读金标准。
func LoadGolden(path string) (Trace, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Trace{}, fmt.Errorf("eval: read %s failed: %w", path, err)
	}
	var trace Trace
	if err := json.Unmarshal(data, &trace); err != nil {
		return Trace{}, fmt.Errorf("eval: parse %s failed: %w", path, err)
	}
	return trace, nil
}
