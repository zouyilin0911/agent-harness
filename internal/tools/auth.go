package tools

import (
	"context"
	"fmt"
	"strings"
)

// Grant 是授权的有效期粒度。
type Grant string

const (
	// GrantOnce 只放行这一次。
	GrantOnce Grant = "once"
	// GrantSession 本次进程内有效（同一 run 不再重复问）。
	GrantSession Grant = "session"
	// GrantAlways 跨 run 有效（写入 approvals.json，默认 30 天）。
	GrantAlways Grant = "always"
)

// ScopeWorkspace 是主工作区的 label，自动授权只对它有条件放行。
const ScopeWorkspace = "workspace"

// Request 是一次结构化的授权申请。
// 用结构体而不是一句话：策略要按 tool / category / level / scope 匹配，审计也要能复盘。
type Request struct {
	Tool       string
	Category   RiskCategory
	Level      RiskLevel
	Scope      string
	Targets    []string
	Reversible bool
	// Summary 是给人看的一句话（弹确认时显示），必须包含关键目标。
	Summary string
	// Details 是补充说明（可回滚性、影响面），交互层可逐行展示。
	Details []string
	// Preview 用于覆盖前展示前几行 / diff，可选。
	Preview string
}

// NewRequest 从校验结果构造授权申请。
func NewRequest(assessment Assessment, summary string, details ...string) Request {
	risk := assessment.Risk
	return Request{
		Tool:       risk.Tool,
		Category:   risk.Category,
		Level:      risk.Level,
		Scope:      risk.Scope,
		Targets:    append([]string(nil), risk.Targets...),
		Reversible: risk.Reversible,
		Summary:    summary,
		Details:    details,
	}
}

// PromptText 返回给人看的一句话，保持与旧版 y/N 提示兼容。
func (r Request) PromptText() string { return r.Summary }

// Decision 是一次授权结果。
type Decision struct {
	Allow bool
	// Grant 只在 Allow 时有意义；空值按 once 处理。
	Grant     Grant
	Reason    string
	DecidedBy string // policy / grant / auto / human / system / error
}

// Authorizer 决定一次有副作用动作是否放行。
// 工具只依赖这个接口，具体实现可以是人工确认、规则、自动授权或它们的组合。
type Authorizer interface {
	Authorize(ctx context.Context, req Request) (Decision, error)
}

type authorizerKey struct{}

// WithAuthorizer 把授权器放进 ctx。
func WithAuthorizer(ctx context.Context, a Authorizer) context.Context {
	return context.WithValue(ctx, authorizerKey{}, a)
}

// AuthorizerFrom 从 ctx 取出授权器；没有则返回 nil。
func AuthorizerFrom(ctx context.Context) Authorizer {
	if a, ok := ctx.Value(authorizerKey{}).(Authorizer); ok {
		return a
	}
	return nil
}

// Effect 是策略规则的效果。
type Effect string

const (
	EffectAllow Effect = "allow"
	EffectDeny  Effect = "deny"
	// EffectAsk 表示交给后面的环节（已授权 / 自动 / 人工）。
	EffectAsk Effect = "ask"
)

// Rule 是一条静态策略；空字段表示通配。先匹配者生效。
type Rule struct {
	Tool     string
	Category RiskCategory
	Scope    string
	Effect   Effect
}

func (r Rule) matches(req Request) bool {
	if r.Tool != "" && r.Tool != req.Tool {
		return false
	}
	if r.Category != "" && r.Category != req.Category {
		return false
	}
	if r.Scope != "" && r.Scope != req.Scope {
		return false
	}
	return true
}

// AuditEvent 是一次授权决策的审计记录。
type AuditEvent struct {
	Tool      string       `json:"tool"`
	Category  RiskCategory `json:"category"`
	Level     RiskLevel    `json:"level"`
	Scope     string       `json:"scope"`
	Targets   []string     `json:"targets,omitempty"`
	Summary   string       `json:"summary"`
	Allow     bool         `json:"allow"`
	Grant     Grant        `json:"grant,omitempty"`
	DecidedBy string       `json:"decided_by"`
	Reason    string       `json:"reason,omitempty"`
}

