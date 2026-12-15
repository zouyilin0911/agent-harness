package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/zouyilin0911/agent-harness/internal/llm"
	"github.com/zouyilin0911/agent-harness/internal/memory"
)

// systemPromptBase 是跨会话常量：越稳定的内容越靠前，缓存前缀才不会被改坏。
const systemPromptBase = "you are a minimal ai agent harness. use the provided tools to complete the task; when finished, call finish with a concise summary. all file paths are relative to the working directory shown in the <environment> block of the first user message and must not escape it."

// buildSystemPrompt 按「身份/规则 → 记忆快照 → 能力目录」的顺序拼接。
// 工作目录、平台、日期不进 system prompt：它们随会话变化，放在第一条 user 消息里，
// 否则跨会话永远无法命中缓存。
func buildSystemPrompt(factStore *memory.FactStore, memoryBudget int, promptExtras string, serverTools []llm.ServerTool) (string, int, error) {
	systemPrompt := systemPromptBase + networkGuidance(serverTools)
	snapshot, err := factStore.Snapshot(context.Background(), memoryBudget)
	if err != nil {
		return "", 0, fmt.Errorf("load memory snapshot failed: %w", err)
	}
	if snapshot != "" {
		systemPrompt += "\n\n" + snapshot
	}
	if promptExtras != "" {
		systemPrompt += "\n\n" + promptExtras
	}
	return systemPrompt, len(snapshot), nil
}

// networkGuidance 把服务端搜索工具的可用性明确写进 system prompt。
// 之前模型误判"没有联网工具"，改而写临时 Go 程序抓网页，既浪费步骤又留下待清理文件。
func networkGuidance(serverTools []llm.ServerTool) string {
	if len(serverTools) == 0 {
		return " No web search or URL fetch tool is available in this run; do not attempt network access through exec or temporary programs."
	}
	return " Web search and URL fetch use the built-in server-side tools deepseek_web_search and deepseek_read_url. They are enabled and free to call: use them for any up-to-date information instead of exec/curl or temporary programs. Avoid creating temporary files just to fetch data; if you must create one, say so first, and never retry a deletion the user has declined."
}

// joinPromptExtras 把若干 prompt 附加段拼起来，空的段直接丢掉。
func joinPromptExtras(parts ...string) string {
	kept := make([]string, 0, len(parts))
	for _, part := range parts {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			kept = append(kept, trimmed)
		}
	}
	return strings.Join(kept, "\n\n")
}
