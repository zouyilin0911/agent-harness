// Package memory 提供 Harness 的对话记忆存储。
//
// memory 只保存对话消息（user / assistant / tool）；system prompt 由 loop
// 在每次请求时临时拼装，不写入存储。
package memory

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/zouyilin0911/agent-harness/internal/schema"
)

// Store 是 memory 抽象。
type Store interface {
	Append(ctx context.Context, msg schema.Message) error
	Messages(ctx context.Context) ([]schema.Message, error)
	Len() int
	EstimateTokens() int
}

// Rewriter 是支持整体替换的存储扩展，压缩（Compact）需要它。
//
// 独立成扩展接口而不是塞进 Store：Append-only 的远端存储在不能重写时
// 仍然可用，只是不能压缩。
type Rewriter interface {
	Replace(ctx context.Context, msgs []schema.Message) error
}

// Folder 是 append-only 压缩的写入端：把当前可见历史的前 folded 条折叠成一段摘要。
//
// 与 Rewriter 的区别：原始消息**不删除、不重写**，只是从 Messages() 的投影里隐藏。
// 好处是 messages.jsonl 始终是完整流水——排查"为什么模型忘了需求"时还能回看原文，
// 也留出了"按需展开旧区间"的余地。压缩那一次仍然会换掉请求前缀（摘要顶到最前），
// 这是缓存无法避免的代价，与 Rewriter 相同。
//
// 折叠语义：digest 会连同上一轮摘要一起（由 buildDigest 承接）替换可见前缀。
type Folder interface {
	Fold(ctx context.Context, digest string, folded int) error
}

// MemStore 是进程内内存存储。
type MemStore struct {
	mu       sync.RWMutex
	messages []schema.Message
	// folded 是被折叠进 digest 的原始消息条数（绝对下标）；digest 为空表示没折叠。
	folded int
	digest string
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

// Messages 返回消息副本（已应用折叠投影：摘要 + 未折叠部分）。
func (s *MemStore) Messages(ctx context.Context) ([]schema.Message, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return cloneMessages(s.visibleLocked()), nil
}

// Len 返回**投影后**的消息条数（loop 预算按可见消息算）。
func (s *MemStore) Len() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.visibleLocked())
}

// Replace 用 msgs 覆盖全部消息，实现 Rewriter。
func (s *MemStore) Replace(ctx context.Context, msgs []schema.Message) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]schema.Message, len(msgs))
	for i, msg := range msgs {
		out[i] = cloneMessage(msg)
	}
	s.messages = out
	s.folded = 0
	s.digest = ""
	return nil
}

// Fold 把可见历史的前 folded 条折叠进 digest，实现 Folder。
func (s *MemStore) Fold(ctx context.Context, digest string, folded int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.foldLocked(digest, folded)
}

func (s *MemStore) foldLocked(digest string, folded int) error {
	if strings.TrimSpace(digest) == "" {
		return errors.New("memory: digest must not be empty")
	}
	visible := s.visibleLocked()
	if folded <= 0 || folded > len(visible) {
		return fmt.Errorf("memory: cannot fold %d messages, only %d visible", folded, len(visible))
	}
	// 上一轮摘要占着投影的第一条但不占原始下标，折算成原始偏移时要减 1。
	if s.digest != "" {
		folded--
	}
	s.folded += folded
	s.digest = digest
	return nil
}

// visibleLocked 返回投影后的消息；调用方需持有锁。
func (s *MemStore) visibleLocked() []schema.Message {
	if s.digest == "" {
		return s.messages
	}
	out := make([]schema.Message, 0, len(s.messages)-s.folded+1)
	out = append(out, schema.Message{Role: schema.RoleUser, Content: s.digest})
	if s.folded < len(s.messages) {
		out = append(out, s.messages[s.folded:]...)
	}
	return out
}

// EstimateTokens 粗估**投影后**消息的 token 数（len/4）。
func (s *MemStore) EstimateTokens() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return estimateMessagesTokens(s.visibleLocked())
}

// JSONLStore 把每条消息追加到 JSONL 文件，实现可审计、可恢复的 memory。
type JSONLStore struct {
	mu       sync.Mutex
	path     string
	messages []schema.Message
	// folded / digest 与 MemStore 语义一致；fold 记录单独落到 <path>.folds，
	// messages.jsonl 因此保持纯追加（原始条数永不减少，可直接回放）。
	folded    int
	digest    string
	foldsPath string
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
	s := &JSONLStore{path: path, foldsPath: path + ".folds"}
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
	return s.loadFolds()
}

// foldRecord 是折叠记录的落盘格式；after 是原始消息的绝对下标。
type foldRecord struct {
	After  int    `json:"after"`
	Digest string `json:"digest"`
}

// loadFolds 读回最近一次折叠（后写的覆盖先写的）。
func (s *JSONLStore) loadFolds() error {
	data, err := os.ReadFile(s.foldsPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("memory: read folds failed: %w", err)
	}
	for _, line := range bytes.Split(data, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var rec foldRecord
		if err := json.Unmarshal(line, &rec); err != nil {
			return fmt.Errorf("memory: parse folds failed: %w", err)
		}
		if rec.After < 0 || rec.After > len(s.messages) {
			return fmt.Errorf("memory: fold record points at %d, only %d messages", rec.After, len(s.messages))
		}
		s.folded = rec.After
		s.digest = rec.Digest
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
	return cloneMessages(s.visibleLocked()), nil
}

// Len 返回**投影后**的消息条数。
func (s *JSONLStore) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.visibleLocked())
}

