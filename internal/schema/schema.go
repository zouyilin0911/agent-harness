// Package schema 定义 Harness 的公共数据结构，是各包之间的共同语言。
package schema

import (
	"encoding/json"
	"time"
)

// Role 是消息角色。
type Role string

const (
	RoleSystem    Role = "system"
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	RoleTool      Role = "tool"
)

// ToolCall 是模型发起的一次工具调用。
// Arguments 使用 map 便于标准库 JSON 编解码；encoding/json 会按 key 排序，
// 因此同一组参数的序列化结果稳定，可用于卡死检测。
type ToolCall struct {
	ID        string         `json:"id"`
	Name      string         `json:"name"`
	Arguments map[string]any `json:"arguments,omitempty"`
}

// ToolResult 是工具结果的审计表示。
type ToolResult struct {
	CallID  string `json:"call_id,omitempty"`
	Name    string `json:"name,omitempty"`
	Content string `json:"content"`
	IsError bool   `json:"is_error,omitempty"`
}

// Message 是一条对话消息，同时作为 memory 的存储单元。
type Message struct {
	Role       Role       `json:"role"`
	Content    string     `json:"content,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	Name       string     `json:"name,omitempty"`

	// 以下是服务端联网工具（DeepSeek web tools）的原样透传字段。
	//
	// 官方要求多轮对话时把 assistant 的 server_tool_calls 连同 signature 原样回传，
	// 否则之前读过的网页不再进入上下文。这里用 RawMessage 保留原始结构，
	// 避免在 schema 里复刻一份随时会变的协议。
	ServerToolCalls  json.RawMessage `json:"server_tool_calls,omitempty"`
	Annotations      json.RawMessage `json:"annotations,omitempty"`
	ReasoningContent string          `json:"reasoning_content,omitempty"`
}

// ServerToolUse 是服务端工具调用次数（工具本身不计费，只用于观测）。
type ServerToolUse struct {
	ToolSearch      int `json:"tool_search,omitempty"`
	ToolFetch       int `json:"tool_fetch,omitempty"`
	ToolImageSearch int `json:"tool_image_search,omitempty"`
}

// Count 返回服务端工具调用总次数。
func (s ServerToolUse) Count() int {
	return s.ToolSearch + s.ToolFetch + s.ToolImageSearch
}

// Usage 是 token 用量。
//
// 缓存字段采用 OpenAI / DeepSeek 的语义：PromptTokens 是**输入总量**，其中
// CachedTokens 部分走缓存价（DeepSeek 约 1/10、OpenAI 约 1/2），其余按全价。
// 归一化是为了让上层只认一套口径——各家原始字段名不同：
//
//	OpenAI   usage.prompt_tokens_details.cached_tokens
//	DeepSeek usage.prompt_cache_hit_tokens（miss 字段用于交叉校验）
//	Anthropic cache_read_input_tokens / cache_creation_input_tokens（暂无适配）
type Usage struct {
	PromptTokens     int            `json:"prompt_tokens"`
	CompletionTokens int            `json:"completion_tokens"`
	TotalTokens      int            `json:"total_tokens"`
	CachedTokens     int            `json:"cached_tokens,omitempty"`
	CacheWriteTokens int            `json:"cache_write_tokens,omitempty"`
	ServerToolUse    *ServerToolUse `json:"server_tool_use,omitempty"`
}

// Add 累加用量。缓存字段跟着累加，这样累计命中率才可算。
func (u *Usage) Add(other Usage) {
	u.PromptTokens += other.PromptTokens
	u.CompletionTokens += other.CompletionTokens
	u.TotalTokens += other.TotalTokens
	u.CachedTokens += other.CachedTokens
	u.CacheWriteTokens += other.CacheWriteTokens
	if other.ServerToolUse != nil {
		if u.ServerToolUse == nil {
			u.ServerToolUse = &ServerToolUse{}
		}
		u.ServerToolUse.ToolSearch += other.ServerToolUse.ToolSearch
		u.ServerToolUse.ToolFetch += other.ServerToolUse.ToolFetch
		u.ServerToolUse.ToolImageSearch += other.ServerToolUse.ToolImageSearch
	}
}

// CacheHitRate 返回输入 token 的缓存命中率，取值 [0,1]。
//
// 分母是 PromptTokens（输入总量）而不是「命中+未命中」，避免 provider 少报
// 一个字段时算出 >1 的荒谬值；命中数超过输入量时按 1 截断。
// 没有任何输入 token 时返回 0——这时候谈命中率没有意义。
func (u Usage) CacheHitRate() float64 {
	if u.PromptTokens <= 0 || u.CachedTokens <= 0 {
		return 0
	}
	if u.CachedTokens >= u.PromptTokens {
		return 1
	}
	return float64(u.CachedTokens) / float64(u.PromptTokens)
}

// UncachedPromptTokens 返回按全价计费的输入 token 数。
func (u Usage) UncachedPromptTokens() int {
	if u.CachedTokens >= u.PromptTokens {
		return 0
	}
	return u.PromptTokens - u.CachedTokens
}

// ToolSpec 是暴露给 LLM 的工具声明。
type ToolSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

// EventKind 是审计事件类型。
type EventKind string

const (
	KindRunStarted  EventKind = "run.started"
	KindRunFinished EventKind = "run.finished"
	KindRunError    EventKind = "run.error"
	KindLLMRequest  EventKind = "llm.request"
	KindLLMResponse EventKind = "llm.response"
	// KindLLMDelta 是 provider 流式输出的单个文本分片（token 级 SSE）。
	// 与 KindLLMResponse（整步汇总）并存：delta 用于前端逐字显示，response 用于审计/统计。
	KindLLMDelta   EventKind = "llm.delta"
	KindToolCall   EventKind = "tool.call"
	KindToolResult EventKind = "tool.result"

	// KindMemoryCompacted 表示历史被压缩（窗口切分 + 摘要），用于观测压缩前后的 token。
	KindMemoryCompacted EventKind = "memory.compacted"

	// KindApprovalDecision 表示一次授权决策（策略 / 已授权 / 自动 / 人工）。
	KindApprovalDecision EventKind = "approval.decision"

	KindTaskReady     EventKind = "task.ready"
	KindTaskStarted   EventKind = "task.started"
	KindTaskFinished  EventKind = "task.finished"
	KindTaskFailed    EventKind = "task.failed"
	KindTaskBlocked   EventKind = "task.blocked"
	KindTaskCancelled EventKind = "task.cancelled"
	KindBoardSettled  EventKind = "board.settled"

	KindAgentSpawned  EventKind = "agent.spawned"
	KindAgentFinished EventKind = "agent.finished"
)

// Event 是审计事实源。Seq 由 event.Bus 统一分配，同一 Run 内从 1 开始连续递增。
type Event struct {
	RunID         string          `json:"run_id"`
	AgentID       string          `json:"agent_id"`
	ParentAgentID string          `json:"parent_agent_id,omitempty"`
	Seq           int64           `json:"seq"`
	Kind          EventKind       `json:"kind"`
	Time          time.Time       `json:"time"`
	Data          json.RawMessage `json:"data,omitempty"`
}

// MarshalData 把任意值编码为事件 Data；失败时返回降级 JSON，避免 panic。
func MarshalData(v any) json.RawMessage {
	if v == nil {
		return nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return json.RawMessage(`{"marshal_error":"` + err.Error() + `"}`)
	}
	return b
}
