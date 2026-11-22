package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/zouyilin0911/ai_agent/internal/schema"
)

const (
	requestTimeout   = 120 * time.Second
	maxRetries       = 2
	maxResponseBytes = 8 << 20
)

var retryDelays = []time.Duration{500 * time.Millisecond, 1500 * time.Millisecond}

// OpenAI 是 OpenAI 兼容的 chat/completions Provider。
type OpenAI struct {
	BaseURL string
	APIKey  string
	Model   string
	Timeout time.Duration
	Client  *http.Client
}

// NewOpenAI 创建 Provider。baseURL 形如 https://api.deepseek.com/v1。
func NewOpenAI(baseURL, apiKey, model string) *OpenAI {
	return &OpenAI{
		BaseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		APIKey:  strings.TrimSpace(apiKey),
		Model:   strings.TrimSpace(model),
		Timeout: requestTimeout,
		Client:  &http.Client{Timeout: requestTimeout},
	}
}

// NewOpenAIFromEnv 从 LLM_BASE_URL / LLM_API_KEY / LLM_MODEL 读取配置。
func NewOpenAIFromEnv() (*OpenAI, error) {
	baseURL := strings.TrimSpace(os.Getenv("LLM_BASE_URL"))
	apiKey := strings.TrimSpace(os.Getenv("LLM_API_KEY"))
	model := strings.TrimSpace(os.Getenv("LLM_MODEL"))
	if baseURL == "" {
		return nil, errors.New("llm: LLM_BASE_URL is required")
	}
	if model == "" {
		return nil, errors.New("llm: LLM_MODEL is required")
	}
	return NewOpenAI(baseURL, apiKey, model), nil
}

// Name 实现 Provider。
func (*OpenAI) Name() string { return "openai" }

func (p *OpenAI) timeout() time.Duration {
	if p.Timeout > 0 {
		return p.Timeout
	}
	return requestTimeout
}

// Chat 实现 Provider。仅对 429、5xx 与网络错误重试，最多 2 次，指数退避。
func (p *OpenAI) Chat(ctx context.Context, req Request) (*Response, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if p.BaseURL == "" {
		return nil, errors.New("llm: base URL must not be empty")
	}
	if p.Model == "" {
		return nil, errors.New("llm: model must not be empty")
	}
	body, err := p.encodeRequest(req)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, p.timeout())
	defer cancel()

	url := p.BaseURL + "/chat/completions"
	var lastErr error
	for attempt := 0; attempt <= maxRetries; attempt++ {
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			return nil, fmt.Errorf("llm: build request failed: %w", err)
		}
		httpReq.Header.Set("Content-Type", "application/json")
		if p.APIKey != "" {
			httpReq.Header.Set("Authorization", "Bearer "+p.APIKey)
		}

		client := p.Client
		if client == nil {
			client = &http.Client{Timeout: p.timeout()}
		}
		resp, err := client.Do(httpReq)
		if err != nil {
			lastErr = fmt.Errorf("llm: request failed: %w", err)
			if attempt < maxRetries && ctx.Err() == nil {
				if sleepErr := sleepContext(ctx, retryDelays[attempt]); sleepErr != nil {
					return nil, fmt.Errorf("llm: retry canceled: %w", sleepErr)
				}
				continue
			}
			return nil, lastErr
		}

		data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
		resp.Body.Close()
		if readErr != nil {
			lastErr = fmt.Errorf("llm: read response failed: %w", readErr)
			if attempt < maxRetries && ctx.Err() == nil {
				if sleepErr := sleepContext(ctx, retryDelays[attempt]); sleepErr != nil {
					return nil, fmt.Errorf("llm: retry canceled: %w", sleepErr)
				}
				continue
			}
			return nil, lastErr
		}

		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			lastErr = fmt.Errorf("llm: server returned status %d: %s", resp.StatusCode, truncateBody(data))
			if attempt < maxRetries && ctx.Err() == nil {
				if sleepErr := sleepContext(ctx, retryDelays[attempt]); sleepErr != nil {
					return nil, fmt.Errorf("llm: retry canceled: %w", sleepErr)
				}
				continue
			}
			return nil, lastErr
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, fmt.Errorf("llm: server returned status %d: %s", resp.StatusCode, truncateBody(data))
		}
		return parseChatResponse(data)
	}
	return nil, lastErr
}

