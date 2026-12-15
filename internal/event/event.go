// Package event 提供事件总线、JSONL 审计落盘与回放能力。
//
// 事件是 Harness 的事实源：同一个 Run 的所有事件共享一个 Bus，
// Bus 统一分配从 1 开始、连续递增的 Seq。
package event

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/zouyilin0911/agent-harness/internal/schema"
)

// Sink 是事件消费者。
type Sink interface {
	Emit(ev schema.Event) error
	Close() error
}

// Bus 是线程安全的多订阅事件总线。
type Bus struct {
	mu       sync.Mutex
	sinks    []Sink
	seq      int64
	closed   bool
	firstErr error
}

// NewBus 创建空总线。
func NewBus() *Bus { return &Bus{} }

// AddSink 注册事件消费者。
func (b *Bus) AddSink(s Sink) {
	if s == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sinks = append(b.sinks, s)
}

// Emit 分配 Seq/补全时间后同步分发给所有 Sink。
func (b *Bus) Emit(ev schema.Event) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return errors.New("event: bus is closed")
	}
	b.seq++
	ev.Seq = b.seq
	if ev.Time.IsZero() {
		ev.Time = time.Now().UTC()
	}
	var errs []error
	for _, s := range b.sinks {
		if err := s.Emit(ev); err != nil {
			errs = append(errs, err)
			if b.firstErr == nil {
				b.firstErr = err
			}
		}
	}
	return errors.Join(errs...)
}

// Count 返回已分发事件数。
func (b *Bus) Count() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.seq
}

// FirstError 返回第一条 Sink 错误，便于程序退出前统一检查。
func (b *Bus) FirstError() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.firstErr
}

// Close 关闭所有 Sink。
func (b *Bus) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil
	}
	b.closed = true
	var errs []error
	for _, s := range b.sinks {
		if err := s.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// JSONLSink 把事件逐行追加到 JSONL 文件。
type JSONLSink struct {
	mu     sync.Mutex
	path   string
	file   *os.File
	closed bool
}

// NewJSONLSink 打开（必要时创建）指定路径的事件文件。
func NewJSONLSink(path string) (*JSONLSink, error) {
	if path == "" {
		return nil, errors.New("event: JSONL path must not be empty")
	}
	if dir := filepath.Dir(path); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("event: create audit directory failed: %w", err)
		}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, fmt.Errorf("event: open event file failed: %w", err)
	}
	return &JSONLSink{path: path, file: f}, nil
}

// NewRunJSONLSink 按 var/runs/<runID>/events.jsonl 约定创建 Sink。
func NewRunJSONLSink(dataDir, runID string) (*JSONLSink, error) {
	if runID == "" {
		return nil, errors.New("event: runID must not be empty")
	}
	return NewJSONLSink(filepath.Join(dataDir, "runs", runID, "events.jsonl"))
}

// Path 返回落盘路径。
func (s *JSONLSink) Path() string { return s.path }

func (s *JSONLSink) Emit(ev schema.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errors.New("event: JSONL sink is closed")
	}
	b, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("event: encode event failed: %w", err)
	}
	b = append(b, '\n')
	if _, err := s.file.Write(b); err != nil {
		return fmt.Errorf("event: write event failed: %w", err)
	}
	return nil
}

func (s *JSONLSink) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	return s.file.Close()
}

// MemorySink 是测试与内嵌场景使用的内存事件收集器。
type MemorySink struct {
	mu     sync.Mutex
	events []schema.Event
}

// NewMemorySink 创建内存 Sink。
func NewMemorySink() *MemorySink { return &MemorySink{} }

func (m *MemorySink) Emit(ev schema.Event) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.events = append(m.events, ev)
	return nil
}

func (m *MemorySink) Close() error { return nil }

// Events 返回事件副本。
func (m *MemorySink) Events() []schema.Event {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]schema.Event, len(m.events))
	copy(out, m.events)
	return out
}

// Kinds 返回事件类型序列。
func (m *MemorySink) Kinds() []schema.EventKind {
	events := m.Events()
	out := make([]schema.EventKind, len(events))
	for i, ev := range events {
		out[i] = ev.Kind
	}
	return out
}

// Reset 清空事件。
func (m *MemorySink) Reset() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.events = nil
}

// Replay 读取 JSONL 事件并校验 Seq 从 1 开始连续递增。
// Replay 只读文件，可重复调用且结果一致。
func Replay(path string) ([]schema.Event, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("event: open replay file failed: %w", err)
	}
	defer f.Close()

	var (
		events []schema.Event
		prev   int64
		lineNo int
	)
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 8*1024*1024)
	for scanner.Scan() {
		lineNo++
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var ev schema.Event
		if err := json.Unmarshal(line, &ev); err != nil {
			return nil, fmt.Errorf("event: replay line %d parse failed: %w", lineNo, err)
		}
		if ev.Seq != prev+1 {
			return nil, fmt.Errorf("event: replay line %d has Seq=%d, want %d (must be contiguous)", lineNo, ev.Seq, prev+1)
		}
		prev = ev.Seq
		events = append(events, ev)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("event: read replay file failed: %w", err)
	}
	return events, nil
}
