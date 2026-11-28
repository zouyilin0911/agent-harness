package main

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/zouyilin0911/ai_agent/internal/schema"
	"github.com/zouyilin0911/ai_agent/internal/termio"
)

// traceSink 把每一步压成一行打到 stderr：
//
//	→ read {"path":"internal/tools/builtin.go"}
//	← read ok 4.2KB 12ms
//	· llm #2 model=deepseek-chat msgs=12 est=8.1K ctx=120K tools=10 temp=0.7
//	· llm #2 in=8.0K out=312 cache=63%
//
// 目的：交互时能看见 agent 在干什么，但不像 -verbose 那样把整条事件 JSON 刷屏。
// 走 stderr，stdout 仍然只有最终回答 / 汇总，管道里不受污染。
type traceSink struct {
	out     io.Writer
	mu      sync.Mutex
	started map[string]time.Time
}

func newTraceSink(out io.Writer) *traceSink {
	return &traceSink{out: out, started: make(map[string]time.Time)}
}

// traceData 是 llm.* / tool.* 事件里本 sink 关心的字段。
type traceData struct {
	Step            int             `json:"step"`
	Model           string          `json:"model"`
	Provider        string          `json:"provider"`
	MessageCount    int             `json:"message_count"`
	HistoryMessages int             `json:"history_messages"`
	ToolCount       int             `json:"tool_count"`
	EstimatedTokens int             `json:"estimated_tokens"`
	ContextLimit    int             `json:"context_limit"`
	Temperature     float64         `json:"temperature"`
	Usage           *schema.Usage   `json:"usage"`
	ToolCalls       int             `json:"tool_calls"`
	Cumulative      int             `json:"cumulative_tokens"`
	CachedTokens    int             `json:"cached_tokens"`
	CacheHitPercent float64         `json:"cache_hit_percent"`
	CallID          string          `json:"call_id"`
	Tool            string          `json:"tool"`
	Arguments       json.RawMessage `json:"arguments"`
	Content         string          `json:"content"`
	IsError         bool            `json:"is_error"`
	Truncated       bool            `json:"truncated"`
	Clipped         bool            `json:"clipped"`
	Allow           bool            `json:"allow"`
	Grant           string          `json:"grant"`
	DecidedBy       string          `json:"decided_by"`
}

func (s *traceSink) Emit(ev schema.Event) error {
	var data traceData
	if len(ev.Data) > 0 {
		// 事件字段不全会导致 Unmarshal 失败（例如 tool.call 没有 usage），
		// 这里只在真正解析不了时放弃整行，不阻断主流程。
		if err := json.Unmarshal(ev.Data, &data); err != nil {
			return nil
		}
	}

	agent := ""
	if ev.AgentID != "" && ev.AgentID != "main" {
		agent = termio.Dim("[" + ev.AgentID + "] ")
	}

	switch ev.Kind {
	case schema.KindToolCall:
		s.mu.Lock()
		s.started[data.CallID] = time.Now()
		s.mu.Unlock()
		s.println(fmt.Sprintf("%s%s %s %s", agent,
			termio.Tool("→"),
			termio.Tool(data.Tool),
			termio.Dim(compactJSON(data.Arguments, 110))))

	case schema.KindToolResult:
		s.mu.Lock()
		started, ok := s.started[data.CallID]
		delete(s.started, data.CallID)
		s.mu.Unlock()

		status := termio.Success("ok")
		if data.IsError {
			status = termio.Error("ERROR")
		}
		meta := fmt.Sprintf("%s %dms", humanBytes(len(data.Content)), time.Since(started).Milliseconds())
		if !ok {
			meta = humanBytes(len(data.Content))
		}
		marks := make([]string, 0, 2)
		if data.Clipped {
			marks = append(marks, "clipped")
		}
		if data.Truncated {
			marks = append(marks, "truncated")
		}
		if len(marks) > 0 {
			meta += " " + strings.Join(marks, ",")
		}
		s.println(fmt.Sprintf("%s%s %s %s %s", agent,
			termio.Tool("←"), termio.Tool(data.Tool), status, termio.Dim(meta)))
		if data.IsError {
			if line := errorLine(data.Content); line != "" {
				s.println("  " + termio.Error(line))
			}
		}

	case schema.KindLLMRequest:
		s.println(fmt.Sprintf("%s%s #%d %s msgs=%d est=%s ctx=%s tools=%d temp=%s", agent,
			termio.LLM("·"), data.Step, termio.LLM(data.Model),
			data.MessageCount, humanTokens(data.EstimatedTokens),
			humanTokens(data.ContextLimit), data.ToolCount,
			trimFloat(data.Temperature)))

	case schema.KindLLMResponse:
		if data.Usage == nil {
			return nil
		}
		s.println(fmt.Sprintf("%s%s #%d in=%s out=%s cache=%s cum=%s", agent,
			termio.LLM("·"), data.Step,
			humanTokens(data.Usage.PromptTokens), humanTokens(data.Usage.CompletionTokens),
			percent(data.CacheHitPercent), humanTokens(data.Cumulative)))

	case schema.KindApprovalDecision:
		verdict := termio.Success("allow")
		if !data.Allow {
			verdict = termio.Error("deny")
		}
		s.println(fmt.Sprintf("%s%s approval %s tool=%s by=%s", agent,
			termio.Warn("?"), verdict, data.Tool, data.DecidedBy))

	case schema.KindMemoryCompacted:
		s.println(fmt.Sprintf("%s%s memory compacted", agent, termio.Dim("·")))

	case schema.KindRunError, schema.KindTaskFailed:
		s.println(fmt.Sprintf("%s%s %s %s", agent, termio.Error("!"), ev.Kind, termio.Dim(compactJSON(ev.Data, 110))))
	}
	return nil
}

func (*traceSink) Close() error { return nil }

func (s *traceSink) println(line string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fmt.Fprintln(s.out, line)
}

func compactJSON(raw json.RawMessage, limit int) string {
	if len(raw) == 0 {
		return "{}"
	}
	text := strings.Join(strings.Fields(string(raw)), " ")
	if len(text) > limit {
		text = text[:limit] + "…"
	}
	return text
}

func errorLine(text string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	if len(line) > 120 {
		line = line[:120] + "…"
	}
	return line
}

// humanBytes 把字节数压成 812B / 4.2KB / 1.3MB。
func humanBytes(n int) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%dB", n)
	case n < 1024*1024:
		return fmt.Sprintf("%.1fKB", float64(n)/1024)
	default:
		return fmt.Sprintf("%.1fMB", float64(n)/(1024*1024))
	}
}

// humanTokens 把 token 数压成 812 / 8.1K / 120K / 1.2M（整千整兆不补 .0）。
func humanTokens(n int) string {
	switch {
	case n < 1000:
		return fmt.Sprintf("%d", n)
	case n < 1000*1000:
		if n%1000 == 0 {
			return fmt.Sprintf("%dK", n/1000)
		}
		return fmt.Sprintf("%.1fK", float64(n)/1000)
	default:
		if n%1000000 == 0 {
			return fmt.Sprintf("%dM", n/1000000)
		}
		return fmt.Sprintf("%.1fM", float64(n)/1000000)
	}
}

func percent(value float64) string {
	if value == math.Trunc(value) {
		return fmt.Sprintf("%.0f%%", value)
	}
	return fmt.Sprintf("%.1f%%", value)
}

func trimFloat(value float64) string {
	text := fmt.Sprintf("%.2f", value)
	return strings.TrimRight(strings.TrimRight(text, "0"), ".")
}
