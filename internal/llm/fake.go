package llm

import (
	"context"
	"fmt"
	"sync"

	"github.com/zouyilin0911/agent-harness/internal/schema"
)

// FakeProvider 按预置脚本返回响应，用于离线 demo 与测试。
// 空 CallID 会被替换为确定性的 call-1、call-2……
type FakeProvider struct {
	mu      sync.Mutex
	script  []Response
	cursor  int
	callSeq int
}

// NewFakeProvider 创建脚本化 Provider。
func NewFakeProvider(script ...Response) *FakeProvider {
	return &FakeProvider{script: script}
}

// NewDefaultFakeProvider 返回 demo 默认的三轮脚本：
// list -> write -> finish。
func NewDefaultFakeProvider() *FakeProvider {
	return NewFakeProvider(DefaultFakeScript()...)
}

// DefaultFakeScript 返回 demo 默认脚本。
func DefaultFakeScript() []Response {
	return []Response{
		{
			Message: schema.Message{
				Role:    schema.RoleAssistant,
				Content: "我先看看工作区里有什么。\n",
				ToolCalls: []schema.ToolCall{
					{Name: "list", Arguments: map[string]any{"path": "."}},
				},
			},
			Usage: schema.Usage{PromptTokens: 120, CompletionTokens: 40, TotalTokens: 160},
		},
		{
			Message: schema.Message{
				Role:    schema.RoleAssistant,
				Content: "目录结构拿到了，我写一个示例文件验证写权限。\n",
				ToolCalls: []schema.ToolCall{
					{Name: "write", Arguments: map[string]any{"path": "hello.txt", "content": "hello harness\n"}},
				},
			},
			Usage: schema.Usage{PromptTokens: 120, CompletionTokens: 40, TotalTokens: 160},
		},
		{
			Message: schema.Message{
				Role:    schema.RoleAssistant,
				Content: "完成：已列出工作区结构并创建 hello.txt。这是离线演示（fake provider），未调用真实模型。\n",
				ToolCalls: []schema.ToolCall{
					{Name: "finish", Arguments: map[string]any{"summary": "listed workspace and wrote hello.txt"}},
				},
			},
			Usage: schema.Usage{PromptTokens: 120, CompletionTokens: 40, TotalTokens: 160},
		},
	}
}

// Name 实现 Provider。
func (*FakeProvider) Name() string { return "fake" }

// Chat 实现 Provider。
func (p *FakeProvider) Chat(ctx context.Context, _ Request) (*Response, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.cursor >= len(p.script) {
		return nil, fmt.Errorf("llm: fake script exhausted after %d turns", len(p.script))
	}
	resp := p.script[p.cursor]
	p.cursor++

	resp.Message.Role = schema.RoleAssistant
	if len(resp.Message.ToolCalls) > 0 {
		calls := make([]schema.ToolCall, len(resp.Message.ToolCalls))
		copy(calls, resp.Message.ToolCalls)
		for i := range calls {
			if calls[i].ID == "" {
				p.callSeq++
				calls[i].ID = fmt.Sprintf("call-%d", p.callSeq)
			}
		}
		resp.Message.ToolCalls = calls
	}
	if resp.Usage.PromptTokens == 0 && resp.Usage.CompletionTokens == 0 && resp.Usage.TotalTokens == 0 {
		resp.Usage = schema.Usage{PromptTokens: 120, CompletionTokens: 40, TotalTokens: 160}
	}
	return &resp, nil
}

// Remaining 返回尚未消费的脚本轮数。
func (p *FakeProvider) Remaining() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.script) - p.cursor
}

// Reset 把脚本游标归零，使同一 provider 实例可重复跑完整脚本。
// CLI 每次运行新建 provider 不需要；daemon 常驻复用同一实例，每个 turn 开头必须重置，
// 否则第二条消息就会 "script exhausted"。
func (p *FakeProvider) Reset() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cursor = 0
	p.callSeq = 0
}
