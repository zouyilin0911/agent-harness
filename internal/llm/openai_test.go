package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/zouyilin0911/agent-harness/internal/schema"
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
		if len(body.Tools) != 1 || body.Tools[0].Function.Name != "list" {
			t.Errorf("tools = %+v", body.Tools)
		}
		if len(body.Messages) != 1 || body.Messages[0].Role != "user" {
			t.Errorf("messages = %+v", body.Messages)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"choices":[{"message":{"role":"assistant","content":null,"tool_calls":[
				{"id":"call-x","type":"function","function":{"name":"list","arguments":"{\"path\":\".\"}"}}
			]}}],
			"usage":{"prompt_tokens":120,"completion_tokens":40,"total_tokens":160}
		}`))
	}))
	defer server.Close()

	provider := NewOpenAI(server.URL+"/", "test-key", "test-model")
	resp, err := provider.Chat(context.Background(), Request{
		Messages:    []schema.Message{{Role: schema.RoleUser, Content: "hello"}},
		Tools:       []schema.ToolSpec{{Name: "list", Description: "list files", Parameters: json.RawMessage(`{"type":"object"}`)}},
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
	if call.ID != "call-x" || call.Name != "list" {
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

// 配额耗尽（insufficient_quota）是确定性错误，不应退避重试——只打一次。
func TestOpenAIDoesNotRetryOnQuota(t *testing.T) {
	var calls int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"insufficient_quota"}}`))
	}))
	defer server.Close()

	provider := NewOpenAI(server.URL, "", "test-model")
	_, err := provider.Chat(context.Background(), Request{
		Messages: []schema.Message{{Role: schema.RoleUser, Content: "hello"}},
	})
	if err == nil {
		t.Fatal("Chat: want quota error, got nil")
	}
	if Classify(err) != ClassQuota {
		t.Fatalf("class = %q, want quota", Classify(err))
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("calls = %d, want 1 (quota must not retry)", got)
	}
}

// 三家 provider 报缓存用的字段名各不相同，这里锁死三条解析路径：
// OpenAI 的 prompt_tokens_details、DeepSeek 的 prompt_cache_hit_tokens、
// 以及只有 miss 字段时反推 hit。
func TestOpenAIParsesCachedTokens(t *testing.T) {
	cases := []struct {
		name       string
		usage      string
		wantCached int
		wantRate   float64
	}{
		{
			name:       "openai prompt_tokens_details",
			usage:      `{"prompt_tokens":2000,"completion_tokens":50,"total_tokens":2050,"prompt_tokens_details":{"cached_tokens":1536}}`,
			wantCached: 1536,
			wantRate:   0.768,
		},
		{
			name:       "deepseek prompt_cache_hit_tokens",
			usage:      `{"prompt_tokens":4000,"completion_tokens":80,"total_tokens":4080,"prompt_cache_hit_tokens":3900,"prompt_cache_miss_tokens":100}`,
			wantCached: 3900,
			wantRate:   0.975,
		},
		{
			name:       "only miss reported",
			usage:      `{"prompt_tokens":1000,"completion_tokens":20,"total_tokens":1020,"prompt_cache_miss_tokens":250}`,
			wantCached: 750,
			wantRate:   0.75,
		},
		{
			name:       "no cache fields at all",
			usage:      `{"prompt_tokens":300,"completion_tokens":10,"total_tokens":310}`,
			wantCached: 0,
			wantRate:   0,
		},
		{
			name:       "cached exceeds prompt is clamped",
			usage:      `{"prompt_tokens":100,"completion_tokens":10,"total_tokens":110,"prompt_cache_hit_tokens":180}`,
			wantCached: 100,
			wantRate:   1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":` + tc.usage + `}`))
			}))
			defer server.Close()

			resp, err := NewOpenAI(server.URL, "", "test-model").Chat(context.Background(), Request{
				Messages: []schema.Message{{Role: schema.RoleUser, Content: "hi"}},
			})
			if err != nil {
				t.Fatalf("Chat: %v", err)
			}
			if got := resp.Usage.CachedTokens; got != tc.wantCached {
				t.Fatalf("CachedTokens = %d, want %d", got, tc.wantCached)
			}
			if got := resp.Usage.CacheHitRate(); got != tc.wantRate {
				t.Fatalf("CacheHitRate() = %v, want %v", got, tc.wantRate)
			}
		})
	}
}
