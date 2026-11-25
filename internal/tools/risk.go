package tools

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

// assessFileAction 把「作用在哪个 scope + 做什么」映射成三态判定。
//
// 分工：能不能做由这里判（只读目录 / 越界 → Denied）；要不要问交给授权层。
func assessFileAction(tool string, scope Scope, category RiskCategory, targets []string, reversible bool, summary string) Assessment {
	risk := Risk{
		Tool:       tool,
		Category:   category,
		Scope:      scope.Label,
		Targets:    append([]string(nil), targets...),
		Reversible: reversible,
		Summary:    summary,
	}
	if !scope.Writable {
		return Assessment{Verdict: VerdictDenied, Risk: risk, Reason: fmt.Sprintf("%s directory %s is read-only", scope.Label, scope.Dir)}
	}
	if scope.Sensitive {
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

// assessExec 评估「执行本轮写出的程序」。
func assessExec(workspace string, command string) Assessment {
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

// combineAssessments 合并一个动作涉及的多处 scope（如 rename 的 from/to、
// 批量删除的多个路径），取更严的判定，并把目标合到一起。
func combineAssessments(a, b Assessment) Assessment {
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
