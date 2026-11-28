package policy

import "fmt"

// RiskLevel 是动作的风险档，决定自动授权能放行到哪一档。
type RiskLevel string

const (
	// RiskLow：可回滚、影响局限在工作区，例如新建文件。
	RiskLow RiskLevel = "low"
	// RiskMedium：工作区内的删除、执行自写程序等，影响可逆性差但仍限本工作区。
	RiskMedium RiskLevel = "medium"
	// RiskHigh：写软件运行目录（技能 / 记忆），会影响 agent 自己的行为。
	RiskHigh RiskLevel = "high"
)

// RiskCategory 是动作的副作用类型，用于策略匹配与审计。
type RiskCategory string

const (
	CategoryDelete        RiskCategory = "delete"
	CategoryOverwrite     RiskCategory = "overwrite"
	CategoryMove          RiskCategory = "move"
	CategoryExec          RiskCategory = "exec"
	CategoryWriteSoftware RiskCategory = "write-software"
	CategoryMCPCall       RiskCategory = "mcp-call"
	CategoryNetwork       RiskCategory = "network"
)

// Risk 描述一次动作的风险；它由校验层产出，不依赖调用方临时判断。
type Risk struct {
	Tool     string
	Category RiskCategory
	Level    RiskLevel
	// Scope 是 label（workspace / skills / memory / data）。
	Scope string
	// Targets 是被操作的对象（路径或命令），用于策略匹配与审计。
	Targets []string
	// Reversible 表示动作能否撤销（删除、执行都不可逆）。
	Reversible bool
	Summary    string
}

// Verdict 是校验层的三态结论。
type Verdict int

const (
	// VerdictSafe：无副作用或影响可忽略，直接执行。
	VerdictSafe Verdict = iota
	// VerdictNeedsApproval：有副作用，交由授权层决定。
	VerdictNeedsApproval
	// VerdictDenied：越界或只读，直接报错，不进授权层。
	VerdictDenied
)

// Assessment 是一次风险校验的结果。
type Assessment struct {
	Verdict Verdict
	Risk    Risk
	Reason  string
}

// NeedsApproval 报告这次校验是否需要走授权。
func (a Assessment) NeedsApproval() bool { return a.Verdict == VerdictNeedsApproval }

// Denied 报告这次校验是否被硬拒绝。
func (a Assessment) Denied() bool { return a.Verdict == VerdictDenied }

// Target 描述动作落在哪个目录上。用标注结构而不是 tools.Scope：
// policy 不 import 任何业务包，调用方把 Scope 转成 Target 传进来。
type Target struct {
	// Dir 是目录绝对路径，仅用于提示与排错。
	Dir string
	// Label 是 workspace / skills / memory / data 之类的标注。
	Label string
	// Writable 为 false 时直接硬拒绝。
	Writable bool
	// Sensitive 表示软件自己的运行目录：改了会影响下次启动的行为。
	Sensitive bool
}

// AssessFile 把「作用在哪个目录 + 做什么」映射成三态判定。
//
// 分工：能不能做由这里判（只读目录 / 越界 → Denied）；要不要问交给授权层。
func AssessFile(tool string, target Target, category RiskCategory, targets []string, reversible bool, summary string) Assessment {
	risk := Risk{
		Tool:       tool,
		Category:   category,
		Scope:      target.Label,
		Targets:    append([]string(nil), targets...),
		Reversible: reversible,
		Summary:    summary,
	}
	if !target.Writable {
		return Assessment{Verdict: VerdictDenied, Risk: risk, Reason: fmt.Sprintf("%s directory %s is read-only", target.Label, target.Dir)}
	}
	if target.Sensitive {
		// 软件自己的目录：改了会影响 agent 下次启动的行为，一律问人。
		risk.Level = RiskHigh
		if category == CategoryOverwrite || category == CategoryMove {
			risk.Category = CategoryWriteSoftware
		}
		return Assessment{Verdict: VerdictNeedsApproval, Risk: risk, Reason: "modifying a software runtime directory"}
	}
	switch category {
	case CategoryDelete:
		risk.Level = RiskMedium
		return Assessment{Verdict: VerdictNeedsApproval, Risk: risk, Reason: "deletion is not reversible"}
	}
	// 工作区内的覆盖 / 移动保持旧行为：直接放行，不弹确认。
	risk.Level = RiskLow
	return Assessment{Verdict: VerdictSafe, Risk: risk}
}

// AssessExec 评估「执行本轮写出的程序」。
func AssessExec(workspace string, command string) Assessment {
	return Assessment{
		Verdict: VerdictNeedsApproval,
		Risk: Risk{
			Tool:       "exec",
			Category:   CategoryExec,
			Level:      RiskMedium,
			Scope:      workspace,
			Targets:    []string{command},
			Reversible: false,
			Summary:    "execute self-written program: " + command,
		},
		Reason: "running code the agent wrote in this turn",
	}
}

func severity(v Verdict) int {
	switch v {
	case VerdictDenied:
		return 2
	case VerdictNeedsApproval:
		return 1
	default:
		return 0
	}
}

func levelRank(level RiskLevel) int {
	switch level {
	case RiskHigh:
		return 2
	case RiskMedium:
		return 1
	default:
		return 0
	}
}

// Combine 合并一个动作涉及的多处 scope（如 rename 的 from/to、
// 批量删除的多个路径），取更严的判定，并把目标合到一起。
func Combine(a, b Assessment) Assessment {
	pick := a
	takeB := severity(b.Verdict) > severity(a.Verdict) ||
		(severity(b.Verdict) == severity(a.Verdict) && levelRank(b.Risk.Level) > levelRank(a.Risk.Level))
	if takeB {
		pick = b
	}
	targets := append(append([]string(nil), a.Risk.Targets...), b.Risk.Targets...)
	pick.Risk.Targets = dedupeStrings(targets)
	return pick
}

func dedupeStrings(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	return out
}

// AssessMCPCall 评估一次 MCP 工具调用。
//
// MCP 服务器在安装时就被信任（command 会被直接 exec），所以默认不逐次询问；
// server.json 里 require_approval=true 的服务器，每次调用都走授权链。
// 目标只记 server / tool 两级：授权粒度是"这个服务器的这个工具"，
// 而不是某次调用的具体参数——否则每次都算出新 key，等于没法授权。
func AssessMCPCall(server, tool string) Assessment {
	return Assessment{
		Verdict: VerdictNeedsApproval,
		Risk: Risk{
			Tool:       "mcp:" + server,
			Category:   CategoryMCPCall,
			Level:      RiskHigh,
			Scope:      "mcp",
			Targets:    []string{server, tool},
			Reversible: false,
			Summary:    "call mcp tool " + server + "/" + tool + "?",
		},
		Reason: "this mcp server requires approval for every tool call",
	}
}

// AssessNetwork 评估一次网络出站（curl / git clone / npm install 之类）。
//
// 出站请求不可回滚，且把工作区数据带到外部，因此一律作为 high 风险要人点头；
// 需要放行时写 policy.json 的 allow 规则（category=network），而不是默认放开。
func AssessNetwork(scope, command string) Assessment {
	return Assessment{
		Verdict: VerdictNeedsApproval,
		Risk: Risk{
			Tool:       "exec",
			Category:   CategoryNetwork,
			Level:      RiskHigh,
			Scope:      scope,
			Targets:    []string{command},
			Reversible: false,
			Summary:    "allow network access: " + command + "?",
		},
		Reason: "network egress leaves the workspace and cannot be undone",
	}
}