type openAIRequest struct {
	Model       string          `json:"model"`
	Messages    []openAIMessage `json:"messages"`
	Tools       []openAITool    `json:"tools,omitempty"`
	Temperature float64         `json:"temperature"`
	MaxTokens   int             `json:"max_tokens,omitempty"`
	Stream      bool            `json:"stream"`
}

type openAIMessage struct {
	Role       string           `json:"role"`
	Content    string           `json:"content"`
	ToolCalls  []openAIToolCall `json:"tool_calls,omitempty"`
	ToolCallID string           `json:"tool_call_id,omitempty"`
	Name       string           `json:"name,omitempty"`
}

type openAIToolCall struct {
	ID       string             `json:"id"`
	Type     string             `json:"type"`
	Function openAIFunctionCall `json:"function"`
}

type openAIFunctionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type openAITool struct {
	Type     string             `json:"type"`
	Function openAIToolFunction `json:"function"`
}

type openAIToolFunction struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

func (p *OpenAI) encodeRequest(req Request) ([]byte, error) {
	messages := make([]openAIMessage, 0, len(req.Messages))
	for _, msg := range req.Messages {
		wire := openAIMessage{
			Role:       string(msg.Role),
			Content:    msg.Content,
			ToolCallID: msg.ToolCallID,
			Name:       msg.Name,
		}
		for _, call := range msg.ToolCalls {
			args := []byte("{}")
			if call.Arguments != nil {
				b, err := json.Marshal(call.Arguments)
				if err != nil {
					return nil, fmt.Errorf("llm: encode tool arguments for %q failed: %w", call.Name, err)
				}
				args = b
			}
			wire.ToolCalls = append(wire.ToolCalls, openAIToolCall{
				ID:   call.ID,
				Type: "function",
				Function: openAIFunctionCall{
					Name:      call.Name,
					Arguments: string(args),
				},
			})
		}
		messages = append(messages, wire)
	}

	tools := make([]openAITool, 0, len(req.Tools))
	for _, spec := range req.Tools {
		params := spec.Parameters
		if len(params) == 0 {
			params = json.RawMessage(`{}`)
		}
		tools = append(tools, openAITool{
			Type: "function",
			Function: openAIToolFunction{
				Name:        spec.Name,
				Description: spec.Description,
				Parameters:  params,
			},
		})
	}

	body, err := json.Marshal(openAIRequest{
		Model:       p.Model,
		Messages:    messages,
		Tools:       tools,
		Temperature: req.Temperature,
		MaxTokens:   req.MaxTokens,
		Stream:      false,
	})
	if err != nil {
		return nil, fmt.Errorf("llm: encode request failed: %w", err)
	}
	return body, nil
}

type openAIResponse struct {
	Choices []struct {
		Message openAIMessage `json:"message"`
	} `json:"choices"`
	Usage struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
		TotalTokens      int `json:"total_tokens"`
	} `json:"usage"`
}

func parseChatResponse(data []byte) (*Response, error) {
	var payload openAIResponse
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, fmt.Errorf("llm: decode response failed: %w", err)
	}
	if len(payload.Choices) == 0 {
		return nil, errors.New("llm: response contains no choices")
	}
	choice := payload.Choices[0].Message
	msg := schema.Message{
		Role:    schema.RoleAssistant,
		Content: choice.Content,
	}
	for i, call := range choice.ToolCalls {
		id := call.ID
		if id == "" {
			id = fmt.Sprintf("call-%d", i+1)
		}
		args := make(map[string]any)
		if strings.TrimSpace(call.Function.Arguments) != "" {
			if err := json.Unmarshal([]byte(call.Function.Arguments), &args); err != nil {
				return nil, fmt.Errorf("llm: decode tool arguments for %q failed: %w", call.Function.Name, err)
			}
		}
		msg.ToolCalls = append(msg.ToolCalls, schema.ToolCall{
			ID:        id,
			Name:      call.Function.Name,
			Arguments: args,
		})
	}

	usage := schema.Usage{
		PromptTokens:     payload.Usage.PromptTokens,
		CompletionTokens: payload.Usage.CompletionTokens,
		TotalTokens:      payload.Usage.TotalTokens,
	}
	if usage.TotalTokens == 0 {
		usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
	}
	return &Response{Message: msg, Usage: usage}, nil
}

func sleepContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func truncateBody(data []byte) string {
	s := strings.TrimSpace(string(data))
	if len(s) > 512 {
		return s[:512] + "...[truncated]"
	}
	return s
}
