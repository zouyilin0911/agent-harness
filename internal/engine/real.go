package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/zouyilin0911/agent-harness/internal/blob"
	"github.com/zouyilin0911/agent-harness/internal/config"
	"github.com/zouyilin0911/agent-harness/internal/event"
	"github.com/zouyilin0911/agent-harness/internal/llm"
	"github.com/zouyilin0911/agent-harness/internal/logx"
	"github.com/zouyilin0911/agent-harness/internal/loop"
	"github.com/zouyilin0911/agent-harness/internal/memory"
	"github.com/zouyilin0911/agent-harness/internal/policy"
	"github.com/zouyilin0911/agent-harness/internal/sandbox"
	"github.com/zouyilin0911/agent-harness/internal/schema"
	"github.com/zouyilin0911/agent-harness/internal/telemetry"
	"github.com/zouyilin0911/agent-harness/internal/tools"
)

// RealRunner 用真实执行内核跑 turn：real loop.Engine + 内置工具 + 事件总线。
//
// 范围（M2 最小端到端切片，刻意收窄以便先验证链路）：
//   - Provider 由外部注入（daemon 侧按 config 构建 real/fake），本类型不碰 api_key。
//   - 工具集 = 内置工具（read/write/edit/list/search/move/delete/exec/finish）+ local 沙箱。
//   - 不含技能 / MCP / 子 agent / 记忆事实库 / worktree——这些是 M4+ 的装配，
//     补全后 Runner 接口不变，daemon 无感。
//   - recordAssistant=true：LLMResponse 事件带 assistant 原文，用于产出 item/delta。
//     注意这是「每步一条」的粗粒度流式，不是 token 级 SSE；token 级流式需 provider 层支持，
//     登记为债，等真实使用反馈再决定是否投入。
//
// AuthorizerFactory 按 thread/turn 构造授权器（M3 远程审批桥）。
// 返回 nil 表示该轮无人值守（fail-closed）。
type AuthorizerFactory func(threadID, turnID string) policy.Authorizer

type RealRunner struct {
	cfg         config.Config
	provider    llm.Provider
	dataDir     string
	workDir     string
	model       string
	authFactory AuthorizerFactory // 可选：远程审批桥（M3）
	assembly    *assembly         // M4 后半：持久装配（记忆真源 + skills/MCP）

	mu     sync.Mutex
	closed bool
	// steers: 运行中 turnID → 该 turn 的消息存储（turn.steer 追加指令用）。
	steers map[string]*memory.JSONLStore
}

// RealConfig 是构造 RealRunner 的输入。
type RealConfig struct {
	Cfg        config.Config
	Provider   llm.Provider
	DataDir    string
	WorkDir    string
	Model      string
	Authorizer AuthorizerFactory // 可选，远程审批桥
}

// NewRealRunner 构造真实执行内核。provider 必填；其余字段有默认值。
func NewRealRunner(rc RealConfig) (*RealRunner, error) {
	if rc.Provider == nil {
		return nil, errors.New("engine: real runner requires a provider")
	}
	if strings.TrimSpace(rc.DataDir) == "" {
		rc.DataDir = "var"
	}
	if strings.TrimSpace(rc.WorkDir) == "" {
		rc.WorkDir = "."
	}
	if strings.TrimSpace(rc.Model) == "" {
		rc.Model = rc.Cfg.LLM.Model
	}
	if err := ensureDir(rc.DataDir); err != nil {
		return nil, err
	}
	// M4 后半：建立持久装配。用 local 沙箱 runner 同时满足 Runner/ArgvRunner。
	pol := sandbox.DefaultPolicy()
	pol.WorkDir = rc.WorkDir
	sharedRunner, err := sandbox.NewLocalRunner(pol)
	if err != nil {
		return nil, fmt.Errorf("engine: init shared runner failed: %w", err)
	}
	asm := newAssembly(context.Background(), rc.Cfg, rc.DataDir, rc.WorkDir, sharedRunner)
	return &RealRunner{
		cfg: rc.Cfg, provider: rc.Provider,
		dataDir: rc.DataDir, workDir: rc.WorkDir, model: rc.Model,
		authFactory: rc.Authorizer, assembly: asm,
		steers: make(map[string]*memory.JSONLStore),
	}, nil
}

