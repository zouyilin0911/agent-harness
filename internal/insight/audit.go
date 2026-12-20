package insight

import (
	"sort"
	"strings"
	"time"
)

// AuditEntry 对齐协议 audit.list（protocol-v1 §5.4）。
// kind: approval.decision | tool.call | run.error。
type AuditEntry struct {
	At        time.Time `json:"at"`
	Kind      string    `json:"kind"`
	Tool      string    `json:"tool,omitempty"`
	Category  string    `json:"category,omitempty"`
	Level     string    `json:"level,omitempty"`
	Scope     string    `json:"scope,omitempty"`
	Targets   []string  `json:"targets,omitempty"`
	Allow     *bool     `json:"allow,omitempty"`
	Grant     string    `json:"grant,omitempty"`
	DecidedBy string    `json:"decided_by,omitempty"`
	Reason    string    `json:"reason,omitempty"`
	RunID     string    `json:"run_id,omitempty"`
	ThreadID  string    `json:"thread_id,omitempty"`
}

// AuditList 从调用日志投影审计时间线。
// kind 过滤（空 = 全部）；limit<=0 不截断。结果按时间倒序（最新在前）。
func AuditList(calls []Call, kind string, limit int) []AuditEntry {
	kind = strings.ToLower(strings.TrimSpace(kind))
	entries := make([]AuditEntry, 0, len(calls))
	for _, c := range calls {
		e, ok := toAudit(c)
		if !ok {
			continue
		}
		if kind != "" && !strings.EqualFold(e.Kind, kind) {
			continue
		}
		entries = append(entries, e)
	}
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].At.After(entries[j].At) })
	if limit > 0 && len(entries) > limit {
		entries = entries[:limit]
	}
	return entries
}

func toAudit(c Call) (AuditEntry, bool) {
	switch c.Kind {
	case "approval.decision":
		e := AuditEntry{
			At: c.Time, Kind: c.Kind, Tool: c.Tool, Category: c.Category,
			Level: c.Level, Scope: c.Scope, Targets: c.Targets,
			Allow: c.Allow, Grant: c.Grant, DecidedBy: c.DecidedBy,
			Reason: c.Reason, RunID: c.RunID, ThreadID: c.ThreadID,
		}
		return e, true
	case "tool.call":
		e := AuditEntry{
			At: c.Time, Kind: c.Kind, Tool: c.Tool, Category: c.Category,
			Targets: c.Targets, RunID: c.RunID, ThreadID: c.ThreadID,
		}
		return e, true
	case "run.error":
		e := AuditEntry{At: c.Time, Kind: c.Kind, Reason: c.Reason, RunID: c.RunID, ThreadID: c.ThreadID}
		return e, true
	default:
		return AuditEntry{}, false
	}
}
