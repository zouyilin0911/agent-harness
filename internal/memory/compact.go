// Package memory 的历史压缩：把过长的会话切成「摘要 + 最近窗口」。
//
// 为什么必须压缩：每一步都要把完整历史重新发给模型，成本是
// Σ(第 i 步的 prompt_tokens)，历史线性增长时总成本就是 O(步数²)。
// 实测一个 30 步的会话：单次上下文最大 40K，累计却烧掉 875K token。
//
// 这里刻意采用「确定性压缩」而不是「再调一次 LLM 做摘要」：
//   - 摘要调用本身要花钱，且失败会阻塞主流程；
//   - 被丢弃的头部大多是工具输出，本来就不该进长期上下文；
//   - 需要真正记住的内容（用户要什么、调过哪些工具、结论是什么）
//     可以用模板拼出来，信息密度足够。
package memory

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/zouyilin0911/ai_agent/internal/schema"
)

const (
	// compactMarker 是压缩摘要消息的固定前缀，用于识别"已经是摘要"的消息。
	compactMarker = "[earlier conversation compacted"

	defaultKeepRecent   = 10
	defaultToolClip     = 1200
	defaultHeaderChars  = 200
	maxDigestUserAsks   = 12
	maxDigestAssistants = 2
	maxDigestAssistant  = 400
)

// CompactPolicy 控制一次压缩的力度。
type CompactPolicy struct {
	// TargetTokens 是目标估算 token 上限；<=0 表示不做阈值判断，直接压缩一次。
	TargetTokens int
	// KeepRecentMessages 是尾部原样保留的消息条数。
	KeepRecentMessages int
	// ToolResultChars 是尾部较旧工具结果保留的字符数。
	ToolResultChars int
	// HeaderChars 是摘要里每条用户请求保留的字符数。
	HeaderChars int
}

// CompactStats 是压缩前后的对比，用于事件与日志。
type CompactStats struct {
	Compacted    bool
	Dropped      int
	CountBefore  int
	CountAfter   int
	TokensBefore int
	TokensAfter  int
}

// Compact 压缩 store 中的历史。store 必须实现 Rewriter，否则返回错误。
//
// 压缩后的结构是：[摘要(user 消息)] + [最近 KeepRecentMessages 条]。
// 切点会向前推进到非 tool 消息，保证不会出现"孤立的 tool 结果"（OpenAI 协议
// 要求 role=tool 必须紧跟带 tool_calls 的 assistant）。
func Compact(ctx context.Context, store Store, policy CompactPolicy) (CompactStats, error) {
	if store == nil {
		return CompactStats{}, errors.New("memory: store is required")
	}
	rewriter, ok := store.(Rewriter)
	if !ok {
		return CompactStats{}, errors.New("memory: store does not implement Rewriter, cannot compact")
	}
	msgs, err := store.Messages(ctx)
	if err != nil {
		return CompactStats{}, fmt.Errorf("memory: read messages for compaction failed: %w", err)
	}

	stats := CompactStats{
		CountBefore:  len(msgs),
		TokensBefore: estimateMessagesTokens(msgs),
	}
	if len(msgs) == 0 {
		return stats, nil
	}
	if policy.TargetTokens > 0 && stats.TokensBefore <= policy.TargetTokens {
		return stats, nil
	}

	keep := policy.KeepRecentMessages
	if keep <= 0 {
		keep = defaultKeepRecent
	}

	toolClip := policy.ToolResultChars
	if toolClip <= 0 {
		toolClip = defaultToolClip
	}

	if keep >= len(msgs) {
		// 条数不多但单条很大（典型：一次 read_file 读了 1 MiB）。
		// 这时切窗口没有意义，只能裁剪已有工具结果。
		return trimInPlace(ctx, rewriter, msgs, toolClip, stats)
	}

	cut := len(msgs) - keep
	for cut < len(msgs) && msgs[cut].Role == schema.RoleTool {
		cut++
	}
	if cut == 0 || cut >= len(msgs) {
		return trimInPlace(ctx, rewriter, msgs, toolClip, stats)
	}

	head := msgs[:cut]
	tail := make([]schema.Message, len(msgs)-cut)
	copy(tail, msgs[cut:])

	// 最后两条保持原样（通常是刚发生的 assistant + tool），更早的做裁剪。
	for i := 0; i < len(tail)-2; i++ {
		if tail[i].Role != schema.RoleTool {
			continue
		}
		if clipped, ok := ClipToolResult(tail[i].Content, toolClip); ok {
			tail[i].Content = clipped
		}
	}
	// 服务端联网工具的 signature 里带着整页正文，同样只在最近两步保留。
	for i := 0; i < len(tail)-2; i++ {
		tail[i].ServerToolCalls = nil
		tail[i].Annotations = nil
	}

	digest := schema.Message{
		Role:    schema.RoleUser,
		Content: buildDigest(head, policy),
	}
	out := make([]schema.Message, 0, len(tail)+1)
	out = append(out, digest)
	out = append(out, tail...)

	if err := rewriter.Replace(ctx, out); err != nil {
		return stats, err
	}

	stats.Compacted = true
	stats.Dropped = len(head)
	stats.CountAfter = len(out)
	stats.TokensAfter = estimateMessagesTokens(out)
	return stats, nil
}

