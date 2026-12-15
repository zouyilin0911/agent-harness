package tools

import (
	"context"

	"github.com/zouyilin0911/agent-harness/internal/policy"
)

// Approver 是一次人工确认回调：给出提示文本，返回是否允许。
// 由交互 REPL 注入；非交互模式不注入，危险操作默认拒绝。
//
// 工具本身不再直接调 Approver：授权链在 internal/policy（策略 → 已授权 → 自动 → 人工），
// 这条旧接口只为兼容保留（测试与第三方注入），Authorize() 会回退到它。
type Approver func(prompt string) bool

type approverKey struct{}

// WithApprover 把确认回调放进 ctx，供危险工具读取。
func WithApprover(ctx context.Context, a Approver) context.Context {
	return context.WithValue(ctx, approverKey{}, a)
}

// ApproverFrom 从 ctx 取出确认回调；没有则返回 nil。
func ApproverFrom(ctx context.Context) Approver {
	if a, ok := ctx.Value(approverKey{}).(Approver); ok {
		return a
	}
	return nil
}

// Confirm 请求人工确认（旧接口，仅供兼容）。
// 新代码请走 Authorize(ctx, policy.Request)：它支持策略、已授权与自动授权。
func Confirm(ctx context.Context, prompt string) bool {
	return Authorize(ctx, policy.Request{Tool: "confirm", Summary: prompt}).Allow
}

// Authorize 是工具侧的统一入口：优先用注入的 Authorizer（policy.Engine），
// 其次兼容旧的 Approver，都没有则 fail closed。
// 内置工具与 MCP 适配器都走这里，保证"谁批的、批了什么"只有一个出口。
func Authorize(ctx context.Context, req policy.Request) policy.Decision {
	if authorizer := policy.AuthorizerFrom(ctx); authorizer != nil {
		decision, err := authorizer.Authorize(ctx, req)
		if err != nil {
			return policy.Decision{Allow: false, Reason: err.Error(), DecidedBy: "error"}
		}
		return decision
	}
	if approver := ApproverFrom(ctx); approver != nil {
		if approver(req.PromptText()) {
			return policy.Decision{Allow: true, Grant: policy.GrantOnce, Reason: "approved by user", DecidedBy: "human"}
		}
		return policy.Decision{Allow: false, Reason: "declined by user", DecidedBy: "human"}
	}
	return policy.Decision{Allow: false, Reason: "no approval channel (non-interactive run)", DecidedBy: "system"}
}

// approvalChannel 报告当前 ctx 是否有确认通道（人工或授权器）。
func approvalChannel(ctx context.Context) bool {
	return policy.AuthorizerFrom(ctx) != nil || ApproverFrom(ctx) != nil
}
