package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zouyilin0911/ai_agent/internal/schema"
)

func TestOpenAIEncodesServerTools(t *testing.T) {
	var gotTools []map[string]json.RawMessage
	var gotMessages []map[string]json.RawMessage

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Tools    []map[string]json.RawMessage `json:"tools"`
			Messages []map[string]json.RawMessage `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		gotTools = body.Tools
		gotMessages = body.Messages
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":10,"completion_tokens":2,"total_tokens":12}}`))
	}))
	defer server.Close()

	p := NewOpenAI(server.URL, "k", "deepseek-flash")
	_, err := p.Chat(context.Background(), Request{
		Messages: []schema.Message{
			{Role: schema.RoleUser, Content: "did deepseek ship v4?"},
			{Role: schema.RoleAssistant, Content: "yes", ServerToolCalls: json.RawMessage(`[{"calls":[{"id":"s1"}]}]`),
				Annotations: json.RawMessage(`[{"type":"url_citation"}]`), ReasoningContent: "thinking"},
		},
		Tools:       []schema.ToolSpec{{Name: "read_file", Description: "read", Parameters: json.RawMessage(`{"type":"object"}`)}},
		ServerTools: DeepSeekWebSearch(),
	})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}

	if len(gotTools) != 3 {
		t.Fatalf("tools len = %d, want 3: %+v", len(gotTools), gotTools)
	}
	if string(gotTools[0]["type"]) != `"function"` {
		t.Errorf("first tool should be a function tool: %s", gotTools[0]["type"])
	}
	if string(gotTools[1]["type"]) != `"deepseek_web_search"` || string(gotTools[1]["name"]) != `"deepseek_web_search"` {
		t.Errorf("server tool 1 = %+v", gotTools[1])
	}
	if string(gotTools[2]["type"]) != `"deepseek_read_url"` {
		t.Errorf("server tool 2 = %+v", gotTools[2])
	}
	if _, ok := gotTools[1]["function"]; ok {
		t.Errorf("server tool must not carry a function field: %+v", gotTools[1])
	}

	if len(gotMessages) != 2 {
		t.Fatalf("messages len = %d", len(gotMessages))
	}
	if string(gotMessages[1]["server_tool_calls"]) == "" || string(gotMessages[1]["annotations"]) == "" {
		t.Errorf("server tool payload must be replayed: %+v", gotMessages[1])
	}
	if string(gotMessages[1]["reasoning_content"]) != `"thinking"` {
		t.Errorf("reasoning_content lost: %+v", gotMessages[1])
	}
}

func TestOpenAIParsesServerToolResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"choices":[{"message":{
				"role":"assistant",
				"content":"DeepSeek V4.1 shipped on 2026-10-17.",
				"reasoning_content":"search first",
				"annotations":[{"type":"url_citation","url_citation":{"url":"https://example.com","title":"t"}}],
				"server_tool_calls":[{"index":0,"calls":[{"id":"srvtoolu_1","type":"deepseek_web_search","kind":"search","status":"completed"}]}]
			}}],
			"usage":{"prompt_tokens":100,"completion_tokens":20,"total_tokens":120,
				"server_tool_use":{"tool_search":1,"tool_fetch":0,"tool_image_search":0}}
		}`))
	}))
	defer server.Close()

	p := NewOpenAI(server.URL, "k", "deepseek-flash")
	resp, err := p.Chat(context.Background(), Request{
		Messages:    []schema.Message{{Role: schema.RoleUser, Content: "when?"}},
		ServerTools: DeepSeekWebSearch(),
	})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if !strings.Contains(resp.Message.Content, "V4.1") {
		t.Errorf("content = %q", resp.Message.Content)
	}
	if len(resp.Message.ServerToolCalls) == 0 {
		t.Error("server_tool_calls not captured")
	}
	if len(resp.Message.Annotations) == 0 {
		t.Error("annotations not captured")
	}
	if resp.Message.ReasoningContent != "search first" {
		t.Errorf("reasoning = %q", resp.Message.ReasoningContent)
	}
	if resp.Usage.ServerToolUse == nil || resp.Usage.ServerToolUse.ToolSearch != 1 {
		t.Fatalf("server tool use = %+v", resp.Usage.ServerToolUse)
	}
}

func TestOpenAIFallsBackWhenServerToolsRejected(t *testing.T) {
	var calls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		var body struct {
			Tools []map[string]json.RawMessage `json:"tools"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		for _, tool := range body.Tools {
			if strings.Contains(string(tool["type"]), "deepseek_web_search") {
				http.Error(w, `{"error":{"message":"unknown tool type"}}`, http.StatusBadRequest)
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"fallback ok"}}],"usage":{"prompt_tokens":5,"completion_tokens":1,"total_tokens":6}}`))
	}))
	defer server.Close()

	p := NewOpenAI(server.URL, "k", "some-other-model")
	resp, err := p.Chat(context.Background(), Request{
		Messages:    []schema.Message{{Role: schema.RoleUser, Content: "hi"}},
		ServerTools: DeepSeekWebSearch(),
	})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if resp.Message.Content != "fallback ok" {
		t.Fatalf("content = %q", resp.Message.Content)
	}
	if calls != 2 {
		t.Fatalf("calls = %d, want 2 (one rejected + one fallback)", calls)
	}
	if !p.ServerToolsBanned() {
		t.Fatal("provider should remember that server tools are unsupported")
	}

	// 第三次调用不应再带上服务端工具。
	if _, err := p.Chat(context.Background(), Request{
		Messages:    []schema.Message{{Role: schema.RoleUser, Content: "again"}},
		ServerTools: DeepSeekWebSearch(),
	}); err != nil {
		t.Fatalf("second Chat: %v", err)
	}
	if calls != 3 {
		t.Fatalf("calls = %d, want 3", calls)
	}
}
