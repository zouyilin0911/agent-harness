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
	"sync/atomic"
	"time"

	"github.com/zouyilin0911/agent-harness/internal/logx"
	"github.com/zouyilin0911/agent-harness/internal/schema"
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

	// MaxRetries 是单个 provider 内的重试次数。NewOpenAI 默认 maxRetries。
	// ModelRouter 模式下设为 0：重试交给路由层做（快速切下一优先级），
	// 避免「每模型内部重试 × 候选数」把故障时的请求数放大 N 倍。
	MaxRetries int

	// serverToolsOff 在网关拒绝服务端工具（400）后置位，避免每次请求都撞一次墙。
	// 用 int32 + atomic 而不是 atomic.Bool，保持对旧 Go 工具链的兼容。
	serverToolsOff int32
}

// NewOpenAI 创建 Provider。baseURL 形如 https://api.deepseek.com/v1。
func NewOpenAI(baseURL, apiKey, model string) *OpenAI {
	return &OpenAI{
		BaseURL:    strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		APIKey:     strings.TrimSpace(apiKey),
		Model:      strings.TrimSpace(model),
		Timeout:    requestTimeout,
		Client:     &http.Client{Timeout: requestTimeout},
		MaxRetries: maxRetries,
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

// ServerToolsBanned 报告该 provider 是否已因网关拒绝而关闭服务端工具。
func (p *OpenAI) ServerToolsBanned() bool { return atomic.LoadInt32(&p.serverToolsOff) != 0 }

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
	// 网关一旦拒绝过服务端工具，后续请求直接不再声明，避免每步都浪费一次往返。
	if len(req.ServerTools) > 0 && atomic.LoadInt32(&p.serverToolsOff) != 0 {
		req.ServerTools = nil
	}
	body, err := p.encodeRequest(req)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, p.timeout())
	defer cancel()

	url := p.BaseURL + "/chat/completions"
	maxAttempts := p.MaxRetries
	if maxAttempts < 0 {
		maxAttempts = 0
	}
	var lastErr error
	for attempt := 0; attempt <= maxAttempts; attempt++ {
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
			lastErr = &ClassError{Class: ClassRetryable, Err: fmt.Errorf("llm: request failed: %w", err)}
			if attempt < maxAttempts && ctx.Err() == nil {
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
			lastErr = &ClassError{Class: ClassRetryable, Err: fmt.Errorf("llm: read response failed: %w", readErr)}
			if attempt < maxAttempts && ctx.Err() == nil {
				if sleepErr := sleepContext(ctx, retryDelays[attempt]); sleepErr != nil {
					return nil, fmt.Errorf("llm: retry canceled: %w", sleepErr)
				}
				continue
			}
			return nil, lastErr
		}

		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			body := truncateBody(data)
			lastErr = wrapStatusError(resp.StatusCode, body,
				fmt.Sprintf("server returned status %d: %s", resp.StatusCode, body))
			// 配额耗尽是确定性错误：退避重试只会白等并浪费请求，直接返回交给上层告警。
			if Classify(lastErr) == ClassQuota {
				return nil, lastErr
			}
			if attempt < maxAttempts && ctx.Err() == nil {
				if sleepErr := sleepContext(ctx, retryDelays[attempt]); sleepErr != nil {
					return nil, fmt.Errorf("llm: retry canceled: %w", sleepErr)
				}
				continue
			}
			return nil, lastErr
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			// 部分 OpenAI 兼容网关不认识 DeepSeek 的服务端工具声明，会直接 400。
			// 这种情况下自动降级为「不带服务端工具」重试一次，并永久关闭该 provider 的
			// 服务端工具，避免把整个 run 拖死。
			if resp.StatusCode == http.StatusBadRequest && len(req.ServerTools) > 0 && atomic.LoadInt32(&p.serverToolsOff) == 0 {
				atomic.StoreInt32(&p.serverToolsOff, 1)
				logx.Warnf(ctx, "llm: gateway rejected server tools (400), retrying without them: %s", truncateBody(data))
				retry := req
				retry.ServerTools = nil
				return p.Chat(ctx, retry)
			}
			body := truncateBody(data)
			return nil, wrapStatusError(resp.StatusCode, body,
				fmt.Sprintf("server returned status %d: %s", resp.StatusCode, body))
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

	// 服务端联网工具原样透传：多轮时必须把 server_tool_calls（含 signature）回传，
	// 否则之前读过的网页不再进入上下文。
	ServerToolCalls  json.RawMessage `json:"server_tool_calls,omitempty"`
	Annotations      json.RawMessage `json:"annotations,omitempty"`
	ReasoningContent string          `json:"reasoning_content,omitempty"`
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

// openAITool 同时承载两种声明：
//   - 函数工具：{"type":"function","function":{...}}
//   - 服务端工具：{"type":"deepseek_web_search","name":"deepseek_web_search"}
type openAITool struct {
	Type     string              `json:"type"`
	Name     string              `json:"name,omitempty"`
	Function *openAIToolFunction `json:"function,omitempty"`
}

type openAIToolFunction struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

func (p *OpenAI) encodeRequest(req Request) ([]byte, error) {
	return p.encodeRequestWithStream(req, false)
}

// encodeRequestWithStream 与 encodeRequest 相同，但能设置 stream 标志（流式输出用）。
func (p *OpenAI) encodeRequestWithStream(req Request, stream bool) ([]byte, error) {
	messages := make([]openAIMessage, 0, len(req.Messages))
	for _, msg := range req.Messages {
		wire := openAIMessage{
			Role:             string(msg.Role),
			Content:          msg.Content,
			ToolCallID:       msg.ToolCallID,
			Name:             msg.Name,
			ServerToolCalls:  msg.ServerToolCalls,
			Annotations:      msg.Annotations,
			ReasoningContent: msg.ReasoningContent,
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

	tools := make([]openAITool, 0, len(req.Tools)+len(req.ServerTools))
	for _, spec := range req.Tools {
		params := spec.Parameters
		if len(params) == 0 {
			params = json.RawMessage(`{}`)
		}
		tools = append(tools, openAITool{
			Type: "function",
			Function: &openAIToolFunction{
				Name:        spec.Name,
				Description: spec.Description,
				Parameters:  params,
			},
		})
	}
	for _, st := range req.ServerTools {
		name := st.Name
		if name == "" {
			name = st.Type
		}
		tools = append(tools, openAITool{Type: st.Type, Name: name})
	}

	body, err := json.Marshal(openAIRequest{
		Model:       p.Model,
		Messages:    messages,
		Tools:       tools,
		Temperature: req.Temperature,
		MaxTokens:   req.MaxTokens,
		Stream:      stream,
	})
	if err != nil {
		return nil, fmt.Errorf("llm: encode request failed: %w", err)
	}
	return body, nil
}

// openAIUsage 是各家 usage 字段的超集，同步响应与 SSE chunk 共用。
type openAIUsage struct {
	PromptTokens     int                   `json:"prompt_tokens"`
	CompletionTokens int                   `json:"completion_tokens"`
	TotalTokens      int                   `json:"total_tokens"`
	ServerToolUse    *schema.ServerToolUse `json:"server_tool_use,omitempty"`

	// OpenAI 把缓存命中数藏在 prompt_tokens_details.cached_tokens 里。
	PromptTokensDetails *struct {
		CachedTokens int `json:"cached_tokens"`
	} `json:"prompt_tokens_details,omitempty"`

	// DeepSeek 在 usage 顶层直接给命中/未命中两个字段，两者之和等于 prompt_tokens。
	PromptCacheHitTokens  int `json:"prompt_cache_hit_tokens,omitempty"`
	PromptCacheMissTokens int `json:"prompt_cache_miss_tokens,omitempty"`

	// Anthropic 口径（input_tokens 不含缓存部分），留着兼容不认识的兼容端点。
	CacheReadInputTokens     int `json:"cache_read_input_tokens,omitempty"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens,omitempty"`
}

type openAIResponse struct {
	Choices []struct {
		Message openAIMessage `json:"message"`
	} `json:"choices"`
	Usage openAIUsage `json:"usage"`
}

// cachedTokensFromResponse 把各家字段归一成「命中 token 数」。
//
// 优先级按可靠性排：OpenAI 的 details → Anthropic 的 cache_read → DeepSeek 的
// hit 字段 → 用 prompt - miss 反推。最后统一夹到 [0, prompt]，任何脏数据都不
// 会让上层算出 >100% 的命中率。
func cachedTokensFromResponse(u openAIResponse) (cached, written int) {
	prompt := u.Usage.PromptTokens
	if u.Usage.PromptTokensDetails != nil {
		cached = u.Usage.PromptTokensDetails.CachedTokens
	}
	if cached == 0 {
		cached = u.Usage.CacheReadInputTokens
	}
	if cached == 0 {
		cached = u.Usage.PromptCacheHitTokens
	}
	if cached == 0 && u.Usage.PromptCacheMissTokens > 0 && prompt > u.Usage.PromptCacheMissTokens {
		cached = prompt - u.Usage.PromptCacheMissTokens
	}
	written = u.Usage.CacheCreationInputTokens
	if cached > prompt {
		cached = prompt
	}
	if cached < 0 {
		cached = 0
	}
	return cached, written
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
		Role:             schema.RoleAssistant,
		Content:          choice.Content,
		ServerToolCalls:  choice.ServerToolCalls,
		Annotations:      choice.Annotations,
		ReasoningContent: choice.ReasoningContent,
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

	cached, written := cachedTokensFromResponse(payload)
	usage := schema.Usage{
		PromptTokens:     payload.Usage.PromptTokens,
		CompletionTokens: payload.Usage.CompletionTokens,
		TotalTokens:      payload.Usage.TotalTokens,
		CachedTokens:     cached,
		CacheWriteTokens: written,
		ServerToolUse:    payload.Usage.ServerToolUse,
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
