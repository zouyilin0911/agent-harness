package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/zouyilin0911/agent-harness/internal/schema"
	"github.com/zouyilin0911/agent-harness/internal/termio"
)

// traceSink 只在工具调用前后各打一行到 stderr：
//
//	→ read {"path":"internal/tools/builtin.go"}
//	← read ok 4.2KB 12ms
//
// 大模型调用本身不打印（那是 -verbose 的原始事件行负责的事）：
// 每一步都打参数会淹没真正关心的"agent 动了什么"。走 stderr，
// stdout 仍然只有最终回答 / 汇总，管道里不受污染。
type traceSink struct {
	out     io.Writer
	mu      sync.Mutex
	started map[string]time.Time
}

func newTraceSink(out io.Writer) *traceSink {
	return &traceSink{out: out, started: make(map[string]time.Time)}
}

// traceData 是 tool.* / approval 事件里本 sink 关心的字段。
type traceData struct {
	CallID    string          `json:"call_id"`
	Tool      string          `json:"tool"`
	Arguments json.RawMessage `json:"arguments"`
	Content   string          `json:"content"`
	IsError   bool            `json:"is_error"`
	Truncated bool            `json:"truncated"`
	Clipped   bool            `json:"clipped"`
	Allow     bool            `json:"allow"`
	Grant     string          `json:"grant"`
	DecidedBy string          `json:"decided_by"`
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

	case schema.KindApprovalDecision:
		verdict := termio.Success("allow")
		if !data.Allow {
			verdict = termio.Error("deny")
		}
		grant := ""
		if data.Grant != "" {
			grant = " grant=" + data.Grant
		}
		s.println(fmt.Sprintf("%s%s approval %s tool=%s by=%s%s", agent,
			termio.Warn("?"), verdict, data.Tool, data.DecidedBy, grant))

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

func trimFloat(value float64) string {
	text := fmt.Sprintf("%.2f", value)
	return strings.TrimRight(strings.TrimRight(text, "0"), ".")
}
