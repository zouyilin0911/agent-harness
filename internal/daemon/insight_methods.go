package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/zouyilin0911/agent-harness/internal/insight"
	"github.com/zouyilin0911/agent-harness/internal/protocol"
)

// insight_methods.go 实现 M4 数据页的两个只读协议方法：
//
//   - usage.summary     → insight.UsageSummary（calls.jsonl 聚合）
//   - monitor.snapshot  → insight.MonitorSnapshot（calls.jsonl 聚合）
//
// 与 CLI 的 -usage / -monitor 共用同一批聚合函数，口径一致；daemon 只做
// 协议适配（system 对象包装）与事实源注入，不新增第二种统计逻辑。
// audit.list / config.get 分别留待 M4 后半与已有 config.get 注入处理。

// usageSummary 对齐协议 usage.summary（§5.4）。range 参数默认 all。
func (s *Server) usageSummary(req *protocol.Request) protocol.Response {
	var p struct {
		Range string `json:"range"`
	}
	_ = json.Unmarshal(req.Params, &p)

	calls, err := insight.LoadCalls(s.insight.callsPath)
	if err != nil {
		return protocol.NewError(req.ID, protocol.CodeInternal, "load calls: "+err.Error(), nil)
	}
	summary := insight.UsageSummary(calls, p.Range, time.Now())
	return protocol.NewResult(req.ID, summary)
}

// monitorSnapshot 对齐协议 monitor.snapshot（§5.4）。
// 前端 types.ts 要求 system 是 Record<string, string|number>，并用
// Object.entries(m.system) 渲染「系统」面板；insight.Snapshot 的
// backend/uptime_s/data_dir/total_calls 是顶层字段，这里包装进 system。
func (s *Server) monitorSnapshot(req *protocol.Request) protocol.Response {
	calls, err := insight.LoadCalls(s.insight.callsPath)
	if err != nil {
		return protocol.NewError(req.ID, protocol.CodeInternal, "load calls: "+err.Error(), nil)
	}
	snap := insight.MonitorSnapshot(calls, time.Now(), s.insight.backend, s.insight.dataDir)

	// 协议投射：threads_active / background_running / tools 保持顶层，
	// 其余运行时信息并入 system（与前端 mock 的形状一致）。
	view := struct {
		ThreadsActive     int                `json:"threads_active"`
		BackgroundRunning int                `json:"background_running"`
		Tools             []insight.ToolStat `json:"tools"`
		System            map[string]any     `json:"system"`
	}{
		ThreadsActive:     snap.ThreadsActive,
		BackgroundRunning: snap.BackgroundRunning,
		Tools:             snap.Tools,
		System: map[string]any{
			"backend":     snap.Backend,
			"uptime_s":    snap.UptimeS,
			"data_dir":    snap.DataDir,
			"total_calls": snap.TotalCalls,
			"pins":        pinLabel(s.Pinned()),
		},
	}
	return protocol.NewResult(req.ID, view)
}

// pinLabel 把系统级常驻理由格式化为 monitor.snapshot 的可读字符串。
func pinLabel(pins []string) string {
	if len(pins) == 0 {
		return "none"
	}
	return strings.Join(pins, ",")
}

// auditList 对齐协议 audit.list（§5.4）。kind 过滤、limit 截断由 insight.AuditList 处理；
// 协议层补 id（schema required）：对事实源字段取稳定哈希，同一条记录跨请求 id 不变。
func (s *Server) auditList(req *protocol.Request) protocol.Response {
	var p struct {
		Kind  string `json:"kind"`
		Limit int    `json:"limit"`
	}
	_ = json.Unmarshal(req.Params, &p)

	calls, err := insight.LoadCalls(s.insight.callsPath)
	if err != nil {
		return protocol.NewError(req.ID, protocol.CodeInternal, "load calls: "+err.Error(), nil)
	}
	entries := insight.AuditList(calls, p.Kind, p.Limit)
	views := make([]auditView, 0, len(entries))
	for _, e := range entries {
		views = append(views, toAuditView(e))
	}
	return protocol.NewResult(req.ID, views)
}

// auditView 是协议 AuditEntry（schema required: id/at/kind）。
// 内嵌 insight.AuditEntry 继承全部字段，只补 id。
type auditView struct {
	insight.AuditEntry
	ID string `json:"id"`
}

// toAuditView 用记录的内容派生稳定 id：同一次 run 的同类同秒事件不冲突。
func toAuditView(e insight.AuditEntry) auditView {
	seed := fmt.Sprintf("%s|%s|%s|%s|%s",
		e.At.UTC().Format(time.RFC3339Nano), e.Kind, e.RunID, e.Tool, e.Reason)
	sum := sha256.Sum256([]byte(seed))
	return auditView{AuditEntry: e, ID: hex.EncodeToString(sum[:8])}
}
