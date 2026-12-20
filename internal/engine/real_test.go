package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zouyilin0911/agent-harness/internal/config"
	"github.com/zouyilin0911/agent-harness/internal/llm"
	"github.com/zouyilin0911/agent-harness/internal/policy"
	"github.com/zouyilin0911/agent-harness/internal/schema"
)

// isolatedCfg 把 memory/skills/mcp 目录指向 temp，避免测试读写用户 home 与包目录。
func isolatedCfg(t *testing.T) config.Config {
	t.Helper()
	cfg := config.Default()
	base := t.TempDir()
	cfg.Harness.MemoryDir = filepath.Join(base, "memory")
	cfg.Harness.SkillsDir = filepath.Join(base, "skills")
	cfg.Harness.MCPDir = filepath.Join(base, "mcp")
	return cfg
}

func TestExtractAssistantDelta(t *testing.T) {
	// 真实 loop（recordAssistant）的 assistant.content。
	ev := schema.Event{Kind: schema.KindLLMResponse, Data: json.RawMessage(
		`{"assistant":{"role":"assistant","content":"hello world"}}`)}
	if got := extractAssistantDelta(ev); got != "hello world" {
		t.Fatalf("extractAssistantDelta = %q, want %q", got, "hello world")
	}
	// FakeRunner 的 delta 字段。
	ev2 := schema.Event{Kind: schema.KindLLMResponse, Data: json.RawMessage(`{"delta":"fake chunk"}`)}
	if got := extractAssistantDelta(ev2); got != "fake chunk" {
		t.Fatalf("delta field = %q", got)
	}
	// 工具调用步无文本。
	ev3 := schema.Event{Kind: schema.KindLLMResponse, Data: json.RawMessage(`{"tool_calls":1}`)}
	if got := extractAssistantDelta(ev3); got != "" {
		t.Fatalf("tool-only step delta = %q, want empty", got)
	}
}

