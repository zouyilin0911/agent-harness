// Package engine 定义 daemon 调用执行内核的窄接口。
//
// 设计意图（M1 骨架先行）：
//   - cmd/harness 是 package main，无法被 daemon 直接导入；其装配逻辑深度绑定 CLI 类型。
//   - 因此先在 internal/engine 定义 Runner 接口作为"接缝"，daemon 只依赖这个接口。
//   - 骨架阶段用 FakeRunner 跑通协议与生命周期；M2 由真实 adapter（复用 cmd/harness
//     抽出的装配逻辑）实现同一接口，daemon 代码不动。
//
// 这是"先架构改造、后细节填充"的关键：接缝先定死，实现可替换。
package engine

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/zouyilin0911/agent-harness/internal/schema"
)

// RunRequest 是一轮执行的输入。字段对齐 protocol turn.start 的会话级选择。
type RunRequest struct {
	ThreadID  string `json:"thread_id"`
	TurnID    string `json:"turn_id"`
	Input     string `json:"input"`
	Model     string `json:"model,omitempty"`
	Reasoning string `json:"reasoning,omitempty"`
}

// RunResult 是一轮执行的结果，对齐 loop.Result 的可观测字段。
type RunResult struct {
	Output     string       `json:"output"`
	Steps      int          `json:"steps"`
	Usage      schema.Usage `json:"usage"`
	Err        string       `json:"error,omitempty"`
	Canceled   bool         `json:"canceled,omitempty"`
	FinishedAt time.Time    `json:"finished_at,omitempty"`
}

// EmitFunc 是执行内核向 daemon 推事件的回调，daemon 把它转成协议通知。
type EmitFunc func(threadID, turnID string, ev schema.Event)

// Runner 是可重入的执行内核接口。daemon 为每个活跃 turn 调用一次 Run。
// 实现必须保证：同一 thread 内串行、不同 thread 可并发；ctx 取消时尽快返回。
type Runner interface {
	Run(ctx context.Context, req RunRequest, emit EmitFunc) (RunResult, error)
	Close() error
}

// Steerer 是 Runner 的可选能力：向运行中的 turn 追加用户指令（protocol turn.steer），
// 不中断当前轮。实现需把 instruction 写进该 turn 的消息流，让 loop 下一步读到。
type Steerer interface {
	Steer(turnID, instruction string) error
}

// FakeRunner 是骨架阶段的占位实现：按固定节奏推事件，用于验证协议链路与生命周期，
// 不产生真实 LLM 调用。M2 接真实内核后仅在测试中使用。
type FakeRunner struct {
	mu     sync.Mutex
	closed bool
	StepMS time.Duration
	Chunks []string
}

func (f *FakeRunner) stepMS() time.Duration {
	if f.StepMS <= 0 {
		return 5 * time.Millisecond
	}
	return f.StepMS
}

func (f *FakeRunner) chunks() []string {
	if len(f.Chunks) > 0 {
		return f.Chunks
	}
	return []string{"hello ", "from ", "fake runner"}
}

// Run 推送一条 item/started + 若干 item/delta + item/completed + 结果。
// 事件 kind 复用 schema 的 EventKind（item 级事件在 M2 会细化，骨架阶段用 assistant 消息承载）。
func (f *FakeRunner) Run(ctx context.Context, req RunRequest, emit EmitFunc) (RunResult, error) {
	f.mu.Lock()
	closed := f.closed
	f.mu.Unlock()
	if closed {
		return RunResult{}, errors.New("engine: fake runner closed")
	}
	if emit != nil {
		emit(req.ThreadID, req.TurnID, schema.Event{
			RunID: req.TurnID, AgentID: "main", Kind: schema.KindRunStarted,
			Data: schema.MarshalData(map[string]any{"thread_id": req.ThreadID, "turn_id": req.TurnID}),
		})
	}
	var out string
	steps := 0
	for _, chunk := range f.chunks() {
		select {
		case <-ctx.Done():
			return RunResult{Output: out, Steps: steps, Canceled: true, FinishedAt: time.Now()}, ctx.Err()
		case <-time.After(f.stepMS()):
		}
		out += chunk
		steps++
		if emit != nil {
			emit(req.ThreadID, req.TurnID, schema.Event{
				RunID: req.TurnID, AgentID: "main", Kind: schema.KindLLMResponse,
				Data: schema.MarshalData(map[string]any{"delta": chunk}),
			})
		}
	}
	return RunResult{
		Output: out, Steps: steps,
		Usage:      schema.Usage{PromptTokens: len(req.Input), CompletionTokens: len(out), TotalTokens: len(req.Input) + len(out)},
		FinishedAt: time.Now(),
	}, nil
}

func (f *FakeRunner) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	return nil
}
