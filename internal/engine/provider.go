package engine

import (
	"strings"
	"time"

	"github.com/zouyilin0911/agent-harness/internal/config"
	"github.com/zouyilin0911/agent-harness/internal/llm"
	"github.com/zouyilin0911/agent-harness/internal/schema"
)

// BuildProvider 按配置构建 provider：fake 离线 / 多模型路由 / 单模型。
// 与 cmd/harness.buildProvider 同口径（同一套 config 语义），但独立于 CLI 类型，
// 供 daemon 复用。重试收口到路由层，候选后端 MaxRetries=0。
func BuildProvider(fake bool, cfg config.Config, apiKey string) (llm.Provider, string, error) {
	if fake {
		return llm.NewDefaultFakeProvider(), "fake", nil
	}

	timeout := time.Duration(cfg.LLM.TimeoutSeconds) * time.Second
	if len(cfg.LLM.Models) > 0 {
		candidates := make([]llm.RoutedCandidate, 0, len(cfg.LLM.Models))
		primary := ""
		for _, m := range cfg.LLM.Models {
			if strings.TrimSpace(m.Model) == "" {
				continue
			}
			key := m.ResolveKey(cfg.LLM)
			p := llm.NewOpenAI(m.BaseURL, key, m.Model)
			p.MaxRetries = 0
			if timeout > 0 {
				p.Timeout = timeout
				p.Client.Timeout = timeout
			}
			if primary == "" {
				primary = m.Model
			}
			candidates = append(candidates, llm.RoutedCandidate{
				Name: m.Name, Model: m.Model, Priority: m.Priority,
				PriceRatio: m.PriceRatio, ContextLimit: m.ContextLimit, Provider: p,
			})
		}
		if len(candidates) == 0 {
			return nil, "", errNoValidModels
		}
		return llm.NewModelRouter(candidates, 0), primary, nil
	}

	if strings.TrimSpace(cfg.LLM.Model) == "" {
		return nil, "", errNoModel
	}
	p := llm.NewOpenAI(cfg.LLM.BaseURL, apiKey, cfg.LLM.Model)
	if timeout > 0 {
		p.Timeout = timeout
		p.Client.Timeout = timeout
	}
	return p, p.Model, nil
}

// ApprovalDemoScript 返回一条会触发远程审批的离线脚本（delete → finish），
// 仅供 M3 冒烟/前端联调：目标文件需预先存在于 workDir。
func ApprovalDemoScript(target string) []llm.Response {
	return []llm.Response{
		{Message: schema.Message{Role: schema.RoleAssistant,
			ToolCalls: []schema.ToolCall{{Name: "delete", Arguments: map[string]any{"path": target}}}},
			Usage: schema.Usage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15}},
		{Message: schema.Message{Role: schema.RoleAssistant,
			ToolCalls: []schema.ToolCall{{Name: "finish", Arguments: map[string]any{"summary": "deleted"}}}},
			Usage: schema.Usage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15}},
	}
}

var (
	errNoValidModels = &providerError{"llm: no valid models in llm.models"}
	errNoModel       = &providerError{"llm: model must not be empty"}
)

type providerError struct{ msg string }

func (e *providerError) Error() string { return e.msg }
