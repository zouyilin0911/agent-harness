package llm

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestOpenAIChatStream 验证 SSE 逐片回调 + 最终 Response 完整（含 finish 工具调用分片）。
func TestOpenAIChatStream(t *testing.T) {
	// 模拟 OpenAI 兼容 SSE：3 个 content 分片 + 1 个 finish 工具调用（arguments 分 2 片）+ usage。
	sse := strings.Join([]string{
		`data: {"choices":[{"delta":{"content":"你"}}]}`,
		`data: {"choices":[{"delta":{"content":"好"}}]}`,
		`data: {"choices":[{"delta":{"content":"！"}}]}`,
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"finish","arguments":"{\"summ"}}]}}]}`,
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"ary\":\"你好\"}"}}]}}]}`,
		`data: {"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15,"prompt_tokens_details":{"cached_tokens":3}}}`,
		`data: [DONE]`,
		"",
	}, "\n")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-key" {
			t.Errorf("bad auth header: %q", r.Header.Get("Authorization"))
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, sse)
	}))
	defer srv.Close()

	p := NewOpenAI(srv.URL, "test-key", "test-model")
	var deltas []string
	resp, err := p.ChatStream(context.Background(), Request{}, func(d string) { deltas = append(deltas, d) })
	if err != nil {
		t.Fatalf("ChatStream: %v", err)
	}
	if got := strings.Join(deltas, ""); got != "你好！" {
		t.Fatalf("deltas = %q, want 你好！", got)
	}
	if resp.Message.Content != "你好！" {
		t.Fatalf("content = %q, want 你好！", resp.Message.Content)
	}
	if len(resp.Message.ToolCalls) != 1 {
		t.Fatalf("tool calls = %d, want 1", len(resp.Message.ToolCalls))
	}
	tc := resp.Message.ToolCalls[0]
	if tc.Name != "finish" {
		t.Fatalf("tool name = %q, want finish", tc.Name)
	}
	if tc.Arguments["summary"] != "你好" {
		t.Fatalf("tool args = %v, want summary=你好", tc.Arguments)
	}
	if resp.Usage.TotalTokens != 15 || resp.Usage.CachedTokens != 3 {
		t.Fatalf("usage = %+v, want total=15 cached=3", resp.Usage)
	}
}

// TestOpenAIChatStreamRejectsNonSSE 验证网关不支持 SSE 时报错，供 loop 降级同步。
func TestOpenAIChatStreamRejectsNonSSE(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`)
	}))
	defer srv.Close()

	p := NewOpenAI(srv.URL, "test-key", "test-model")
	_, err := p.ChatStream(context.Background(), Request{}, nil)
	if err == nil {
		t.Fatal("expected error for non-SSE response")
	}
	if !strings.Contains(err.Error(), "stream not supported") {
		t.Fatalf("error = %v, want stream-not-supported", err)
	}
}
