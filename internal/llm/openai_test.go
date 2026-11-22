package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/zouyilin0911/ai_agent/internal/schema"
)

func TestOpenAIChatParsesToolCallsAndUsage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/chat/completions" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if got := r.Header.Get("Authorization"); got != "Bearer test-key" {
			t.Errorf("authorization = %q", got)
		}
		var body struct {
			Model       string  `json:"model"`
			Temperature float64 `json:"temperature"`
			MaxTokens   int     `json:"max_tokens"`
			Stream      bool    `json:"stream"`
			Messages    []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
			Tools []struct {
				Type     string `json:"type"`
				Function struct {
					Name       string         `json:"name"`
					Parameters map[string]any `json:"parameters"`
				} `json:"function"`
			} `json:"tools"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		if body.Model != "test-model" || body.Stream || body.Temperature != 0.2 || body.MaxTokens != 128 {
			t.Errorf("unexpected request body: %+v", body)
		}
		if len(body.Tools) != 1 || body.Tools[0].Function.Name != "list_dir" {
			t.Errorf("tools = %+v", body.Tools)
		}
		if len(body.Messages) != 1 || body.Messages[0].Role != "user" {
			t.Errorf("messages = %+v", body.Messages)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"choices":[{"message":{"role":"assistant","content":null,"tool_calls":[
				{"id":"call-x","type":"function","function":{"name":"list_dir","arguments":"{\"path\":\".\"}"}}
			]}}],
			"usage":{"prompt_tokens":120,"completion_tokens":40,"total_tokens":160}
		}`))
	}))
	defer server.Close()

	provider := NewOpenAI(server.URL+"/", "test-key", "test-model")
	resp, err := provider.Chat(context.Background(), Request{
		Messages:    []schema.Message{{Role: schema.RoleUser, Content: "hello"}},
		Tools:       []schema.ToolSpec{{Name: "list_dir", Description: "list files", Parameters: json.RawMessage(`{"type":"object"}`)}},
		Temperature: 0.2,
		MaxTokens:   128,
	})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if len(resp.Message.ToolCalls) != 1 {
		t.Fatalf("tool calls = %d, want 1", len(resp.Message.ToolCalls))
	}
	call := resp.Message.ToolCalls[0]
	if call.ID != "call-x" || call.Name != "list_dir" {
		t.Fatalf("tool call = %+v", call)
	}
	if call.Arguments["path"] != "." {
		t.Fatalf("tool arguments = %+v", call.Arguments)
	}
	if resp.Usage.TotalTokens != 160 || resp.Usage.PromptTokens != 120 {
		t.Fatalf("usage = %+v", resp.Usage)
	}
}

func TestOpenAIRetriesOn429(t *testing.T) {
	var calls int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if atomic.AddInt32(&calls, 1) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"message":"rate limited"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"choices":[{"message":{"role":"assistant","content":"ok"}}],
			"usage":{"prompt_tokens":10,"completion_tokens":2,"total_tokens":12}
		}`))
	}))
	defer server.Close()

	provider := NewOpenAI(server.URL, "", "test-model")
	resp, err := provider.Chat(context.Background(), Request{
		Messages: []schema.Message{{Role: schema.RoleUser, Content: "hello"}},
	})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if resp.Message.Content != "ok" {
		t.Fatalf("content = %q", resp.Message.Content)
	}
	if got := atomic.LoadInt32(&calls); got != 2 {
		t.Fatalf("calls = %d, want 2", got)
	}
}
