package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"

	"github.com/zouyilin0911/agent-harness/internal/logx"
	"github.com/zouyilin0911/agent-harness/internal/schema"
)

// ChatStream 实现 StreamingProvider：用 OpenAI 兼容的 SSE（stream=true）逐片返回文本。
//
// 设计取舍：
//   - 工具调用（含 finish）的 arguments 也是分片到达，这里按 index 累积，最后拼成完整
//     Response 交给 loop 走原有工具执行路径——流式只改变"文本何时可见"，不改变语义。
//   - usage 通常在最后一个 chunk（有的网关在 [DONE] 前一条），取到就用；取不到时降级为
//     按 content 长度粗估（total>0 即可，避免上层统计出现 0）。
//   - 任何 SSE 解析/网络错误都返回 error，由 loop 回退到同步 Chat（失败封顶）。
func (p *OpenAI) ChatStream(ctx context.Context, req Request, onDelta func(string)) (*Response, error) {
	body, err := p.encodeRequestWithStream(req, true)
	if err != nil {
		return nil, err
	}
	timeout := p.Timeout
	if timeout <= 0 {
		timeout = requestTimeout
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost,
		p.BaseURL+"/chat/completions", strings.NewReader(string(body)))
	if err != nil {
		return nil, fmt.Errorf("llm: stream request failed: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if p.APIKey != "" {
		httpReq.Header.Set("Authorization", "Bearer "+p.APIKey)
	}
	// 服务端工具被网关拒绝时同步路径会置位 serverToolsOff；流式沿用同一标志。
	if atomic.LoadInt32(&p.serverToolsOff) != 0 && len(req.ServerTools) > 0 {
		req.ServerTools = nil
		body, err = p.encodeRequestWithStream(req, true)
		if err != nil {
			return nil, err
		}
		httpReq, err = http.NewRequestWithContext(reqCtx, http.MethodPost,
			p.BaseURL+"/chat/completions", strings.NewReader(string(body)))
		if err != nil {
			return nil, fmt.Errorf("llm: stream retry request failed: %w", err)
		}
		httpReq.Header.Set("Content-Type", "application/json")
		if p.APIKey != "" {
			httpReq.Header.Set("Authorization", "Bearer "+p.APIKey)
		}
	}

	client := p.Client
	if client == nil {
		client = &http.Client{Timeout: timeout}
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("llm: stream http failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
		// 与同步路径一致：网关不认识服务端工具声明时 400，直接降级重试一次并永久关闭，
		// 避免依赖上层 loop 回退同步 Chat 才恢复。
		if resp.StatusCode == http.StatusBadRequest && len(req.ServerTools) > 0 &&
			atomic.LoadInt32(&p.serverToolsOff) == 0 {
			atomic.StoreInt32(&p.serverToolsOff, 1)
			logx.Warnf(ctx, "llm: gateway rejected server tools in stream (400), retrying without them: %s", truncateBody(data))
			retry := req
			retry.ServerTools = nil
			return p.ChatStream(ctx, retry, onDelta)
		}
		return nil, wrapStatusError(resp.StatusCode, truncateBody(data),
			fmt.Sprintf("stream: server returned status %d", resp.StatusCode))
	}
	contentType := strings.ToLower(resp.Header.Get("Content-Type"))
	if !strings.Contains(contentType, "text/event-stream") && !strings.Contains(contentType, "application/event-stream") {
		// 网关忽略 stream=true 时返回普通 JSON：直接报错，由 loop 降级到同步 Chat。
		return nil, fmt.Errorf("llm: stream not supported by gateway (content-type=%q)", contentType)
	}

	acc := newStreamAccumulator()
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		line := scanner.Text()
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" || data == "[DONE]" {
			continue
		}
		var chunk streamChunk
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			return nil, fmt.Errorf("llm: decode stream chunk failed: %w", err)
		}
		// 错误帧：{"error": {...}}
		if chunk.Error != nil {
			return nil, fmt.Errorf("llm: stream error: %s", chunk.Error.Message)
		}
		if len(chunk.Choices) == 0 {
			// 有些网关在最后一个 chunk 只给 usage，没有 choices。
			if chunk.Usage != nil {
				acc.usage = chunk.Usage
			}
			continue
		}
		delta := chunk.Choices[0].Delta
		if delta.Content != "" {
			acc.content.WriteString(delta.Content)
			if onDelta != nil {
				onDelta(delta.Content)
			}
		}
		if delta.ReasoningContent != "" {
			acc.reasoning.WriteString(delta.ReasoningContent)
		}
		for _, tc := range delta.ToolCalls {
			acc.addToolCall(tc)
		}
		acc.serverToolCalls = appendRawArray(ctx, acc.serverToolCalls, delta.ServerToolCalls)
		acc.annotations = appendRawArray(ctx, acc.annotations, delta.Annotations)
		if chunk.Usage != nil {
			acc.usage = chunk.Usage
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("llm: read stream failed: %w", err)
	}
	return acc.response()
}

// --- SSE chunk 结构 ---

