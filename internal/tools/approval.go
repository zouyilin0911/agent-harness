package tools

import "context"

// Approver 是一次人工确认回调：给出提示文本，返回是否允许。
// 由交互 REPL 注入；非交互模式不注入，危险操作默认拒绝。
//
// 现在工具不再直接调 Approver：授权链在 auth.go（策略 → 已授权 → 自动 → 人工），
// 这条旧接口只为兼容保留（测试与第三方注入），authorize() 会回退到它。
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
// 新代码请走 authorize(ctx, Request)：它支持策略、已授权与自动授权。
func Confirm(ctx context.Context, prompt string) bool {
	return authorize(ctx, Request{Tool: "confirm", Summary: prompt}).Allow
}