// Replace 用 msgs 原子重写 JSONL 文件（先写 .tmp 再 rename），实现 Rewriter。
func (s *JSONLStore) Replace(ctx context.Context, msgs []schema.Message) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var buf bytes.Buffer
	for _, msg := range msgs {
		b, err := json.Marshal(msg)
		if err != nil {
			return fmt.Errorf("memory: encode message failed: %w", err)
		}
		buf.Write(b)
		buf.WriteByte('\n')
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, buf.Bytes(), 0o644); err != nil {
		return fmt.Errorf("memory: write temp JSONL failed: %w", err)
	}
	if err := os.Rename(tmp, s.path); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("memory: replace JSONL failed: %w", err)
	}
	out := make([]schema.Message, len(msgs))
	for i, msg := range msgs {
		out[i] = cloneMessage(msg)
	}
	s.messages = out
	s.folded = 0
	s.digest = ""
	// 重写即"忘记折叠历史"，否则旧 fold 记录会把新内容裁掉。
	if err := os.Remove(s.foldsPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("memory: drop folds failed: %w", err)
	}
	return nil
}

// Fold 追加一条折叠记录并把投影切过去，实现 Folder。
//
// 只追加、不重写：messages.jsonl 的原始条数不变，事后仍可回放完整会话。
func (s *JSONLStore) Fold(ctx context.Context, digest string, folded int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if strings.TrimSpace(digest) == "" {
		return errors.New("memory: digest must not be empty")
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	visible := s.visibleLocked()
	if folded <= 0 || folded > len(visible) {
		return fmt.Errorf("memory: cannot fold %d messages, only %d visible", folded, len(visible))
	}
	// 折算成本次折叠消耗的原始消息数（上一轮摘要不占原始下标）。
	consumed := folded
	if s.digest != "" {
		consumed--
	}
	after := s.folded + consumed

	line, err := json.Marshal(foldRecord{After: after, Digest: digest})
	if err != nil {
		return fmt.Errorf("memory: encode fold failed: %w", err)
	}
	f, err := os.OpenFile(s.foldsPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("memory: open folds failed: %w", err)
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		f.Close()
		return fmt.Errorf("memory: write folds failed: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("memory: close folds failed: %w", err)
	}

	s.folded = after
	s.digest = digest
	return nil
}

// visibleLocked 返回投影后的消息；调用方需持有锁。
func (s *JSONLStore) visibleLocked() []schema.Message {
	if s.digest == "" {
		return s.messages
	}
	out := make([]schema.Message, 0, len(s.messages)-s.folded+1)
	out = append(out, schema.Message{Role: schema.RoleUser, Content: s.digest})
	if s.folded < len(s.messages) {
		out = append(out, s.messages[s.folded:]...)
	}
	return out
}

// EstimateTokens 粗估**投影后**消息的 token 数（len/4）。
func (s *JSONLStore) EstimateTokens() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return estimateMessagesTokens(s.visibleLocked())
}

// EstimateTokens 粗估文本 token 数：len/4。
func EstimateTokens(text string) int {
	return len(text) / 4
}

// EstimateMessageTokens 粗估单条消息 token 数。
//
// 服务端联网工具返回的 server_tool_calls 里带有加密网页正文（signature），
// 体积可能远大于 Content，必须计入，否则压缩阈值会被低估。
func EstimateMessageTokens(msg schema.Message) int {
	total := EstimateTokens(msg.Content)
	for _, call := range msg.ToolCalls {
		total += EstimateTokens(call.Name)
		if b, err := json.Marshal(call.Arguments); err == nil {
			total += EstimateTokens(string(b))
		}
	}
	total += EstimateTokens(string(msg.ServerToolCalls))
	total += EstimateTokens(string(msg.Annotations))
	total += EstimateTokens(msg.ReasoningContent)
	return total
}

func estimateMessagesTokens(messages []schema.Message) int {
	total := 0
	for _, msg := range messages {
		total += EstimateMessageTokens(msg)
	}
	return total
}

func cloneMessages(msgs []schema.Message) []schema.Message {
	out := make([]schema.Message, len(msgs))
	for i, msg := range msgs {
		out[i] = cloneMessage(msg)
	}
	return out
}

func cloneMessage(msg schema.Message) schema.Message {
	out := msg
	if len(msg.ToolCalls) > 0 {
		out.ToolCalls = make([]schema.ToolCall, len(msg.ToolCalls))
		copy(out.ToolCalls, msg.ToolCalls)
	}
	out.ServerToolCalls = cloneRaw(msg.ServerToolCalls)
	out.Annotations = cloneRaw(msg.Annotations)
	return out
}

func cloneRaw(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 {
		return nil
	}
	out := make(json.RawMessage, len(raw))
	copy(out, raw)
	return out
}
