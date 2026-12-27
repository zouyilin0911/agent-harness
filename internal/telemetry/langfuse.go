// Package telemetry 把 Harness 事件流投影到 OpenTelemetry / Langfuse。
//
// 设计约束（见 docs/architecture-v0.2.md §9）：
//   - 默认关闭；Langfuse 连不上、端点写不动都不能让 agent 主流程失败（fail-open）。
//   - 零第三方依赖：直接发 OTLP/HTTP JSON 到 Langfuse 的 /api/public/otel/v1/traces，
//     不引入 OTel Go SDK，保持 go.mod 纯标准库。
//   - 事实源仍是 calls.jsonl / events.jsonl；这里只是可视化投影。
//   - 默认不上传 prompt / 工具返回原文；只发脱敏后的有限预览（MaxContentChars）。
package telemetry

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/zouyilin0911/agent-harness/internal/config"
	"github.com/zouyilin0911/agent-harness/internal/logx"
	"github.com/zouyilin0911/agent-harness/internal/schema"
)

const (
	DefaultService  = "agent-harness"
	DefaultFlushMS  = 2000
	DefaultMaxChars = 2048
	batchSize       = 32
)

// openSpan 是「已开始、尚未闭环」的 span；闭环时一次性发完整 OTLP span。
type openSpan struct {
	spanID string
	parent string
	name   string
	kind   int
	start  string
	attrs  []otlpAttr
}

// LangfuseSink 实现 event.Sink，把同一 run 的事件组成一棵 OTLP span 树。
//
// 树形：run(root) → llm(generation) → tool(tool) → approval(event)
//
//	memory.compacted / run.error 挂在 root 下。
type LangfuseSink struct {
	cfg       config.TelemetryConfig
	runID     string
	sessionID string
	traceID   string
	rootID    string

	client *http.Client
	auth   string

	mu         sync.Mutex
	spans      []otlpSpan
	root       *openSpan
	steps      map[int]*openSpan
	stepGen    map[int]string // step → generation spanID（闭环后仍供 tool 挂父用）
	calls      map[string]*openSpan
	toolStep   map[int]string
	toolByName map[string]string // 最近打开的 tool span；审批事件可能不带 step
	warned     bool
	closed     bool
	stopCh     chan struct{}
	wg         sync.WaitGroup
}

var _ interface {
	Emit(schema.Event) error
	Close() error
} = (*LangfuseSink)(nil)

// NewLangfuseSink 创建 sink；未启用时返回 (nil, nil)，可直接传给 bus.AddSink。
func NewLangfuseSink(cfg config.TelemetryConfig, runID, threadID string) (*LangfuseSink, error) {
	if !cfg.Enabled {
		return nil, nil
	}
	if strings.TrimSpace(runID) == "" {
		return nil, fmt.Errorf("telemetry: runID is required")
	}
	if cfg.Endpoint == "" {
		cfg.Endpoint = config.DefaultLangfuseEndpoint
	}
	if cfg.ServiceName == "" {
		cfg.ServiceName = DefaultService
	}
	if cfg.FlushIntervalMS <= 0 {
		cfg.FlushIntervalMS = DefaultFlushMS
	}
	if cfg.MaxContentChars == 0 {
		cfg.MaxContentChars = DefaultMaxChars
	}

	sessionID := firstNonEmpty(cfg.SessionID, threadID, runID)
	rootID, err := newID(8)
	if err != nil {
		return nil, err
	}
	traceID, err := newID(16)
	if err != nil {
		return nil, err
	}

	s := &LangfuseSink{
		cfg:        cfg,
		runID:      runID,
		sessionID:  sessionID,
		traceID:    traceID,
		rootID:     rootID,
		client:     &http.Client{Timeout: 3 * time.Second},
		steps:      make(map[int]*openSpan),
		stepGen:    make(map[int]string),
		calls:      make(map[string]*openSpan),
		toolStep:   make(map[int]string),
		toolByName: make(map[string]string),
		stopCh:     make(chan struct{}),
	}
	if cfg.PublicKey != "" && cfg.SecretKey != "" {
		raw := cfg.PublicKey + ":" + cfg.SecretKey
		s.auth = "Basic " + base64.StdEncoding.EncodeToString([]byte(raw))
	} else if cfg.SecretKey != "" {
		s.auth = "Bearer " + cfg.SecretKey
	}

	s.wg.Add(1)
	go s.loop()
	return s, nil
}

func (s *LangfuseSink) loop() {
	defer s.wg.Done()
	ticker := time.NewTicker(time.Duration(s.cfg.FlushIntervalMS) * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-s.stopCh:
			return
		case <-ticker.C:
			s.flush()
		}
	}
}

