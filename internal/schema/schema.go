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
}

// Usage 是 token 用量。
type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

// Add 累加用量。
func (u *Usage) Add(other Usage) {
	u.PromptTokens += other.PromptTokens
	u.CompletionTokens += other.CompletionTokens
	u.TotalTokens += other.TotalTokens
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
	KindToolCall    EventKind = "tool.call"
	KindToolResult  EventKind = "tool.result"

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