// Run 用真实 loop 引擎执行一轮，把 loop 事件桥接到 EmitFunc。
//
// 事件映射（对齐 protocol item 类型）：
//   - KindRunStarted      → item/started（由 SessionStore.EmitItem 处理）
//   - KindLLMResponse     → item/delta（assistant.content，若本步有文本）
//   - KindToolCall/Result → 由 SessionStore 可选投影（M5）；这里只桥接不改状态
//   - KindRunFinished     → 结果由 RunResult 承载，SessionStore.CompleteTurnItems 收尾
func (r *RealRunner) Run(ctx context.Context, req RunRequest, emit EmitFunc) (RunResult, error) {
	r.mu.Lock()
	closed := r.closed
	r.mu.Unlock()
	if closed {
		return RunResult{}, errors.New("engine: real runner closed")
	}

	// 脚本化 provider（fake）在 daemon 里跨 turn 复用，必须在每轮开头重置游标，
	// 否则第二条消息就会 "fake script exhausted"。真实 provider 不实现此接口，无影响。
	if resettable, ok := r.provider.(interface{ Reset() }); ok {
		resettable.Reset()
	}

	// 1) 事件总线：把 loop 事件桥到协议通知（经 emit 回调）。
	bus := event.NewBus()
	defer bus.Close()
	bridge := &eventBridge{emit: emit, threadID: req.ThreadID, turnID: req.TurnID}
	bus.AddSink(bridge)

	// M4 后半：挂 calls.jsonl 事实源 sink（数据页 usage/monitor/audit 依赖）。
	if err := addCallLogSink(bus, r.dataDir, req.ThreadID); err != nil {
		return RunResult{}, err
	}
	// 可选 Langfuse/OTLP 出口：daemon 用 threadID 作为 session，导出失败只警告。
	if sink, err := telemetry.NewLangfuseSink(r.cfg.Telemetry, req.TurnID, req.ThreadID); err != nil {
		logx.Warnf(context.Background(), "telemetry: init langfuse sink failed (continuing): %v", err)
	} else if sink != nil {
		bus.AddSink(sink)
	}
	// 每轮 messages.jsonl（与 CLI 同约定），替代旧的进程内 MemStore。
	store, err := memory.NewRunJSONLStore(r.dataDir, req.TurnID)
	if err != nil {
		return RunResult{}, fmt.Errorf("engine: init message store failed: %w", err)
	}
	// turn.steer（追加指令）：注册本轮消息存储，运行中可从外部写入一条 user 消息，
	// loop 下一步 prepareMessages 读到它。turn 结束即注销。
	r.mu.Lock()
	if r.steers == nil {
		r.steers = make(map[string]*memory.JSONLStore)
	}
	r.steers[req.TurnID] = store
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.steers, req.TurnID)
		r.mu.Unlock()
	}()

	// 2) 沙箱 + 工具集（local 后端，最小可用）。
	pol := sandbox.DefaultPolicy()
	pol.WorkDir = r.workDir
	runner, err := sandbox.NewLocalRunner(pol)
	if err != nil {
		return RunResult{}, fmt.Errorf("engine: init sandbox failed: %w", err)
	}
	registry := tools.NewRegistry()
	for _, t := range tools.NewBuiltinSetWithScopes(r.workDir, nil, runner) {
		if err := registry.Register(t); err != nil {
			return RunResult{}, fmt.Errorf("engine: register tool %s: %w", t.Name(), err)
		}
	}
	// M4 后半：注册记忆工具（note/recall）+ skills/MCP 提供方工具；失败已在 assembly 内降级。
	r.assembly.registerExtras(ctx, registry, req.TurnID)

	// 4) blobs：大结果外置（与 CLI 行为一致）。
	blobs, err := blob.New(r.dataDir, req.TurnID)
	if err != nil {
		return RunResult{}, fmt.Errorf("engine: init blob store failed: %w", err)
	}
	if err := registry.Register(tools.NewReadBlobTool(blobs)); err != nil {
		return RunResult{}, fmt.Errorf("engine: register read_blob failed: %w", err)
	}

	// 5) loop 引擎。recordAssistant=true 才有文本用于 item/delta。
	model := req.Model
	if model == "" {
		model = r.model
	}
	// M4 后半：system prompt 注入记忆快照 + 技能/MCP 索引；记忆预算同 CLI。
	budget := r.cfg.Harness.MemoryBudgetChars
	if budget <= 0 {
		budget = 6000
	}
	engine, err := loop.New(loop.Options{
		RunID:           req.TurnID,
		AgentID:         "main",
		Model:           model,
		SystemPrompt:    r.assembly.buildPrompt(ctx, budget),
		EnvNotice:       envNoticeFor(r.workDir),
		Provider:        r.provider,
		Tools:           registry,
		Memory:          store,
		Bus:             bus,
		MaxSteps:        r.cfg.Harness.MaxSteps,
		MaxTokens:       r.cfg.Harness.MaxTokens,
		ContextLimit:    r.cfg.Harness.ContextLimit,
		CompactAtTokens: r.cfg.Harness.CompactAtTokens,
		ToolResultChars: r.cfg.Harness.ToolResultChars,
		Temperature:     r.cfg.LLM.Temperature,
		Blobs:           blobs,
		RecordAssistant: true,
	})
	if err != nil {
		return RunResult{}, fmt.Errorf("engine: init loop failed: %w", err)
	}

	// M3：把远程审批桥注入 ctx（工具经 tools.Authorize → policy.AuthorizerFrom 取用）。
	// 用 policy.Engine 包一层：规则/自动授权先判定，只有真正需要人工的才走远程桥。
	// baseCtx 是原始 turn ctx：闭包捕获它而非 runCtx，避免 runCtx 被重新赋值后递归捕获；
	// 同时保证 turn 取消能中断审批等待（P2-2：此前误用 context.Background()）。
	baseCtx := ctx
	runCtx := ctx
	if r.authFactory != nil {
		if remote := r.authFactory(req.ThreadID, req.TurnID); remote != nil {
			authEngine := &policy.Engine{
				Ask: func(preq policy.Request) policy.Decision {
					d, err := remote.Authorize(baseCtx, preq)
					if err != nil {
						return policy.Decision{Allow: false, Reason: err.Error(), DecidedBy: "system"}
					}
					return d
				},
				// M4 后半（P2-1）：审批决策落 calls.jsonl 事实源，与 CLI openRuntime 同口径。
				// 经 bus → CallLogSink 落盘，audit.list 才能看到 daemon 自己的审批。
				Audit: func(ev policy.AuditEvent) {
					_ = bus.Emit(schema.Event{
						RunID:   req.TurnID,
						AgentID: "main",
						Kind:    schema.KindApprovalDecision,
						Data:    schema.MarshalData(ev),
					})
				},
			}
			runCtx = policy.WithAuthorizer(ctx, authEngine)
		}
	}
	// 无人值守（无 authFactory）时也要落决策审计：给 Engine 补一个只带 Audit 的空壳，
	// 经 policy.WithAuthorizer 注入，使规则/自动/fail-closed 决策同样进 calls.jsonl。
	if r.authFactory == nil {
		auditOnly := &policy.Engine{
			Audit: func(ev policy.AuditEvent) {
				_ = bus.Emit(schema.Event{
					RunID:   req.TurnID,
					AgentID: "main",
					Kind:    schema.KindApprovalDecision,
					Data:    schema.MarshalData(ev),
				})
			},
		}
		runCtx = policy.WithAuthorizer(ctx, auditOnly)
	}

	result, runErr := engine.Run(runCtx, req.Input)
	out := RunResult{
		FinishedAt: time.Now(),
	}
	if result != nil {
		out.Output = result.Output
		out.Steps = result.Steps
		out.Usage = result.Usage
	}
	if runErr != nil {
		out.Err = runErr.Error()
		if ctx.Err() != nil {
			out.Canceled = true
		}
	}
	return out, runErr
}

