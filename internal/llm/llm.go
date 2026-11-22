// Package llm 定义模型 Provider 抽象与 OpenAI 兼容实现。
//
// 接口只依赖 schema.Message 与 schema.ToolSpec，不绑定任何厂商 SDK。
package llm

import (
	"context"

	"github.com/zouyilin0911/ai_agent/internal/schema"
)

// Request 是一次模型调用请求。
type Request struct {
	Messages    []schema.Message
	Tools       []schema.ToolSpec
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