// Emit 把事件转成 span 并缓存；导出失败只记一次警告，绝不返回错误影响主流程。
func (s *LangfuseSink) Emit(ev schema.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.handle(ev)
	if len(s.spans) >= batchSize {
		go s.flush()
	}
	return nil
}

// Close 关闭所有未闭环 span，停止定时刷新并做最后一次同步 flush。
func (s *LangfuseSink) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	close(s.stopCh)
	now := nowNano()
	for _, sp := range s.steps {
		s.finish(sp, now)
	}
	for _, sp := range s.calls {
		s.finish(sp, now)
	}
	if s.root != nil {
		s.finish(s.root, now)
	}
	pending := s.takePending()
	s.mu.Unlock()
	s.wg.Wait()
	if len(pending) > 0 {
		s.post(pending)
	}
	return nil
}

func (s *LangfuseSink) flush() {
	s.mu.Lock()
	pending := s.takePending()
	s.mu.Unlock()
	if len(pending) > 0 {
		s.post(pending)
	}
}

func (s *LangfuseSink) takePending() []otlpSpan {
	out := s.spans
	s.spans = nil
	return out
}

func (s *LangfuseSink) finish(sp *openSpan, end string) {
	if sp.start == "" {
		sp.start = end
	}
	s.spans = append(s.spans, otlpSpan{
		TraceID: s.traceID, SpanID: sp.spanID, ParentSpanID: sp.parent,
		Name: sp.name, Kind: sp.kind,
		StartTimeUnixNano: sp.start, EndTimeUnixNano: end,
		Attributes: append(s.commonAttrs(), sp.attrs...),
	})
}

