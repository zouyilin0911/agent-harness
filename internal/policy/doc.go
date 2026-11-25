// Package policy 是风险校验与授权决策层（L3）。
//
// 两块职责：
//
//   - 风险校验（risk.go）：把一次动作映射成 Risk（level / category / scope /
//     targets / reversible）与三态判定 safe / needs-approval / denied；
//     只读目录直接 denied，越界由上层 tools.Scopes 先挡。
//   - 授权决策（auth.go / grants.go）：Authorizer 接口 + Engine 决策链
//     策略 → 已授权 → 自动 → 人工，Decision 支持 once / session / always；
//     GrantStore 负责会话级与持久授权（~/.ai_agent/approvals.json，30 天过期）。
//
// 依赖纪律：本包不 import 任何业务包，调用方把目录标注转成 Target 传进来；
// 工具侧只依赖 Authorizer 接口，因此内置工具、技能、MCP 可共用同一条授权链。
package policy
