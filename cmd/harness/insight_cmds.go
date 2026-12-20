package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/zouyilin0911/agent-harness/internal/config"
	"github.com/zouyilin0911/agent-harness/internal/insight"
)

// 这些命令是网页端三个只读数据页（用量 / 监控 / 审计）与设置页（脱敏配置）
// 在 CLI 侧的对等实现。数据源与 daemon 一致：calls.jsonl + config，不新增记录路径。
// 纯只读：不加载 provider、不拉起事件总线，失败影响面为零。

// dispatchInsight 处理只读观测命令，返回 (退出码, 是否已处理)。
// 在 resolveLayout 之后、openMemory / openRuntime 之前调用。
func dispatchInsight(o options, lay layout, cfg config.Config) (int, bool) {
	if !o.insightUsage && !o.insightMonitor && !o.insightAudit && !o.insightConfigShow {
		return 0, false
	}

	callsPath := filepath.Join(lay.dataDir, "logs", "calls.jsonl")
	calls, err := insight.LoadCalls(callsPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "load call log failed: %v\n", err)
		return 1, true
	}
	now := time.Now()
	printJSONOut := o.insightJSON

	if o.insightUsage {
		s := insight.UsageSummary(calls, o.insightRange, now)
		if printJSONOut {
			printJSON(s)
		} else {
			printUsageText(s, callsPath)
		}
	}
	if o.insightMonitor {
		s := insight.MonitorSnapshot(calls, now, cfg.Sandbox.Backend, lay.dataDir)
		if printJSONOut {
			printJSON(s)
		} else {
			printMonitorText(s, callsPath)
		}
	}
	if o.insightAudit {
		entries := insight.AuditList(calls, o.insightAuditKind, o.insightAuditLimit)
		if printJSONOut {
			printJSON(entries)
		} else {
			printAuditText(entries)
		}
	}
	if o.insightConfigShow {
		v := insight.ConfigSnapshot(cfg)
		if printJSONOut {
			printJSON(v)
		} else {
			printConfigText(v)
		}
	}
	return 0, true
}

func printJSON(v any) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		fmt.Fprintf(os.Stderr, "encode json failed: %v\n", err)
		return
	}
	fmt.Println(string(b))
}

func printUsageText(s insight.Summary, callsPath string) {
	fmt.Printf("usage  range=%s  source=%s\n", s.Range, callsPath)
	fmt.Printf("  total tokens : %d  (input %d / output %d)\n",
		s.Total.TotalTokens, s.Total.PromptTokens, s.Total.CompletionTokens)
	fmt.Printf("  cache hit    : %.1f%%  (cached %d)\n", s.CacheHitRate*100, s.Total.CachedTokens)
	fmt.Printf("  est. cost    : %s  (local price table)\n", insight.FormatSummaryCNY(s.EstimatedCNY))
	fmt.Printf("  llm calls    : %d\n", s.Calls)
	if len(s.ByModel) > 0 {
		fmt.Println("  by model:")
		for _, m := range s.ByModel {
			fmt.Printf("    %-28s %10d tokens  %3d calls\n", m.Model, m.TotalTokens, m.Calls)
		}
	}
	if len(s.Trend) > 0 {
		fmt.Println("  trend:")
		for _, t := range s.Trend {
			fmt.Printf("    %-16s %10d tokens  (cached %d)\n", t.Bucket, t.TotalTokens, t.CachedTokens)
		}
	}
}

func printMonitorText(s insight.Snapshot, callsPath string) {
	fmt.Printf("monitor  source=%s\n", callsPath)
	fmt.Printf("  active runs  : %d  (last 10m)\n", s.ThreadsActive)
	fmt.Printf("  background   : %d\n", s.BackgroundRunning)
	fmt.Printf("  sandbox      : %s\n", s.Backend)
	fmt.Printf("  data dir     : %s\n", s.DataDir)
	fmt.Printf("  span         : %ds\n", s.UptimeS)
	if len(s.Tools) > 0 {
		fmt.Printf("  %-16s %8s %8s %8s\n", "tool", "calls", "errors", "avg_ms")
		for _, t := range s.Tools {
			fmt.Printf("  %-16s %8d %8d %8d\n", t.Name, t.Calls, t.Errors, t.AvgMS)
		}
	}
}

func printAuditText(entries []insight.AuditEntry) {
	if len(entries) == 0 {
		fmt.Println("audit  (no entries)")
		return
	}
	fmt.Printf("audit  %d entries\n", len(entries))
	for _, e := range entries {
		verdict := ""
		if e.Allow != nil {
			verdict = "allow "
			if !*e.Allow {
				verdict = "deny "
			}
		}
		targets := strings.Join(e.Targets, ",")
		if targets != "" {
			targets = " -> " + targets
		}
		fmt.Printf("  %s  %-18s %-9s %s%s%s%s\n",
			e.At.Format("2006-01-02 15:04:05"), e.Kind, e.Tool,
			verdict, e.Level, e.DecidedBy, targets)
	}
}

func printConfigText(v insight.ConfigView) {
	fmt.Printf("config  default_model=%s\n", v.DefaultModel)
	if len(v.Models) > 0 {
		fmt.Println("  models:")
		for _, m := range v.Models {
			fmt.Printf("    %-28s %-16s %-10s ctx=%d\n", m.ID, m.Label, m.Provider, m.ContextLimit)
		}
	}
	fmt.Printf("  temperature  : %g\n", v.Temperature)
	fmt.Printf("  web_search   : %s\n", v.WebSearch)
	fmt.Printf("  max_steps    : %d\n", v.MaxSteps)
	fmt.Printf("  context      : %d (compact@%d)\n", v.ContextLimit, v.CompactAtTokens)
	fmt.Printf("  tool_result  : %d chars\n", v.ToolResultChars)
	fmt.Printf("  memory       : %d chars\n", v.MemoryBudgetChars)
	fmt.Printf("  sandbox      : %s\n", v.SandboxBackend)
	fmt.Printf("  data_dir     : %s\n", v.DataDir)
	fmt.Printf("  credentials  : configured=%t source=%s tail=%s\n",
		v.Credentials.Configured, v.Credentials.KeySource, v.Credentials.MaskedTail)
}
