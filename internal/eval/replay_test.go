package eval

import (
	"context"
	"strings"
	"testing"

	"github.com/zouyilin0911/agent-harness/internal/llm"
	"github.com/zouyilin0911/agent-harness/internal/schema"
)

// 录制时没开 RecordAssistant：必须明确报错，不能静默回放空回复。
func TestRecordedTurnsRequiresAssistantPayload(t *testing.T) {
	events := []schema.Event{
		mkEvent(1, schema.KindLLMResponse, map[string]any{"step": 1, "usage": schema.Usage{TotalTokens: 10}}),
	}
	if _, err := RecordedTurns(events); err == nil || !strings.Contains(err.Error(), "-record") {
		t.Fatalf("err = %v, want a hint about -record", err)
	}
}

func TestRecordedTurnsKeepsOrderAndUsage(t *testing.T) {
	events := []schema.Event{
		mkEvent(1, schema.KindLLMResponse, map[string]any{
			"assistant": schema.Message{Role: schema.RoleAssistant, Content: "first"},
			"usage":     schema.Usage{PromptTokens: 10, CompletionTokens: 2, TotalTokens: 12},
		}),
		mkEvent(2, schema.KindLLMResponse, map[string]any{
			"assistant": schema.Message{Role: schema.RoleAssistant, Content: "second"},
			"usage":     schema.Usage{PromptTokens: 20, CompletionTokens: 3, TotalTokens: 23},
		}),
	}
	turns, err := RecordedTurns(events)
	if err != nil {
		t.Fatalf("RecordedTurns: %v", err)
	}
	if len(turns) != 2 || turns[0].Message.Content != "first" || turns[1].Usage.TotalTokens != 23 {
		t.Fatalf("turns = %+v", turns)
	}
}

// 回放必须按顺序返回；轮次用尽要报错（说明循环比录制时多走了步）。
func TestReplayProviderOrderAndExhaustion(t *testing.T) {
	provider := NewReplayProvider([]Turn{
		{Message: schema.Message{Role: schema.RoleAssistant, Content: "one"}},
		{Message: schema.Message{Role: schema.RoleAssistant, Content: "two"}},
	})
	ctx := context.Background()

	first, err := provider.Chat(ctx, llm.Request{})
	if err != nil || first.Message.Content != "one" {
		t.Fatalf("first = %+v err=%v", first, err)
	}
	second, err := provider.Chat(ctx, llm.Request{})
	if err != nil || second.Message.Content != "two" {
		t.Fatalf("second = %+v err=%v", second, err)
	}
	if provider.Remaining() != 0 {
		t.Fatalf("remaining = %d", provider.Remaining())
	}
	if _, err := provider.Chat(ctx, llm.Request{}); err == nil || !strings.Contains(err.Error(), "exhausted") {
		t.Fatalf("err = %v, want exhausted", err)
	}

	// 取消要立刻生效。
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	provider2 := NewReplayProvider([]Turn{{Message: schema.Message{Content: "x"}}})
	if _, err := provider2.Chat(canceled, llm.Request{}); err == nil {
		t.Fatal("canceled context must fail")
	}
}
