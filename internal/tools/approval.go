package tools

import "context"

// Approver 是一次人工确认回调：给出提示文本，返回是否允许。
// 由交互 REPL 注入；非交互模式不注入，危险操作默认拒绝。
//
// 这一层目前只有"问人 y/N"一种决策，且提示语由各工具自己拼。要做自动授权，
// 按 docs/TODO.md #12 的三层拆分推进：风险校验（#11）产出 Risk →
// Authorizer{Authorize(Request) (Decision)}（once/session/always）→ 策略匹配；
// 工具只依赖 Authorizer，不再直接调 Confirm。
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

// Confirm 请求人工确认。没有注入 Approver 时一律拒绝（fail closed）——
// 让批处理/非交互 run 不会在无人值守时删文件。
func Confirm(ctx context.Context, prompt string) bool {
	a := ApproverFrom(ctx)
	if a == nil {
		return false
	}
	return a(prompt)
}
