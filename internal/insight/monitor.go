package insight

import (
	"sort"
	"strconv"
	"time"
)

// ToolStat 对齐协议 monitor.snapshot.tools[]。
type ToolStat struct {
	Name   string `json:"name"`
	Calls  int    `json:"calls"`
	Errors int    `json:"errors"`
	AvgMS  int    `json:"avg_ms"`
}

// Snapshot 对齐协议 monitor.snapshot（protocol-v1 §5.4）。
// 数据是 CLI 离线视角：active_threads 用「时间窗内有事件的 run」近似，
// 沙箱后端与数据目录来自配置，不用常驻进程状态。
type Snapshot struct {
	ThreadsActive     int        `json:"threads_active"`
	BackgroundRunning int        `json:"background_running"`
	Tools             []ToolStat `json:"tools"`
	Backend           string     `json:"backend"`
	DataDir           string     `json:"data_dir"`
	UptimeS           int64      `json:"uptime_s"`
	TotalCalls        int        `json:"total_calls"`
}

// MonitorSnapshot 从调用日志聚合监控快照。
// active 判定：最近 10 分钟内有任意事件的 run 视为活跃；CLI 没有常驻 daemon，
// 这是可证伪的近似（阈值可在后续按真实反馈调整）。
func MonitorSnapshot(calls []Call, now time.Time, backend, dataDir string) Snapshot {
	s := Snapshot{Tools: []ToolStat{}, Backend: backend, DataDir: dataDir}
	activeRuns := make(map[string]bool)
	toolCalls := make(map[string]int)
	toolErrs := make(map[string]int)
	toolStart := make(map[string]time.Time)
	toolDurSum := make(map[string]time.Duration)
	var first time.Time

	for _, c := range calls {
		if first.IsZero() || c.Time.Before(first) {
			first = c.Time
		}
		if !c.Time.Before(now.Add(-10 * time.Minute)) {
			activeRuns[c.RunID] = true
		}
		key := c.Tool + "|" + c.RunID + "|" + strconv.Itoa(c.Step)
		switch c.Kind {
		case "tool.call":
			toolCalls[c.Tool]++
			toolStart[key] = c.Time
		case "tool.result":
			if c.IsError {
				toolErrs[c.Tool]++
			}
			if st, ok := toolStart[key]; ok && c.Time.After(st) {
				toolDurSum[c.Tool] += c.Time.Sub(st)
			}
		}
	}
	s.ThreadsActive = len(activeRuns)
	// CLI 单任务模型没有后台任务，恒为 0；保留字段与协议对齐。
	s.BackgroundRunning = 0
	if !first.IsZero() && now.After(first) {
		s.UptimeS = int64(now.Sub(first).Seconds())
	}

	names := make([]string, 0, len(toolCalls))
	for name := range toolCalls {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		callsN := toolCalls[name]
		avgMS := 0
		if callsN > 0 {
			avgMS = int(toolDurSum[name].Milliseconds() / int64(callsN))
		}
		s.Tools = append(s.Tools, ToolStat{
			Name:   name,
			Calls:  callsN,
			Errors: toolErrs[name],
			AvgMS:  avgMS,
		})
		s.TotalCalls += callsN
	}
	return s
}
