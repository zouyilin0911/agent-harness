// Package llm 定义模型 Provider 抽象与 OpenAI 兼容实现。
//
// 接口只依赖 schema.Message 与 schema.ToolSpec，不绑定任何厂商 SDK。
package llm

import (
	"context"

	"github.com/zouyilin0911/agent-harness/internal/schema"
)

// ServerTool 是「服务端执行」的工具声明：模型自己决定何时调用，
// 调用过程与结果都在服务端完成，客户端只拿到最终回答与引用。
//
// DeepSeek 的联网工具走这条路时才免收工具调用费（自 2026-11-18 12:00 起，
// 模型触发的服务端搜索/抓取不计费，只按 token 计费）；直接请求
// /v1/tools/search 仍按次收费。这也是 web_search 选择内建而非 skill 的原因。
type ServerTool struct {
	Type string
	Name string
}

// DeepSeekWebSearch 返回 DeepSeek 服务端联网工具的声明：
// 文字搜索 + 网页阅读。是否真的联网由模型判断（tool_choice 不能强制指定）。
func DeepSeekWebSearch() []ServerTool {
	return []ServerTool{
		{Type: "deepseek_web_search", Name: "deepseek_web_search"},
		{Type: "deepseek_read_url", Name: "deepseek_read_url"},
	}
}

// Request 是一次模型调用请求。
type Request struct {
	Messages    []schema.Message
	Tools       []schema.ToolSpec
	ServerTools []ServerTool
	Temperature float64
	MaxTokens   int
}

// Response 是一次模型调用结果。
type Response struct {
	Message schema.Message
	Usage   schema.Usage
}

// Provider 是可替换的模型后端。
type Provider interface {
	// Name 返回后端名称，用于日志与审计。
	Name() string
	// Chat 同步生成一轮助手回复；实现必须尊重 ctx 取消。
	Chat(ctx context.Context, req Request) (*Response, error)
}

// StreamingProvider 是可选接口：支持 token 级流式输出的 provider 额外实现它。
// 不实现的 provider 自动走同步 Chat（loop 侧类型断言降级）。
//
// onDelta 每收到一个文本分片回调一次；返回时必须给出与 Chat 等价的完整 Response
// （含 tool_calls / usage），这样 loop 的统计、工具执行、审计逻辑完全不变。
// 实现必须尊重 ctx 取消，且在 SSE 不可用时返回 error 让调用方降级同步。
type StreamingProvider interface {
	ChatStream(ctx context.Context, req Request, onDelta func(string)) (*Response, error)
}