// trimInPlace 在「条数不够切窗口」时就地裁剪：只动旧的工具结果与服务端工具载荷。
//
// 这是单条消息过大（一次 read_file 读满 1 MiB）时的兜底手段。
func trimInPlace(ctx context.Context, rewriter Rewriter, msgs []schema.Message, toolClip int, stats CompactStats) (CompactStats, error) {
	out := make([]schema.Message, len(msgs))
	copy(out, msgs)

	changed := 0
	for i := 0; i < len(out)-2; i++ {
		if out[i].Role == schema.RoleTool {
			if clipped, ok := ClipToolResult(out[i].Content, toolClip); ok {
				out[i].Content = clipped
				changed++
			}
		}
		if len(out[i].ServerToolCalls) > 0 || len(out[i].Annotations) > 0 {
			out[i].ServerToolCalls = nil
			out[i].Annotations = nil
			changed++
		}
	}
	if changed == 0 {
		return stats, nil
	}
	if err := rewriter.Replace(ctx, out); err != nil {
		return stats, err
	}
	stats.Compacted = true
	stats.CountAfter = len(out)
	stats.TokensAfter = estimateMessagesTokens(out)
	return stats, nil
}

// buildDigest 把被丢弃的头部压成一段结构化摘要。
func buildDigest(head []schema.Message, policy CompactPolicy) string {
	headerChars := policy.HeaderChars
	if headerChars <= 0 {
		headerChars = defaultHeaderChars
	}

	var userAsks []string
	var assistants []string
	var previousDigests []string
	toolOrder := make([]string, 0, 8)
	toolCounts := make(map[string]int)

	for _, msg := range head {
		switch msg.Role {
		case schema.RoleUser:
			text := strings.TrimSpace(msg.Content)
			if text == "" {
				continue
			}
			if strings.HasPrefix(text, compactMarker) {
				previousDigests = append(previousDigests, text)
				continue
			}
			userAsks = append(userAsks, oneLine(text, headerChars))
		case schema.RoleAssistant:
			for _, call := range msg.ToolCalls {
				if _, seen := toolCounts[call.Name]; !seen {
					toolOrder = append(toolOrder, call.Name)
				}
				toolCounts[call.Name]++
			}
			if text := strings.TrimSpace(msg.Content); text != "" {
				assistants = append(assistants, oneLine(text, maxDigestAssistant))
			}
		}
	}

	var b strings.Builder
	b.WriteString(compactMarker)
	b.WriteString(" to save context]\n")
	fmt.Fprintf(&b, "%d earlier messages were removed. Summary:\n", len(head))

	if len(previousDigests) > 0 {
		b.WriteString("\n[earlier summary carried forward]\n")
		for _, d := range previousDigests {
			b.WriteString(trimDigest(d))
			b.WriteString("\n")
		}
	}

	if len(userAsks) > 0 {
		start := 0
		if len(userAsks) > maxDigestUserAsks {
			start = len(userAsks) - maxDigestUserAsks
			fmt.Fprintf(&b, "\nuser requests (earlier %d omitted):\n", start)
		} else {
			b.WriteString("\nuser requests in order:\n")
		}
		for i := start; i < len(userAsks); i++ {
			fmt.Fprintf(&b, "%d. %s\n", i+1, userAsks[i])
		}
	}

	if len(toolOrder) > 0 {
		b.WriteString("\ntools used: ")
		for i, name := range toolOrder {
			if i > 0 {
				b.WriteString(", ")
			}
			fmt.Fprintf(&b, "%s x%d", name, toolCounts[name])
		}
		b.WriteString("\n")
	}

	if len(assistants) > 0 {
		start := len(assistants) - maxDigestAssistants
		if start < 0 {
			start = 0
		}
		b.WriteString("\nlast assistant notes from the removed part:\n")
		for _, text := range assistants[start:] {
			fmt.Fprintf(&b, "- %s\n", text)
		}
	}

	b.WriteString("\ntool outputs from those steps were removed to save context; re-run a tool if you need that data again.")
	return b.String()
}

// trimDigest 截断旧摘要，避免摘要叠加后无限膨胀。
func trimDigest(digest string) string {
	const max = 1200
	if len(digest) <= max {
		return digest
	}
	return safePrefix(digest, max) + "...[digest truncated]"
}

// ClipToolResult 把过长的工具输出裁成「保留开头 + 保留结尾 + 中间省略」。
//
// 只留开头会丢掉命令的结论（退出码/汇总往往在末尾），只留结尾会丢掉
// 文件头和路径信息，所以两头都留。
func ClipToolResult(content string, limit int) (string, bool) {
	if limit <= 0 || len(content) <= limit {
		return content, false
	}
	headLen := limit * 2 / 3
	tailLen := limit - headLen
	if tailLen <= 0 {
		return safePrefix(content, limit) + "\n...[truncated]", true
	}
	head := safePrefix(content, headLen)
	tail := safeSuffix(content, tailLen)
	omitted := len(content) - len(head) - len(tail)
	if omitted <= 0 {
		return content, false
	}
	return fmt.Sprintf("%s\n...[%d bytes clipped to save context]...\n%s", head, omitted, tail), true
}

// safePrefix 取不超过 n 字节的前缀，且不切断 UTF-8 字符。
func safePrefix(s string, n int) string {
	if n >= len(s) {
		return s
	}
	if n <= 0 {
		return ""
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// safeSuffix 取不超过 n 字节的后缀，且不切断 UTF-8 字符。
func safeSuffix(s string, n int) string {
	if n >= len(s) {
		return s
	}
	if n <= 0 {
		return ""
	}
	i := len(s) - n
	for i < len(s) && !utf8.RuneStart(s[i]) {
		i++
	}
	if i >= len(s) {
		return ""
	}
	return s[i:]
}

// oneLine 把多行文本压成单行并截断，用于摘要。
func oneLine(text string, limit int) string {
	text = strings.Join(strings.Fields(text), " ")
	if limit > 0 && len(text) > limit {
		return safePrefix(text, limit) + "..."
	}
	return text
}