// handle 在调用方持有 s.mu 时执行。
func (s *LangfuseSink) handle(ev schema.Event) {
	var data map[string]any
	if len(ev.Data) > 0 {
		_ = json.Unmarshal(ev.Data, &data)
	}
	now := nano(ev.Time)

	switch ev.Kind {
	case schema.KindRunStarted:
		s.root = &openSpan{
			spanID: s.rootID, name: "harness run", kind: 1, start: now,
			attrs: s.rootAttrs(data, ev.AgentID, ev.Time),
		}

	case schema.KindLLMRequest:
		if s.root == nil {
			s.ensureRoot(now)
		}
		step := intVal(data["step"])
		spanID, _ := newID(8)
		model := str(data["model"])
		name := "llm"
		if model != "" {
			name = "llm " + model
		}
		attrs := []otlpAttr{
			attr("langfuse.observation.type", "generation"),
			attr("gen_ai.operation.name", "chat"),
			intAttr("langfuse.observation.metadata.step", step),
		}
		if model != "" {
			attrs = append(attrs, attr("gen_ai.request.model", model))
		}
		if provider := str(data["provider"]); provider != "" {
			attrs = append(attrs, attr("gen_ai.system", provider))
		}
		if est := intVal(data["estimated_tokens"]); est > 0 {
			attrs = append(attrs, intAttr("langfuse.observation.metadata.estimated_tokens", est))
		}
		s.steps[step] = &openSpan{spanID: spanID, parent: s.rootID, name: name, kind: 3, start: now, attrs: attrs}
		s.stepGen[step] = spanID

	case schema.KindLLMResponse:
		step := intVal(data["step"])
		sp := s.steps[step]
		if sp == nil {
			if s.root == nil {
				s.ensureRoot(now)
			}
			spanID, _ := newID(8)
			sp = &openSpan{spanID: spanID, parent: s.rootID, name: "llm response", kind: 3, start: now,
				attrs: []otlpAttr{attr("langfuse.observation.type", "generation")}}
		}
		var usage schema.Usage
		if raw, ok := data["usage"]; ok {
			b, _ := json.Marshal(raw)
			_ = json.Unmarshal(b, &usage)
		}
		sp.attrs = append(sp.attrs,
			intAttr("gen_ai.usage.input_tokens", usage.PromptTokens),
			intAttr("gen_ai.usage.output_tokens", usage.CompletionTokens),
			intAttr("gen_ai.usage.total_tokens", usage.TotalTokens),
			attr("langfuse.observation.usage_details", usageJSON(usage)),
			intAttr("langfuse.observation.metadata.tool_calls", intVal(data["tool_calls"])),
			intAttr("langfuse.observation.metadata.content_len", intVal(data["content_len"])),
		)
		if usage.CachedTokens > 0 {
			sp.attrs = append(sp.attrs, intAttr("langfuse.observation.metadata.cached_tokens", usage.CachedTokens))
		}
		if v, ok := data["cache_hit_percent"]; ok {
			sp.attrs = append(sp.attrs, attr("langfuse.observation.metadata.cache_hit_percent", fmt.Sprint(v)))
		}
		if text := s.content(str(data["assistant"])); text != "" {
			sp.attrs = append(sp.attrs, attr("langfuse.observation.output", text))
		}
		s.finish(sp, now)
		delete(s.steps, step)

	case schema.KindToolCall:
		if s.root == nil {
			s.ensureRoot(now)
		}
		step := intVal(data["step"])
		callID := str(data["call_id"])
		tool := str(data["tool"])
		spanID, _ := newID(8)
		parent := s.rootID
		if gen, ok := s.stepGen[step]; ok {
			parent = gen
		}
		attrs := []otlpAttr{
			attr("langfuse.observation.type", "tool"),
			attr("gen_ai.tool.name", tool),
			intAttr("langfuse.observation.metadata.step", step),
		}
		if callID != "" {
			attrs = append(attrs, attr("gen_ai.tool.call.id", callID))
		}
		if args := s.content(rawJSON(data["arguments"])); args != "" {
			attrs = append(attrs, attr("langfuse.observation.input", args))
		}
		sp := &openSpan{spanID: spanID, parent: parent, name: "tool " + tool, kind: 3, start: now, attrs: attrs}
		if callID != "" {
			s.calls[callID] = sp
		} else {
			s.calls[fmt.Sprintf("step:%d:%s", step, tool)] = sp
		}
		s.toolStep[step] = spanID
		s.toolByName[tool] = spanID

	case schema.KindToolResult:
		step := intVal(data["step"])
		callID := str(data["call_id"])
		sp := s.calls[callID]
		if sp == nil {
			sp = s.calls[fmt.Sprintf("step:%d:%s", step, str(data["tool"]))]
		}
		if sp == nil {
			if s.root == nil {
				s.ensureRoot(now)
			}
			spanID, _ := newID(8)
			parent := s.rootID
			if gen, ok := s.stepGen[step]; ok {
				parent = gen
			}
			sp = &openSpan{spanID: spanID, parent: parent, name: "tool " + str(data["tool"]), kind: 3, start: now,
				attrs: []otlpAttr{attr("langfuse.observation.type", "tool"), attr("gen_ai.tool.name", str(data["tool"]))}}
		}
		if out := s.content(str(data["content"])); out != "" {
			sp.attrs = append(sp.attrs, attr("langfuse.observation.output", out))
		}
		if data["is_error"] == true {
			sp.attrs = append(sp.attrs, attr("langfuse.observation.level", "ERROR"))
			sp.attrs = append(sp.attrs, statusAttr("STATUS_CODE_ERROR", "tool returned error"))
		}
		s.finish(sp, now)
		if callID != "" {
			delete(s.calls, callID)
		} else {
			delete(s.calls, fmt.Sprintf("step:%d:%s", step, str(data["tool"])))
		}
		if name := str(data["tool"]); name != "" && s.toolByName[name] == sp.spanID {
			delete(s.toolByName, name)
		}

	case schema.KindApprovalDecision:
		if s.root == nil {
			s.ensureRoot(now)
		}
		step := intVal(data["step"])
		parent := s.rootID
		if tool, ok := s.toolStep[step]; ok {
			parent = tool
		} else if name := str(data["tool"]); name != "" && s.toolByName[name] != "" {
			// daemon 的 approval.decision 不带 step，按工具名回挂到最近打开的 tool span
			parent = s.toolByName[name]
		} else if gen, ok := s.stepGen[step]; ok {
			parent = gen
		}
		spanID, _ := newID(8)
		attrs := []otlpAttr{attr("langfuse.observation.type", "event")}
		for _, k := range []string{"tool", "category", "level", "scope", "grant", "decided_by", "reason"} {
			if v := str(data[k]); v != "" {
				attrs = append(attrs, attr("langfuse.observation.metadata."+k, v))
			}
		}
		if allow, ok := data["allow"].(bool); ok {
			attrs = append(attrs, attr("langfuse.observation.metadata.allow", fmt.Sprint(allow)))
		}
		s.spans = append(s.spans, otlpSpan{
			TraceID: s.traceID, SpanID: spanID, ParentSpanID: parent,
			Name: "approval " + str(data["tool"]), Kind: 1,
			StartTimeUnixNano: now, EndTimeUnixNano: now,
			Attributes: append(s.commonAttrs(), attrs...),
		})

	case schema.KindMemoryCompacted:
		if s.root == nil {
			s.ensureRoot(now)
		}
		spanID, _ := newID(8)
		attrs := []otlpAttr{attr("langfuse.observation.type", "event")}
		for _, k := range []string{"mode", "dropped", "tokens_before", "tokens_after"} {
			if v, ok := data[k]; ok {
				attrs = append(attrs, attr("langfuse.observation.metadata."+k, fmt.Sprint(v)))
			}
		}
		s.spans = append(s.spans, otlpSpan{
			TraceID: s.traceID, SpanID: spanID, ParentSpanID: s.rootID,
			Name: "memory.compacted", Kind: 1,
			StartTimeUnixNano: now, EndTimeUnixNano: now,
			Attributes: append(s.commonAttrs(), attrs...),
		})

	case schema.KindRunFinished:
		if s.root == nil {
			s.ensureRoot(now)
		}
		s.root.attrs = append(s.root.attrs,
			attr("langfuse.observation.output", s.content(str(data["summary"]))),
			attr("langfuse.trace.metadata.finish_reason", str(data["finish_reason"])),
			intAttr("langfuse.trace.metadata.steps", intVal(data["steps"])),
		)
		if v, ok := data["tool_calls"]; ok {
			s.root.attrs = append(s.root.attrs, attr("langfuse.trace.metadata.tool_calls", fmt.Sprint(v)))
		}
		if raw, ok := data["usage"]; ok {
			var usage schema.Usage
			b, _ := json.Marshal(raw)
			_ = json.Unmarshal(b, &usage)
			s.root.attrs = append(s.root.attrs, intAttr("langfuse.trace.metadata.total_tokens", usage.TotalTokens))
		}
		s.finish(s.root, now)
		s.root = nil

	case schema.KindRunError:
		if s.root == nil {
			s.ensureRoot(now)
		}
		msg := str(data["error"])
		if detail := s.content(str(data["detail"])); detail != "" {
			msg += ": " + detail
		}
		s.root.attrs = append(s.root.attrs,
			attr("langfuse.observation.level", "ERROR"),
			attr("langfuse.trace.metadata.error", s.content(msg)),
			statusAttr("STATUS_CODE_ERROR", msg),
		)
		s.finish(s.root, now)
		s.root = nil
	}
}

