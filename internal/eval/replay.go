package eval

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/zouyilin0911/agent-harness/internal/llm"
	"github.com/zouyilin0911/agent-harness/internal/schema"
)

// Turn 是录制下来的一轮模型回复（原文 + 该轮用量）。
//
// 用量也要一起回放：loop 的预算与压缩都看 usage，只回放内容会让
// "重放得到的步数/token"和录制时对不上，比对就失去意义。
type Turn struct {
	Message schema.Message `json:"assistant"`
	Usage   schema.Usage   `json:"usage"`
}

// RecordedTurns 从事件流里取出逐轮模型回复。
//
// 要求录制时开了 loop.Options.RecordAssistant：llm.response 里必须带
// assistant 字段，否则返回明确错误（而不是静默回放一个空回复）。
func RecordedTurns(events []schema.Event) ([]Turn, error) {
	var turns []Turn
	for _, ev := range events {
		if ev.Kind != schema.KindLLMResponse {
			continue
		}
		var data struct {
			Assistant *schema.Message `json:"assistant"`
			Usage     schema.Usage    `json:"usage"`
		}
		if len(ev.Data) > 0 {
			if err := json.Unmarshal(ev.Data, &data); err != nil {
				return nil, fmt.Errorf("eval: decode llm.response failed: %w", err)
			}
		}
		if data.Assistant == nil {
			return nil, fmt.Errorf("eval: llm.response at seq %d has no assistant payload; record the run with -record (loop.Options.RecordAssistant)", ev.Seq)
		}
		turns = append(turns, Turn{Message: *data.Assistant, Usage: data.Usage})
	}
	if len(turns) == 0 {
		return nil, fmt.Errorf("eval: no llm.response events found; nothing to replay")
	}
	return turns, nil
}

// ReplayProvider 按录制顺序返回模型回复，不访问任何网络。
type ReplayProvider struct {
	mu    sync.Mutex
	turns []Turn
	next  int
}

// NewReplayProvider 用录制的轮次构造回放 provider。
func NewReplayProvider(turns []Turn) *ReplayProvider {
	return &ReplayProvider{turns: turns}
}

// Name 返回固定名字，便于在事件与日志里区分"回放"与真实调用。
func (*ReplayProvider) Name() string { return "replay" }

// Chat 返回下一轮录制回复。轮次用尽时返回 error：
// 说明当前循环比录制时多走了步数，本身就是一处行为变化，不该被静默掩盖。
func (p *ReplayProvider) Chat(ctx context.Context, _ llm.Request) (*llm.Response, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.next >= len(p.turns) {
		return nil, fmt.Errorf("eval: replay exhausted after %d turns (the loop asked for step %d)", len(p.turns), p.next+1)
	}
	turn := p.turns[p.next]
	p.next++
	msg := turn.Message
	// 回放不产生新缓存命中的"证据"，但要复现录制时的用量口径，
	// 否则 token 与命中率比对会整体偏移。
	return &llm.Response{Message: msg, Usage: turn.Usage}, nil
}

// Remaining 返回还没回放的轮次数（测试与报告用）。
func (p *ReplayProvider) Remaining() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.turns) - p.next
}