// Engine 把「策略 → 已授权 → 自动授权 → 人工确认」串成一条决策链。
type Engine struct {
	Rules  []Rule
	Grants *GrantStore
	// Auto 为 true 时自动放行低风险、以及「中风险 + 工作区 + 可回滚」的动作。
	Auto bool
	// Ask 是人工确认通道；nil 表示无人值守（fail closed）。
	Ask func(Request) Decision
	// Audit 是决策审计出口，可为 nil。
	Audit func(AuditEvent)
}

// WithAsk 返回一个替换了确认通道的副本（交互模式按轮注入 scanner）。
func (e *Engine) WithAsk(ask func(Request) Decision) *Engine {
	copy := *e
	copy.Ask = ask
	return &copy
}

// Authorize 实现 Authorizer。
func (e *Engine) Authorize(_ context.Context, req Request) (Decision, error) {
	decision := e.decide(req)
	if e.Audit != nil {
		e.Audit(AuditEvent{
			Tool:      req.Tool,
			Category:  req.Category,
			Level:     req.Level,
			Scope:     req.Scope,
			Targets:   append([]string(nil), req.Targets...),
			Summary:   req.Summary,
			Allow:     decision.Allow,
			Grant:     decision.Grant,
			DecidedBy: decision.DecidedBy,
			Reason:    decision.Reason,
		})
	}
	return decision, nil
}

func (e *Engine) decide(req Request) Decision {
	for _, rule := range e.Rules {
		if !rule.matches(req) {
			continue
		}
		switch rule.Effect {
		case EffectDeny:
			return Decision{Allow: false, Reason: "denied by policy", DecidedBy: "policy"}
		case EffectAllow:
			return Decision{Allow: true, Grant: GrantOnce, Reason: "allowed by policy", DecidedBy: "policy"}
		}
		break // ask：进下一环
	}

	if e.Grants != nil {
		if entry, ok := e.Grants.Lookup(req); ok {
			return Decision{Allow: true, Grant: entry.Grant, Reason: "already granted", DecidedBy: "grant"}
		}
	}

	if e.Auto && autoAllowed(req) {
		return Decision{Allow: true, Grant: GrantSession, Reason: "auto: low-risk reversible action", DecidedBy: "auto"}
	}

	if e.Ask != nil {
		decision := e.Ask(req)
		if decision.DecidedBy == "" {
			decision.DecidedBy = "human"
		}
		if decision.Allow {
			if decision.Grant == "" {
				decision.Grant = GrantOnce
			}
			if e.Grants != nil {
				_ = e.Grants.Record(req, decision)
			}
		}
		return decision
	}

	return Decision{Allow: false, Reason: "no approval channel (non-interactive run)", DecidedBy: "system"}
}

// autoAllowed 是自动授权的边界：只放行可回滚、影响局限在工作区的动作。
func autoAllowed(req Request) bool {
	if req.Level == RiskLow {
		return true
	}
	return req.Level == RiskMedium && req.Scope == ScopeWorkspace && req.Reversible
}

// authorize 是工具侧的入口：优先用注入的 Authorizer，其次兼容旧的 Approver。
func authorize(ctx context.Context, req Request) Decision {
	if authorizer := AuthorizerFrom(ctx); authorizer != nil {
		decision, err := authorizer.Authorize(ctx, req)
		if err != nil {
			return Decision{Allow: false, Reason: err.Error(), DecidedBy: "error"}
		}
		return decision
	}
	if approver := ApproverFrom(ctx); approver != nil {
		if approver(req.PromptText()) {
			return Decision{Allow: true, Grant: GrantOnce, Reason: "approved by user", DecidedBy: "human"}
		}
		return Decision{Allow: false, Reason: "declined by user", DecidedBy: "human"}
	}
	return Decision{Allow: false, Reason: "no approval channel (non-interactive run)", DecidedBy: "system"}
}

// approvalChannel 报告当前 ctx 是否有确认通道（人工或授权器）。
func approvalChannel(ctx context.Context) bool {
	return AuthorizerFrom(ctx) != nil || ApproverFrom(ctx) != nil
}

// DeniedMessage 统一"被拒绝"时给模型看的措辞。
func DeniedMessage(decision Decision) string {
	reason := strings.TrimSpace(decision.Reason)
	if reason == "" {
		reason = "not granted"
	}
	return fmt.Sprintf("action canceled: human confirmation required but not granted (%s). Do NOT retry; report it and let the user decide.", reason)
}
