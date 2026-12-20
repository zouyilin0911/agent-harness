package event

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/zouyilin0911/agent-harness/internal/schema"
)

// CallLogSink 把模型调用与工具调用单独写成一份「人可读」的调用日志。
//
// events.jsonl 是机器事实源（全量、逐事件），体积大且字段杂；
// 排查「为什么这次烧了 80 万 token」时需要的是每步一行：
// 发了几条消息、估算多少 token、实际 prompt/completion 多少、调了哪个工具、
// 输出被裁剪了没有。两类文件职责不同，所以分开写。
type CallLogSink struct {
	mu       sync.Mutex
	path     string
	file     *os.File
	closed   bool
	threadID string // daemon 侧会话 id；CLI 为空。写入每条 record 供审计按对话分组。
}

// callLogRecord 是调用日志的一行。
type callLogRecord struct {
	Time            time.Time     `json:"time"`
	RunID           string        `json:"run_id"`
	ThreadID        string        `json:"thread_id,omitempty"`
	AgentID         string        `json:"agent_id"`
	Kind            string        `json:"kind"`
	Step            int           `json:"step,omitempty"`
	Model           string        `json:"model,omitempty"`
	Messages        int           `json:"messages,omitempty"`
	EstimatedTokens int           `json:"estimated_tokens,omitempty"`
	Usage           *schema.Usage `json:"usage,omitempty"`
	// CacheHitPercent 是从 Usage 派生的单步命中率，单独摊出来是为了能直接
	// `grep cache_hit_percent` 看曲线，不必再对着 usage 算一遍。
	CacheHitPercent float64         `json:"cache_hit_percent,omitempty"`
	Tool            string          `json:"tool,omitempty"`
	IsError         bool            `json:"is_error,omitempty"`
	Clipped         bool            `json:"clipped,omitempty"`
	OutputBytes     int             `json:"output_bytes,omitempty"`
	Arguments       json.RawMessage `json:"arguments,omitempty"`
	Dropped         int             `json:"dropped,omitempty"`
	TokensBefore    int             `json:"tokens_before,omitempty"`
	TokensAfter     int             `json:"tokens_after,omitempty"`
	// 授权决策（approval.decision）专用字段。
	Category  string   `json:"category,omitempty"`
	Level     string   `json:"level,omitempty"`
	Scope     string   `json:"scope,omitempty"`
	Targets   []string `json:"targets,omitempty"`
	Summary   string   `json:"summary,omitempty"`
	Allow     *bool    `json:"allow,omitempty"`
	Grant     string   `json:"grant,omitempty"`
	DecidedBy string   `json:"decided_by,omitempty"`
	Reason    string   `json:"reason,omitempty"`
}

// NewCallLogSink 打开（必要时创建）调用日志文件。
func NewCallLogSink(path string) (*CallLogSink, error) {
	return NewCallLogSinkWithThread(path, "")
}

// NewCallLogSinkWithThread 与 NewCallLogSink 相同，但给每条记录带上 thread_id。
// daemon 侧每个 turn 一个 sink，知道当前 thread；CLI 无 thread 概念，用 NewCallLogSink。
func NewCallLogSinkWithThread(path, threadID string) (*CallLogSink, error) {
	if path == "" {
		return nil, errors.New("event: call log path must not be empty")
	}
	if dir := filepath.Dir(path); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("event: create call log directory failed: %w", err)
		}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, fmt.Errorf("event: open call log failed: %w", err)
	}
	return &CallLogSink{path: path, file: f, threadID: threadID}, nil
}

// Path 返回落盘路径。
func (s *CallLogSink) Path() string { return s.path }

// Emit 只处理 llm.* / tool.* / memory.compacted / approval.decision，其余直接忽略。
func (s *CallLogSink) Emit(ev schema.Event) error {
	switch ev.Kind {
	case schema.KindLLMRequest, schema.KindLLMResponse, schema.KindToolCall, schema.KindToolResult,
		schema.KindMemoryCompacted, schema.KindApprovalDecision:
	default:
		return nil
	}

	var data struct {
		Step            int             `json:"step"`
		Model           string          `json:"model"`
		MessageCount    int             `json:"message_count"`
		EstimatedTokens int             `json:"estimated_tokens"`
		Usage           *schema.Usage   `json:"usage"`
		Tool            string          `json:"tool"`
		IsError         bool            `json:"is_error"`
		Clipped         bool            `json:"clipped"`
		Content         string          `json:"content"`
		Arguments       json.RawMessage `json:"arguments"`
		Dropped         int             `json:"dropped"`
		TokensBefore    int             `json:"tokens_before"`
		TokensAfter     int             `json:"tokens_after"`
		Category        string          `json:"category"`
		Level           string          `json:"level"`
		Scope           string          `json:"scope"`
		Targets         []string        `json:"targets"`
		Summary         string          `json:"summary"`
		Allow           *bool           `json:"allow"`
		Grant           string          `json:"grant"`
		DecidedBy       string          `json:"decided_by"`
		Reason          string          `json:"reason"`
	}
	if len(ev.Data) > 0 {
		if err := json.Unmarshal(ev.Data, &data); err != nil {
			return fmt.Errorf("event: parse call log data failed: %w", err)
		}
	}

	record := callLogRecord{
		Time:            ev.Time,
		RunID:           ev.RunID,
		ThreadID:        s.threadID,
		AgentID:         ev.AgentID,
		Kind:            string(ev.Kind),
		Step:            data.Step,
		Model:           data.Model,
		Messages:        data.MessageCount,
		EstimatedTokens: data.EstimatedTokens,
		Usage:           data.Usage,
		Tool:            data.Tool,
		IsError:         data.IsError,
		Clipped:         data.Clipped,
		Arguments:       data.Arguments,
		Dropped:         data.Dropped,
		TokensBefore:    data.TokensBefore,
		TokensAfter:     data.TokensAfter,
		Category:        data.Category,
		Level:           data.Level,
		Scope:           data.Scope,
		Targets:         data.Targets,
		Summary:         data.Summary,
		Allow:           data.Allow,
		Grant:           data.Grant,
		DecidedBy:       data.DecidedBy,
		Reason:          data.Reason,
	}
	if data.Usage != nil && data.Usage.CachedTokens > 0 {
		record.CacheHitPercent = math.Round(data.Usage.CacheHitRate()*1000) / 10
	}
	if ev.Kind == schema.KindToolResult {
		record.OutputBytes = len(data.Content)
	}

	b, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("event: encode call log failed: %w", err)
	}
	b = append(b, '\n')

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errors.New("event: call log sink is closed")
	}
	if _, err := s.file.Write(b); err != nil {
		return fmt.Errorf("event: write call log failed: %w", err)
	}
	return nil
}

// Close 关闭文件。
func (s *CallLogSink) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	return s.file.Close()
}