func (s *LangfuseSink) ensureRoot(now string) {
	s.root = &openSpan{
		spanID: s.rootID, name: "harness run", kind: 1, start: now,
		attrs: []otlpAttr{attr("langfuse.observation.type", "span")},
	}
}

func (s *LangfuseSink) rootAttrs(data map[string]any, agentID string, t time.Time) []otlpAttr {
	attrs := []otlpAttr{
		attr("langfuse.observation.type", "span"),
		attr("langfuse.trace.name", "harness run"),
		attr("langfuse.trace.metadata.start_unix", fmt.Sprint(t.Unix())),
	}
	if agentID != "" {
		attrs = append(attrs, attr("langfuse.trace.metadata.agent_id", agentID))
	}
	if model := str(data["model"]); model != "" {
		attrs = append(attrs, attr("langfuse.trace.metadata.model", model))
	}
	if text := s.content(str(data["task"])); text != "" {
		attrs = append(attrs, attr("langfuse.observation.input", text))
	}
	return attrs
}

// commonAttrs 把 session/run 属性挂到每个 span——Langfuse 要求这些属性
// 出现在所有 span 上，按 session 过滤与聚合才不会漏。
func (s *LangfuseSink) commonAttrs() []otlpAttr {
	return []otlpAttr{
		attr("langfuse.session.id", s.sessionID),
		attr("langfuse.trace.metadata.run_id", s.runID),
		attr("langfuse.trace.name", "harness run"),
	}
}

func (s *LangfuseSink) content(v string) string {
	if s.cfg.MaxContentChars < 0 || v == "" {
		return ""
	}
	return redactTruncate(v, s.cfg.MaxContentChars)
}