// Steer 向运行中的 turn 追加一条用户指令（protocol turn.steer，不中断当前轮）。
// 指令写入该 turn 的消息流，loop 下一步 prepareMessages 会读到它。
func (r *RealRunner) Steer(turnID, instruction string) error {
	r.mu.Lock()
	store := r.steers[turnID]
	r.mu.Unlock()
	if store == nil {
		return fmt.Errorf("engine: turn %s is not running", turnID)
	}
	return store.Append(context.Background(), schema.Message{Role: schema.RoleUser, Content: instruction})
}

func (r *RealRunner) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil
	}
	r.closed = true
	if r.assembly != nil {
		r.assembly.Close(context.Background())
	}
	return nil
}

// eventBridge 把 schema.Event 转成 EmitFunc 回调。
type eventBridge struct {
	emit     EmitFunc
	threadID string
	turnID   string
}

func (b *eventBridge) Emit(ev schema.Event) error {
	if b.emit == nil {
		return nil
	}
	b.emit(b.threadID, b.turnID, ev)
	return nil
}

func (b *eventBridge) Close() error { return nil }

func envNoticeFor(workDir string) string {
	return fmt.Sprintf("<environment>\ncwd: %s\nplatform: unix\ndate: %s\n</environment>",
		workDir, time.Now().Format("2006-01-02"))
}

func ensureDir(path string) error {
	if err := mkdirAll(path); err != nil {
		return fmt.Errorf("engine: create data dir %s: %w", path, err)
	}
	return nil
}

// extractAssistantDelta 从 KindLLMResponse 事件里取 assistant 文本（供 SessionStore 使用）。
// 单独导出便于测试与 SessionStore 复用同一口径。
func extractAssistantDelta(ev schema.Event) string {
	var data struct {
		Assistant *schema.Message `json:"assistant"`
		Delta     string          `json:"delta"`
	}
	if err := json.Unmarshal(ev.Data, &data); err != nil {
		return ""
	}
	if data.Delta != "" {
		return data.Delta
	}
	if data.Assistant != nil {
		return data.Assistant.Content
	}
	return ""
}

// mkdirAll 用 filepath 包装 os.MkdirAll，集中导入。
func mkdirAll(path string) error {
	if path == "" || path == "." {
		return nil
	}
	return os.MkdirAll(filepath.Clean(path), 0o755)
}
