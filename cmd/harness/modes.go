package main

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/zouyilin0911/agent-harness/internal/logx"
	"github.com/zouyilin0911/agent-harness/internal/termio"
)

// printReindex 输出索引重建统计（-reindex）。
func printReindex(mem *memoryEnv) {
	stats := mem.stats
	fmt.Printf("index rebuilt: %s\n", mem.index.Dir())
	fmt.Printf("scanned=%d added=%d updated=%d unchanged=%d removed=%d forced=%t\n",
		stats.Scanned, stats.Added, stats.Updated, stats.Unchanged, stats.Removed, stats.Forced)
}

// recallMemory 执行 -recall 并输出结果；返回退出码。
func recallMemory(mem *memoryEnv, query string) int {
	hits, err := mem.index.Recall(context.Background(), query, 10)
	if err != nil {
		fmt.Fprintf(os.Stderr, "recall failed: %v\n", err)
		return 1
	}
	if len(hits) == 0 {
		fmt.Println("no matching long-term memory")
	}
	for i, hit := range hits {
		fmt.Printf("%d. [%s/%s] %s (score %.2f)\n   %s\n", i+1, hit.Kind, hit.Subject, hit.Path, hit.Score, hit.Snippet)
	}
	return 0
}

// runChat 跑交互模式：每轮重置工具状态，再把本轮的上下文用量附在回答后面。
func runChat(rt *runtimeState, ts *toolset, env *agentEnv, lay layout) int {
	err := runInteractive(rt.ctx, func(ctx context.Context, line string) (string, error) {
		resetTurnTools(ts.builtins)       // 只重置本轮状态（write/exec 关联）
		grantDeletions(ts.builtins, line) // 用户明确再提路径才解除会话级删除拒绝
		// 每轮可被单独取消：第一次 Ctrl+C 只打断这一轮，会话继续。
		turnCtx, cancelTurn := context.WithCancel(ctx)
		disarm := rt.ir.ArmTurn(cancelTurn)
		result, runErr := env.engine.Run(turnCtx, line)
		disarm()
		cancelTurn()

		if runErr != nil {
			if turnCtx.Err() != nil && ctx.Err() == nil {
				return termio.Warn("[interrupted] this turn was canceled; the session is still alive (type another task or /exit)"), nil
			}
			return "", runErr
		}
		if result == nil {
			return "", fmt.Errorf("agent returned no result")
		}
		// 每一轮结束都回显一行当前上下文使用量。
		footer := fmt.Sprintf("\n[context %d/%d tokens (%.1f%%) | cumulative %d]",
			result.ContextTokens, result.ContextLimit, result.ContextPercent(), result.Usage.TotalTokens)
		return strings.TrimRight(result.Output, "\n") + footer, nil
	}, os.Stdin, os.Stdout, lay.workDir, env.model, rt.auth)
	if err != nil {
		logx.Errorf(rt.logCtx, "interactive failed: %v", err)
		fmt.Fprintf(os.Stderr, "interactive failed: %v\n", err)
		return 1
	}
	return 0
}

// runTask 跑一次任务并打印汇总。
func runTask(rt *runtimeState, ts *toolset, env *agentEnv, lay layout, task string) int {
	result, runErr := env.engine.Run(rt.ctx, task)
	printSummary(rt.runID, env.model, lay.dataDir, rt.eventsPath, env.store.Path(), result)

	if runErr != nil {
		logx.Errorf(rt.logCtx, "run failed: %v", runErr)
		fmt.Fprintf(os.Stderr, "run failed: %v\n", runErr)
		return 1
	}
	logx.Infof(rt.logCtx, "run succeeded: steps=%d tool_calls=%d total_tokens=%d",
		result.Steps, len(result.ToolCalls), result.Usage.TotalTokens)
	return 0
}