// post 同步发送一批 span；错误只警告一次。
func (s *LangfuseSink) post(spans []otlpSpan) {
	body := otlpPayload{ResourceSpans: []otlpResourceSpans{{
		Resource: otlpResource{Attributes: []otlpAttr{attr("service.name", s.cfg.ServiceName)}},
		ScopeSpans: []otlpScopeSpans{{
			Scope: otlpScope{Name: "agent-harness/telemetry", Version: "1.0.0"},
			Spans: spans,
		}},
	}}}
	b, err := json.Marshal(body)
	if err != nil {
		return
	}
	req, err := http.NewRequest(http.MethodPost, s.cfg.Endpoint, bytes.NewReader(b))
	if err != nil {
		s.warn(err)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-langfuse-ingestion-version", "4")
	if s.auth != "" {
		req.Header.Set("Authorization", s.auth)
	}
	if s.cfg.ProjectID != "" {
		req.Header.Set("langfuse-project-id", s.cfg.ProjectID)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		s.warn(err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		s.warn(fmt.Errorf("status %d", resp.StatusCode))
	}
}

func (s *LangfuseSink) warn(err error) {
	s.mu.Lock()
	if s.warned {
		s.mu.Unlock()
		return
	}
	s.warned = true
	s.mu.Unlock()
	logx.Warnf(context.Background(), "telemetry: langfuse export failed (continuing without traces): %v", err)
}

// --- OTLP/HTTP JSON 最小结构 ---

type otlpPayload struct {
	ResourceSpans []otlpResourceSpans `json:"resourceSpans"`
}
type otlpResourceSpans struct {
	Resource   otlpResource     `json:"resource"`
	ScopeSpans []otlpScopeSpans `json:"scopeSpans"`
}
type otlpResource struct {
	Attributes []otlpAttr `json:"attributes"`
}
type otlpScopeSpans struct {
	Scope otlpScope  `json:"scope"`
	Spans []otlpSpan `json:"spans"`
}
type otlpScope struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}
type otlpSpan struct {
	TraceID           string      `json:"traceId"`
	SpanID            string      `json:"spanId"`
	ParentSpanID      string      `json:"parentSpanId,omitempty"`
	Name              string      `json:"name"`
	Kind              int         `json:"kind"`
	StartTimeUnixNano string      `json:"startTimeUnixNano"`
	EndTimeUnixNano   string      `json:"endTimeUnixNano"`
	Attributes        []otlpAttr  `json:"attributes"`
	Status            *otlpStatus `json:"status,omitempty"`
}
type otlpStatus struct {
	Code    string `json:"code"`
	Message string `json:"message,omitempty"`
}
type otlpAttr struct {
	Key   string    `json:"key"`
	Value otlpValue `json:"value"`
}
type otlpValue struct {
	StringValue string `json:"stringValue,omitempty"`
	IntValue    string `json:"intValue,omitempty"`
}

func attr(key, value string) otlpAttr {
	return otlpAttr{Key: key, Value: otlpValue{StringValue: value}}
}

func intAttr(key string, value int) otlpAttr {
	return otlpAttr{Key: key, Value: otlpValue{IntValue: fmt.Sprint(value)}}
}

func statusAttr(code, msg string) otlpAttr {
	return attr("langfuse.observation.status_message", msg)
}

var (
	reBearer   = regexp.MustCompile(`(?i)Bearer\s+[A-Za-z0-9._~+/-]{8,}={0,2}`)
	reKey      = regexp.MustCompile(`\b(sk|pk)-[A-Za-z0-9_-]{10,}`)
	reKeyField = regexp.MustCompile(`(?i)"(api[_-]?key|secret[_-]?key|token|password)"\s*:\s*"[^"]*"`)
	reEnv      = regexp.MustCompile(`(?i)(api[_-]?key|token|password)\s*=\s*[^\s&"']{6,}`)
)

// redactTruncate 脱敏常见凭据形态后截断，避免密钥落到第三方观测平台。
func redactTruncate(s string, limit int) string {
	s = reBearer.ReplaceAllString(s, "Bearer [redacted]")
	s = reKey.ReplaceAllString(s, "[redacted]")
	s = reKeyField.ReplaceAllString(s, `"$1": "[redacted]"`)
	s = reEnv.ReplaceAllString(s, "$1=[redacted]")
	runes := []rune(s)
	if len(runes) > limit {
		return string(runes[:limit]) + "…"
	}
	return s
}

func newID(bytes int) (string, error) {
	buf := make([]byte, bytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("telemetry: random id: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

func nano(t time.Time) string {
	if t.IsZero() {
		t = time.Now().UTC()
	}
	return fmt.Sprint(t.UnixNano())
}

func nowNano() string { return nano(time.Now().UTC()) }

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}

func str(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func intVal(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		return int(x)
	case json.Number:
		n, _ := x.Int64()
		return int(n)
	}
	return 0
}

func rawJSON(v any) string {
	if v == nil {
		return ""
	}
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(b)
}

func usageJSON(u schema.Usage) string {
	b, _ := json.Marshal(map[string]int{
		"input": u.PromptTokens, "output": u.CompletionTokens,
		"total": u.TotalTokens, "cached": u.CachedTokens,
	})
	return string(b)
}
