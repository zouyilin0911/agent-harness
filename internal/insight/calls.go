// Package insight 提供对运行时事实源（calls.jsonl / events.jsonl / config）的只读聚合。
//
// 网页端的「用量 / 监控 / 审计」三个数据页走协议 usage.summary / monitor.snapshot /
// audit.list；这些能力在 daemon 侧尚未实现。本包把同一批事实源在 CLI 侧直接聚合成
// 等价视图，不改任何写入路径——纯只读，失败影响面为零。
//
// 依赖刻意收窄到标准库 + internal/schema + internal/config，保证 Go 1.18 也能编译
// （不引入 errors.Join / Unix-only syscall）。
package insight

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/zouyilin0911/agent-harness/internal/schema"
)

// Call 是 calls.jsonl 的一行。字段对齐 event.callLogRecord 的 JSON 名,
// 但这里是只读投影，不依赖 event 包（避免其 Unix-only 编译约束）。
type Call struct {
	Time            time.Time     `json:"time"`
	RunID           string        `json:"run_id"`
	ThreadID        string        `json:"thread_id,omitempty"`
	AgentID         string        `json:"agent_id"`
	Kind            string        `json:"kind"`
	Step            int           `json:"step,omitempty"`
	Model           string        `json:"model,omitempty"`
	Messages        int           `json:"messages,omitempty"`
	EstimatedTokens int           `json:"estimated_tokens,omitempty"`
	Usage           *schema.Usage `json:"usage,omitempty"`
	CacheHitPercent float64       `json:"cache_hit_percent,omitempty"`
	Tool            string        `json:"tool,omitempty"`
	IsError         bool          `json:"is_error,omitempty"`
	Category        string        `json:"category,omitempty"`
	Level           string        `json:"level,omitempty"`
	Scope           string        `json:"scope,omitempty"`
	Targets         []string      `json:"targets,omitempty"`
	Summary         string        `json:"summary,omitempty"`
	Allow           *bool         `json:"allow,omitempty"`
	Grant           string        `json:"grant,omitempty"`
	DecidedBy       string        `json:"decided_by,omitempty"`
	Reason          string        `json:"reason,omitempty"`
}

// LoadCalls 读取一份 calls.jsonl。文件不存在返回空切片（视作还没有数据），
// 坏行跳过而不是整体失败——调用日志是追加写的，尾部可能有半行。
func LoadCalls(path string) ([]Call, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return []Call{}, nil
		}
		return nil, fmt.Errorf("insight: open %s: %w", path, err)
	}
	defer f.Close()

	var out []Call
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var c Call
		if err := json.Unmarshal([]byte(line), &c); err != nil {
			continue // 坏行不影响其余聚合
		}
		out = append(out, c)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("insight: scan %s: %w", path, err)
	}
	sortCalls(out)
	return out, nil
}

func sortCalls(calls []Call) {
	sort.SliceStable(calls, func(i, j int) bool { return calls[i].Time.Before(calls[j].Time) })
}

// Range 是 usage.summary 的时间窗口。
type Range string

const (
	Range24h Range = "24h"
	Range7d  Range = "7d"
	RangeAll Range = "all"
)

// parseRange 解析时间窗口，空值归一到 all。
func parseRange(raw string) Range {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "24h", "1d":
		return Range24h
	case "7d":
		return Range7d
	default:
		return RangeAll
	}
}

// within 判断一条记录是否落在窗口内。now 由调用方注入，便于测试。
func (r Range) within(t time.Time, now time.Time) bool {
	switch r {
	case Range24h:
		return !t.Before(now.Add(-24 * time.Hour))
	case Range7d:
		return !t.Before(now.Add(-7 * 24 * time.Hour))
	default:
		return true
	}
}

// responseModel 建立 runID → model 的映射。真实数据里 llm.response 不带 model，
// 同一次 run 的模型记录在 llm.request 行上，按 run 关联即可覆盖本项目的单模型 run。
func responseModel(calls []Call) map[string]string {
	models := make(map[string]string)
	for _, c := range calls {
		if c.Kind == "llm.request" && c.Model != "" {
			models[c.RunID] = c.Model
		}
	}
	return models
}
