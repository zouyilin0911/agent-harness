// Package logx 封装本地 zlog：提供 ctx 多键、JSONL 双写与 100MB×7 轮转。
//
// 使用约定：
//   - 启动时调用 Init；
//   - 通过 With(ctx, "run_id", id, "agent_id", aid) 注入字段；
//   - 通过 Infof/Errorf/Warnf/Debugf 输出；
//   - 禁止 zlog.Fatal，本包也不提供 Fatal。
package logx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/zouyilin0911/agent-harness/internal/termio"
	"github.com/zouyilin0911/zlog"
)

const (
	// 单文件 100MB
	maxLogBytes = 100 * 1024 * 1024
	// 保留 7 个历史文件
	maxBackups = 7
)

type ctxKey struct{}

type fields struct {
	keys   []string
	values map[string]any
}

func (f *fields) set(key string, value any) {
	if f.values == nil {
		f.values = make(map[string]any)
	}
	if _, ok := f.values[key]; !ok {
		f.keys = append(f.keys, key)
	}
	f.values[key] = value
}

func (f *fields) clone() *fields {
	out := &fields{values: make(map[string]any, len(f.values))}
	out.keys = append(out.keys, f.keys...)
	for k, v := range f.values {
		out.values[k] = v
	}
	return out
}

// prefix 生成 "k1=v1 k2=v2"；run_id 固定排在最前，其余按 key 排序以保证稳定。
func (f *fields) prefix() string {
	if f == nil || len(f.keys) == 0 {
		return ""
	}
	keys := append([]string(nil), f.keys...)
	sort.SliceStable(keys, func(i, j int) bool {
		if keys[i] == "run_id" {
			return true
		}
		if keys[j] == "run_id" {
			return false
		}
		return keys[i] < keys[j]
	})
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s=%v", k, f.values[k]))
	}
	return strings.Join(parts, " ")
}

func (f *fields) record() map[string]any {
	out := make(map[string]any, len(f.values))
	for k, v := range f.values {
		out[k] = v
	}
	return out
}

// With 返回携带结构化字段的新 ctx。字段会进入日志行首与 app.jsonl。
func With(ctx context.Context, kv ...any) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	var next *fields
	if cur, ok := ctx.Value(ctxKey{}).(*fields); ok && cur != nil {
		next = cur.clone()
	} else {
		next = &fields{values: make(map[string]any)}
	}
	for i := 0; i+1 < len(kv); i += 2 {
		next.set(fmt.Sprint(kv[i]), kv[i+1])
	}
	// zlog 的 Ctx* 方法会把 LOG_ID 的值放在行首；这里复用该机制。
	ctx = context.WithValue(ctx, zlog.LOG_ID, next.prefix())
	ctx = context.WithValue(ctx, ctxKey{}, next)
	return ctx
}

type state struct {
	mu      sync.RWMutex
	inited  bool
	logFile *rotatingWriter
	jsonl   *rotatingWriter
}

var global state

// Init 初始化日志：stderr + app.log 双写，并单独写 app.jsonl。
func Init(dataDir string, verbose bool) error {
	if strings.TrimSpace(dataDir) == "" {
		dataDir = "var"
	}
	logDir := filepath.Join(dataDir, "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		return fmt.Errorf("logx: create log directory failed: %w", err)
	}
	logFile, err := newRotatingWriter(filepath.Join(logDir, "app.log"), maxLogBytes, maxBackups)
	if err != nil {
		return err
	}
	jsonlFile, err := newRotatingWriter(filepath.Join(logDir, "app.jsonl"), maxLogBytes, maxBackups)
	if err != nil {
		logFile.Close()
		return err
	}

	global.mu.Lock()
	defer global.mu.Unlock()
	if global.inited {
		_ = global.logFile.Close()
		_ = global.jsonl.Close()
	}
	global.logFile = logFile
	global.jsonl = jsonlFile
	global.inited = true
	// stderr 走着色 writer，logFile 仍是纯文本——ANSI 不能进日志文件。
	zlog.SetOutput(io.MultiWriter(termio.NewColorWriter(os.Stderr, nil), logFile))
	if verbose {
		zlog.SetLevel(zlog.LevelDebug)
	} else {
		zlog.SetLevel(zlog.LevelInfo)
	}
	return nil
}

