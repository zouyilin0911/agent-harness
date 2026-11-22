// Package memory 提供 Harness 的对话记忆存储。
//
// memory 只保存对话消息（user / assistant / tool）；system prompt 由 loop
// 在每次请求时临时拼装，不写入存储。
package memory

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/zouyilin0911/ai_agent/internal/schema"
)

// Store 是 memory 抽象。
type Store interface {
	Append(ctx context.Context, msg schema.Message) error
	Messages(ctx context.Context) ([]schema.Message, error)
	Len() int
	EstimateTokens() int
}

// MemStore 是进程内内存存储。
type MemStore struct {
	mu       sync.RWMutex
	messages []schema.Message
}

// NewMemStore 创建内存存储。
func NewMemStore() *MemStore { return &MemStore{} }

// Append 追加一条消息。
func (s *MemStore) Append(ctx context.Context, msg schema.Message) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.messages = append(s.messages, cloneMessage(msg))
	return nil
}

// Messages 返回消息副本。
func (s *MemStore) Messages(ctx context.Context) ([]schema.Message, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]schema.Message, len(s.messages))
	for i, msg := range s.messages {
		out[i] = cloneMessage(msg)
	}
	return out, nil
}

// Len 返回消息条数。
func (s *MemStore) Len() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.messages)
}

// EstimateTokens 粗估消息 token 数（len/4）。
func (s *MemStore) EstimateTokens() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return estimateMessagesTokens(s.messages)
}

// JSONLStore 把每条消息追加到 JSONL 文件，实现可审计、可恢复的 memory。
type JSONLStore struct {
	mu       sync.Mutex
	path     string
	messages []schema.Message
}

// NewJSONLStore 打开（或创建）JSONL 存储；文件已存在时加载历史消息。
func NewJSONLStore(path string) (*JSONLStore, error) {
	if path == "" {
		return nil, errors.New("memory: JSONL path must not be empty")
	}
	if dir := filepath.Dir(path); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("memory: create directory failed: %w", err)
		}
	}
	s := &JSONLStore{path: path}
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

// NewRunJSONLStore 按 var/runs/<runID>/messages.jsonl 约定创建存储。
func NewRunJSONLStore(dataDir, runID string) (*JSONLStore, error) {
	if runID == "" {
		return nil, errors.New("memory: runID must not be empty")
	}
	return NewJSONLStore(filepath.Join(dataDir, "runs", runID, "messages.jsonl"))
}

// Path 返回落盘路径。
func (s *JSONLStore) Path() string { return s.path }

func (s *JSONLStore) load() error {
	f, err := os.Open(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("memory: open JSONL failed: %w", err)
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 8*1024*1024)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var msg schema.Message
		if err := json.Unmarshal(line, &msg); err != nil {
			return fmt.Errorf("memory: parse JSONL line %d failed: %w", lineNo, err)
		}
		s.messages = append(s.messages, msg)
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("memory: read JSONL failed: %w", err)
	}
	return nil
}

// Append 追加一条消息并同步落盘。
func (s *JSONLStore) Append(ctx context.Context, msg schema.Message) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	b, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("memory: encode message failed: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := os.OpenFile(s.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("memory: open JSONL failed: %w", err)
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		f.Close()
		return fmt.Errorf("memory: write JSONL failed: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("memory: close JSONL failed: %w", err)
	}
	s.messages = append(s.messages, cloneMessage(msg))
	return nil
}

// Messages 返回消息副本。
func (s *JSONLStore) Messages(ctx context.Context) ([]schema.Message, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]schema.Message, len(s.messages))
	for i, msg := range s.messages {
		out[i] = cloneMessage(msg)
	}
	return out, nil
}

// Len 返回消息条数。
func (s *JSONLStore) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.messages)
}

// EstimateTokens 粗估消息 token 数（len/4）。
func (s *JSONLStore) EstimateTokens() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return estimateMessagesTokens(s.messages)
}

// EstimateTokens 粗估文本 token 数：len/4。
func EstimateTokens(text string) int {
	return len(text) / 4
}

// EstimateMessageTokens 粗估单条消息 token 数。
func EstimateMessageTokens(msg schema.Message) int {
	total := EstimateTokens(msg.Content)
	for _, call := range msg.ToolCalls {
		total += EstimateTokens(call.Name)
		if b, err := json.Marshal(call.Arguments); err == nil {
			total += EstimateTokens(string(b))
		}
	}
	return total
}

func estimateMessagesTokens(messages []schema.Message) int {
	total := 0
	for _, msg := range messages {
		total += EstimateMessageTokens(msg)
	}
	return total
}

func cloneMessage(msg schema.Message) schema.Message {
	out := msg
	if len(msg.ToolCalls) > 0 {
		out.ToolCalls = make([]schema.ToolCall, len(msg.ToolCalls))
		copy(out.ToolCalls, msg.ToolCalls)
	}
	return out
}