type streamChunk struct {
	Choices []struct {
		Delta streamDelta `json:"delta"`
	} `json:"choices"`
	Usage *openAIUsage `json:"usage,omitempty"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

type streamDelta struct {
	Content          string           `json:"content"`
	ReasoningContent string           `json:"reasoning_content"`
	ToolCalls        []streamToolCall `json:"tool_calls"`

	// 服务端联网工具（DeepSeek web_search / read_url）的上下文也必须逐片保留：
	// 官方要求多轮把 server_tool_calls（含 signature）与 annotations 原样回传，
	// 否则之前读过的网页正文与引用不再进入上下文。网关可能整数组给，也可能逐元素给。
	ServerToolCalls json.RawMessage `json:"server_tool_calls,omitempty"`
	Annotations     json.RawMessage `json:"annotations,omitempty"`
}

type streamToolCall struct {
	Index    int    `json:"index"`
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

// streamAccumulator 累积流式分片，最后拼成完整 Response（与同步 Chat 等价）。
type streamAccumulator struct {
	content         strings.Builder
	reasoning       strings.Builder
	tools           map[int]*streamToolCall
	serverToolCalls []json.RawMessage
	annotations     []json.RawMessage
	usage           *openAIUsage
}

func newStreamAccumulator() *streamAccumulator {
	return &streamAccumulator{tools: map[int]*streamToolCall{}}
}

// appendRawArray 把一个 SSE 分片里的服务端工具/引用字段累积为数组元素。
// 网关可能一次给完整数组，也可能每个分片给一个元素，两种形态都兼容。
func appendRawArray(ctx context.Context, dst []json.RawMessage, raw json.RawMessage) []json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return dst
	}
	var items []json.RawMessage
	if err := json.Unmarshal(trimmed, &items); err == nil {
		return append(dst, items...)
	}
	var single json.RawMessage
	if err := json.Unmarshal(trimmed, &single); err == nil {
		return append(dst, single)
	}
	logx.Warnf(ctx, "llm: drop invalid streamed server tool context: %s", truncateBody(trimmed))
	return dst
}

func (a *streamAccumulator) addToolCall(tc streamToolCall) {
	existing := a.tools[tc.Index]
	if existing == nil {
		copy := tc
		a.tools[tc.Index] = &copy
		return
	}
	// 后续分片通常只带 arguments 片段，id/name 只有首片有。
	if tc.ID != "" {
		existing.ID = tc.ID
	}
	if tc.Function.Name != "" {
		existing.Function.Name = tc.Function.Name
	}
	existing.Function.Arguments += tc.Function.Arguments
}

func (a *streamAccumulator) response() (*Response, error) {
	msg := schema.Message{
		Role:             schema.RoleAssistant,
		Content:          a.content.String(),
		ReasoningContent: a.reasoning.String(),
	}
	if len(a.serverToolCalls) > 0 {
		b, err := json.Marshal(a.serverToolCalls)
		if err != nil {
			return nil, fmt.Errorf("llm: encode stream server_tool_calls failed: %w", err)
		}
		msg.ServerToolCalls = b
	}
	if len(a.annotations) > 0 {
		b, err := json.Marshal(a.annotations)
		if err != nil {
			return nil, fmt.Errorf("llm: encode stream annotations failed: %w", err)
		}
		msg.Annotations = b
	}
	// 按 index 排序，保证工具调用顺序稳定。
	for i := 0; i < len(a.tools); i++ {
		tc := a.tools[i]
		if tc == nil {
			continue
		}
		args := map[string]any{}
		if strings.TrimSpace(tc.Function.Arguments) != "" {
			if err := json.Unmarshal([]byte(tc.Function.Arguments), &args); err != nil {
				return nil, fmt.Errorf("llm: decode stream tool arguments for %q failed: %w", tc.Function.Name, err)
			}
		}
		id := tc.ID
		if id == "" {
			id = fmt.Sprintf("call-%d", i+1)
		}
		msg.ToolCalls = append(msg.ToolCalls, schema.ToolCall{
			ID: id, Name: tc.Function.Name, Arguments: args,
		})
	}

	usage := schema.Usage{}
	if a.usage != nil {
		// 复用同步路径的 usage 归一化：用 openAIResponse 包一层调 cachedTokensFromResponse。
		wrapper := openAIResponse{}
		wrapper.Usage.PromptTokens = a.usage.PromptTokens
		wrapper.Usage.CompletionTokens = a.usage.CompletionTokens
		wrapper.Usage.TotalTokens = a.usage.TotalTokens
		wrapper.Usage.ServerToolUse = a.usage.ServerToolUse
		wrapper.Usage.PromptTokensDetails = a.usage.PromptTokensDetails
		wrapper.Usage.PromptCacheHitTokens = a.usage.PromptCacheHitTokens
		wrapper.Usage.PromptCacheMissTokens = a.usage.PromptCacheMissTokens
		wrapper.Usage.CacheReadInputTokens = a.usage.CacheReadInputTokens
		wrapper.Usage.CacheCreationInputTokens = a.usage.CacheCreationInputTokens
		cached, written := cachedTokensFromResponse(wrapper)
		usage = schema.Usage{
			PromptTokens:     a.usage.PromptTokens,
			CompletionTokens: a.usage.CompletionTokens,
			TotalTokens:      a.usage.TotalTokens,
			CachedTokens:     cached,
			CacheWriteTokens: written,
			ServerToolUse:    a.usage.ServerToolUse,
		}
	}
	if usage.TotalTokens == 0 {
		usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
	}
	return &Response{Message: msg, Usage: usage}, nil
}
