package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zouyilin0911/agent-harness/internal/schema"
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

// TestOpenAIChatStreamPreservesServerToolContext 验证流式分片里的 server_tool_calls /
// annotations 会被累积并在下一轮原样回传（否则多轮联网会丢网页正文与引用）。
func TestOpenAIChatStreamPreservesServerToolContext(t *testing.T) {
	sse := strings.Join([]string{
		`data: {"choices":[{"delta":{"content":"搜索结果："}}]}`,
		`data: {"choices":[{"delta":{"server_tool_calls":[{"id":"st_1","type":"deepseek_web_search","query":"go 1.22"}]}}]}`,
		`data: {"choices":[{"delta":{"server_tool_calls":[{"id":"st_2","type":"deepseek_read_url","url":"https://example.com/a"}]}}]}`,
		`data: {"choices":[{"delta":{"annotations":[{"type":"url_citation","url":"https://example.com/a","title":"Example"}]}}]}`,
		`data: {"choices":[{"delta":{"content":"完成"}}]}`,
		`data: {"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15,"server_tool_use":{"tool_search":1,"tool_fetch":1}}}`,
		`data: [DONE]`,
		"",
	}, "\n")

	var secondReqBody []byte
	round := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		round++
		if round == 2 {
			secondReqBody, _ = io.ReadAll(r.Body)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, sse)
	}))
	defer srv.Close()

	p := NewOpenAI(srv.URL, "test-key", "test-model")
	resp, err := p.ChatStream(context.Background(), Request{ServerTools: DeepSeekWebSearch()}, nil)
	if err != nil {
		t.Fatalf("ChatStream: %v", err)
	}
	var stCalls, annotations []map[string]any
	if err := json.Unmarshal(resp.Message.ServerToolCalls, &stCalls); err != nil {
		t.Fatalf("unmarshal stream server_tool_calls: %v (%s)", err, resp.Message.ServerToolCalls)
	}
	if err := json.Unmarshal(resp.Message.Annotations, &annotations); err != nil {
		t.Fatalf("unmarshal stream annotations: %v (%s)", err, resp.Message.Annotations)
	}
	if len(stCalls) != 2 || stCalls[0]["id"] != "st_1" || stCalls[1]["id"] != "st_2" {
		t.Fatalf("server_tool_calls = %v, want 2 ordered entries", stCalls)
	}
	if len(annotations) != 1 || annotations[0]["url"] != "https://example.com/a" {
		t.Fatalf("annotations = %v, want 1 citation", annotations)
	}
	if resp.Usage.ServerToolUse == nil || resp.Usage.ServerToolUse.ToolSearch != 1 || resp.Usage.ServerToolUse.ToolFetch != 1 {
		t.Fatalf("usage.server_tool_use = %+v, want search=1 fetch=1", resp.Usage.ServerToolUse)
	}

	// 下一轮把 assistant 消息原样回传，确认 wire 格式与同步路径一致。
	_, err = p.ChatStream(context.Background(), Request{
		ServerTools: DeepSeekWebSearch(),
		Messages: []schema.Message{
			{Role: schema.RoleUser, Content: "查询"},
			resp.Message,
		},
	}, nil)
	if err != nil {
		t.Fatalf("second ChatStream: %v", err)
	}
	var payload openAIRequest
	if err := json.Unmarshal(secondReqBody, &payload); err != nil {
		t.Fatalf("unmarshal second request: %v", err)
	}
	if len(payload.Messages) != 2 {
		t.Fatalf("messages = %d, want 2", len(payload.Messages))
	}
	assistant := payload.Messages[1]
	if string(assistant.ServerToolCalls) != string(resp.Message.ServerToolCalls) {
		t.Fatalf("wire server_tool_calls = %s, want %s", assistant.ServerToolCalls, resp.Message.ServerToolCalls)
	}
	if string(assistant.Annotations) != string(resp.Message.Annotations) {
		t.Fatalf("wire annotations = %s, want %s", assistant.Annotations, resp.Message.Annotations)
	}
}

// TestOpenAIChatStreamServerTools400Fallback 验证流式 400 时与同步路径一样直接降级重试。
func TestOpenAIChatStreamServerTools400Fallback(t *testing.T) {
	round := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		round++
		body, _ := io.ReadAll(r.Body)
		if round == 1 {
			if !strings.Contains(string(body), "deepseek_web_search") {
				t.Errorf("first request missing server tools: %s", body)
			}
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":{"message":"unsupported tools"}}`)
			return
		}
		if strings.Contains(string(body), "deepseek_web_search") {
			t.Errorf("retry still has server tools: %s", body)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\ndata: [DONE]\n\n")
	}))
	defer srv.Close()

	p := NewOpenAI(srv.URL, "test-key", "test-model")
	resp, err := p.ChatStream(context.Background(), Request{ServerTools: DeepSeekWebSearch()}, nil)
	if err != nil {
		t.Fatalf("ChatStream: %v", err)
	}
	if resp.Message.Content != "ok" || round != 2 || !p.ServerToolsBanned() {
		t.Fatalf("content=%q round=%d banned=%v", resp.Message.Content, round, p.ServerToolsBanned())
	}
}