// Close 关闭日志文件并恢复 zlog 输出到 stderr。
func Close() error {
	global.mu.Lock()
	defer global.mu.Unlock()
	if !global.inited {
		return nil
	}
	zlog.SetOutput(os.Stderr)
	errLog := global.logFile.Close()
	errJSONL := global.jsonl.Close()
	global.logFile = nil
	global.jsonl = nil
	global.inited = false
	if errLog != nil {
		return errLog
	}
	return errJSONL
}

// Infof 输出 info 日志。
func Infof(ctx context.Context, format string, args ...any) {
	logf(ctx, "info", format, args...)
}

// Warnf 输出 warn 日志。
func Warnf(ctx context.Context, format string, args ...any) {
	logf(ctx, "warn", format, args...)
}

// Errorf 输出 error 日志。
func Errorf(ctx context.Context, format string, args ...any) {
	logf(ctx, "error", format, args...)
}

// Debugf 输出 debug 日志（受 zlog 级别控制）。
func Debugf(ctx context.Context, format string, args ...any) {
	logf(ctx, "debug", format, args...)
}

func logf(ctx context.Context, level, format string, args ...any) {
	if ctx == nil {
		ctx = context.Background()
	}
	msg := fmt.Sprintf(format, args...)
	switch level {
	case "error":
		zlog.CtxErrorf(ctx, "%s", msg)
	case "warn":
		zlog.CtxWarnf(ctx, "%s", msg)
	case "debug":
		zlog.CtxDebugf(ctx, "%s", msg)
	default:
		zlog.CtxInfof(ctx, "%s", msg)
	}
	writeJSONL(ctx, level, msg)
}

func writeJSONL(ctx context.Context, level, msg string) {
	global.mu.RLock()
	w := global.jsonl
	global.mu.RUnlock()
	if w == nil {
		return
	}
	record := map[string]any{
		"time":  time.Now().UTC().Format(time.RFC3339Nano),
		"level": level,
		"msg":   msg,
	}
	if f, ok := ctx.Value(ctxKey{}).(*fields); ok && f != nil {
		for k, v := range f.record() {
			if _, reserved := record[k]; !reserved {
				record[k] = v
			}
		}
	}
	b, err := json.Marshal(record)
	if err != nil {
		return
	}
	b = append(b, '\n')
	_, _ = w.Write(b)
}

// rotatingWriter 是带大小轮转的文件写入器。
type rotatingWriter struct {
	mu      sync.Mutex
	path    string
	file    *os.File
	size    int64
	maxSize int64
	backups int
	closed  bool
}

func newRotatingWriter(path string, maxSize int64, backups int) (*rotatingWriter, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("logx: create log directory failed: %w", err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, fmt.Errorf("logx: open log file failed: %w", err)
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("logx: stat log file failed: %w", err)
	}
	return &rotatingWriter{path: path, file: f, size: info.Size(), maxSize: maxSize, backups: backups}, nil
}

func (w *rotatingWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return 0, errors.New("logx: log writer is closed")
	}
	if w.size > 0 && w.size+int64(len(p)) > w.maxSize {
		if err := w.rotateLocked(); err != nil {
			return 0, err
		}
	}
	n, err := w.file.Write(p)
	w.size += int64(n)
	return n, err
}

func (w *rotatingWriter) rotateLocked() error {
	if err := w.file.Close(); err != nil {
		return fmt.Errorf("logx: close old log file failed: %w", err)
	}
	oldest := fmt.Sprintf("%s.%d", w.path, w.backups)
	_ = os.Remove(oldest)
	for i := w.backups - 1; i >= 1; i-- {
		src := fmt.Sprintf("%s.%d", w.path, i)
		dst := fmt.Sprintf("%s.%d", w.path, i+1)
		if err := os.Rename(src, dst); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("logx: rotate %s failed: %w", src, err)
		}
	}
	if err := os.Rename(w.path, w.path+".1"); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("logx: rotate main log file failed: %w", err)
	}
	f, err := os.OpenFile(w.path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("logx: create new log file failed: %w", err)
	}
	w.file = f
	w.size = 0
	return nil
}

func (w *rotatingWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	w.closed = true
	return w.file.Close()
}