func TestRealRunnerProducesAssistantDelta(t *testing.T) {
	// 用带文本的脚本化 provider，验证真实 loop 引擎 → item/delta 链路。
	script := []llm.Response{
		{Message: schema.Message{Role: schema.RoleAssistant, Content: "hello from real kernel"},
			Usage: schema.Usage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15}},
		{Message: schema.Message{Role: schema.RoleAssistant,
			ToolCalls: []schema.ToolCall{{Name: "finish", Arguments: map[string]any{"summary": "done"}}}},
			Usage: schema.Usage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15}},
	}
	rr, err := NewRealRunner(RealConfig{
		Cfg: isolatedCfg(t), Provider: llm.NewFakeProvider(script...),
		DataDir: t.TempDir(), WorkDir: t.TempDir(), Model: "fake",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer rr.Close()

	var deltas []string
	emit := func(threadID, turnID string, ev schema.Event) {
		if ev.Kind == schema.KindLLMResponse {
			if d := extractAssistantDelta(ev); d != "" {
				deltas = append(deltas, d)
			}
		}
	}
	res, runErr := rr.Run(context.Background(), RunRequest{
		ThreadID: "th_test", TurnID: "tu_test", Input: "say hello",
	}, emit)
	if runErr != nil {
		t.Fatalf("real runner failed: %v (result=%+v)", runErr, res)
	}
	if !strings.Contains(strings.Join(deltas, ""), "hello from real kernel") {
		t.Fatalf("deltas = %v, want assistant text", deltas)
	}
	if res.Steps < 1 || res.Usage.TotalTokens == 0 {
		t.Fatalf("result = %+v, want steps>0 and usage>0", res)
	}
}

// TestRealRunnerWritesCallLog 证明 M4 后半的因果闭环：daemon 的 turn 会真实写入
// calls.jsonl，数据页（usage/monitor/audit）能读到 daemon 自己的活动，而非只有 CLI 的。
func TestRealRunnerWritesCallLog(t *testing.T) {
	script := []llm.Response{
		{Message: schema.Message{Role: schema.RoleAssistant, Content: "hi"},
			Usage: schema.Usage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15}},
		{Message: schema.Message{Role: schema.RoleAssistant,
			ToolCalls: []schema.ToolCall{{Name: "finish", Arguments: map[string]any{"summary": "done"}}}}},
	}
	dataDir := t.TempDir()
	rr, err := NewRealRunner(RealConfig{
		Cfg: isolatedCfg(t), Provider: llm.NewFakeProvider(script...),
		DataDir: dataDir, WorkDir: t.TempDir(), Model: "fake",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer rr.Close()

	if _, runErr := rr.Run(context.Background(), RunRequest{
		ThreadID: "th_log", TurnID: "tu_log", Input: "hi",
	}, nil); runErr != nil {
		t.Fatalf("run failed: %v", runErr)
	}

	raw, err := os.ReadFile(filepath.Join(dataDir, "logs", "calls.jsonl"))
	if err != nil {
		t.Fatalf("calls.jsonl not created: %v", err)
	}
	if !strings.Contains(string(raw), `"kind":"llm.response"`) {
		t.Fatalf("calls.jsonl missing llm.response: %s", raw)
	}
	// messages.jsonl 也应落盘（替代旧 MemStore）。
	if _, err := os.Stat(filepath.Join(dataDir, "runs", "tu_log", "messages.jsonl")); err != nil {
		t.Fatalf("messages.jsonl not created: %v", err)
	}
}

// blockingAuthorizer 模拟远程审批：一直阻塞到 ctx 取消（P2-2 验证用）。
type blockingAuthorizer struct{}

func (blockingAuthorizer) Authorize(ctx context.Context, _ policy.Request) (policy.Decision, error) {
	<-ctx.Done()
	return policy.Decision{Allow: false, DecidedBy: "system", Reason: "canceled"}, ctx.Err()
}

// TestRealRunnerCancelInterruptsApproval 回归 P2-2：turn ctx 取消必须中断审批等待。
// 此前 Ask 闭包误用 context.Background()，取消后仍阻塞到 TTL（5min）。
func TestRealRunnerCancelInterruptsApproval(t *testing.T) {
	workDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(workDir, "old.txt"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 脚本：delete（触发审批，阻塞）→ finish。
	script := []llm.Response{
		{Message: schema.Message{Role: schema.RoleAssistant,
			ToolCalls: []schema.ToolCall{{Name: "delete", Arguments: map[string]any{"path": "old.txt"}}}}},
		{Message: schema.Message{Role: schema.RoleAssistant,
			ToolCalls: []schema.ToolCall{{Name: "finish", Arguments: map[string]any{"summary": "done"}}}}},
	}
	rr, err := NewRealRunner(RealConfig{
		Cfg: isolatedCfg(t), Provider: llm.NewFakeProvider(script...),
		DataDir: t.TempDir(), WorkDir: workDir, Model: "fake",
		Authorizer: func(_, _ string) policy.Authorizer { return blockingAuthorizer{} },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer rr.Close()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = rr.Run(ctx, RunRequest{ThreadID: "th_cancel", TurnID: "tu_cancel", Input: "delete it"}, nil)
	}()
	// 给 turn 时间进入审批阻塞，然后取消。
	time.Sleep(50 * time.Millisecond)
	cancel()

	select {
	case <-done:
		// 及时返回 → 取消信号已传到审批等待。
	case <-time.After(2 * time.Second):
		t.Fatal("turn did not return after cancel: approval wait ignored turn ctx")
	}
}

// TestRealRunnerReusesProviderAcrossTurns 回归：daemon 常驻复用同一 provider，
// 第二个 turn 必须重置 fake 脚本游标，否则报 "script exhausted" 而 failed。
func TestRealRunnerReusesProviderAcrossTurns(t *testing.T) {
	cfg := isolatedCfg(t)
	rr, err := NewRealRunner(RealConfig{
		Cfg: cfg, Provider: llm.NewDefaultFakeProvider(),
		DataDir: t.TempDir(), WorkDir: t.TempDir(), Model: "fake",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer rr.Close()

	for i := 1; i <= 2; i++ {
		res, err := rr.Run(context.Background(), RunRequest{
			ThreadID: "th_reuse", TurnID: "tu_reuse_" + string(rune('0'+i)), Input: "do something",
		}, nil)
		if err != nil {
			t.Fatalf("turn %d error: %v", i, err)
		}
		if res.Err != "" {
			t.Fatalf("turn %d failed: %s (script exhausted?)", i, res.Err)
		}
		if res.Steps == 0 || res.Usage.TotalTokens == 0 {
			t.Fatalf("turn %d: steps=%d usage=%+v, want real execution", i, res.Steps, res.Usage)
		}
	}
}
