// Package tools 定义工具接口、注册表与内置工具。
package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/zouyilin0911/agent-harness/internal/schema"
)

// FinishToolName 是结束任务的保留工具名。
const FinishToolName = "finish"

// Result 是一次工具执行结果。
type Result struct {
	// Content 会作为 role=tool 的消息写回 memory。
	Content string
	// IsError 表示业务失败，由模型决定如何恢复。
	IsError bool
	// Truncated 表示输出被截断（exec 工具使用）。
	Truncated bool
	// Data 携带结构化附加信息。
	Data map[string]any
}

// Tool 是所有工具必须实现的接口。
type Tool interface {
	Name() string
	Description() string
	// Parameters 返回 JSON Schema。
	Parameters() json.RawMessage
	Execute(ctx context.Context, args map[string]any) Result
}

// Registry 是工具注册表。
type Registry struct {
	mu     sync.RWMutex
	order  []string
	byName map[string]Tool
}

// NewRegistry 创建空注册表。
func NewRegistry() *Registry {
	return &Registry{byName: make(map[string]Tool)}
}

// Register 注册工具；重名返回错误。
func (r *Registry) Register(t Tool) error {
	if t == nil {
		return fmt.Errorf("tools: cannot register a nil tool")
	}
	name := t.Name()
	if name == "" {
		return fmt.Errorf("tools: tool name must not be empty")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.byName[name]; ok {
		return fmt.Errorf("tools: tool %q already registered", name)
	}
	r.byName[name] = t
	r.order = append(r.order, name)
	return nil
}

// MustRegister 在注册失败时 panic，仅用于启动阶段的固定装配。
func (r *Registry) MustRegister(ts ...Tool) {
	for _, t := range ts {
		if err := r.Register(t); err != nil {
			panic(err)
		}
	}
}

// Get 按名字查找工具。
func (r *Registry) Get(name string) (Tool, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	t, ok := r.byName[name]
	return t, ok
}

// Names 返回注册顺序的工具名。
func (r *Registry) Names() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, len(r.order))
	copy(out, r.order)
	return out
}

// Without 返回排除指定工具名后的新注册表，用于构造子 agent 的受限工具集。
func (r *Registry) Without(names ...string) *Registry {
	excluded := make(map[string]bool, len(names))
	for _, name := range names {
		excluded[name] = true
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := NewRegistry()
	for _, name := range r.order {
		if excluded[name] {
			continue
		}
		out.order = append(out.order, name)
		out.byName[name] = r.byName[name]
	}
	return out
}

// Specs 返回暴露给 LLM 的工具声明。
func (r *Registry) Specs() []schema.ToolSpec {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]schema.ToolSpec, 0, len(r.order))
	for _, name := range r.order {
		t := r.byName[name]
		out = append(out, schema.ToolSpec{
			Name:        t.Name(),
			Description: t.Description(),
			Parameters:  t.Parameters(),
		})
	}
	return out
}

// Execute 分发工具调用。未知工具与 panic 都会转换为 IsError 结果。
func (r *Registry) Execute(ctx context.Context, name string, args map[string]any) (res Result) {
	t, ok := r.Get(name)
	if !ok {
		return Result{Content: fmt.Sprintf("unknown tool %q, available tools: %v", name, r.Names()), IsError: true}
	}
	defer func() {
		if rec := recover(); rec != nil {
			res = Result{Content: fmt.Sprintf("tool %q panicked: %v", name, rec), IsError: true}
		}
	}()
	if err := ctx.Err(); err != nil {
		return Result{Content: "tool call canceled: " + err.Error(), IsError: true}
	}
	return t.Execute(ctx, args)
}
