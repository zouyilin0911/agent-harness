package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/zouyilin0911/agent-harness/internal/eval"
)

// runEvalCommand 跑一个目录下的全部重放用例（每个子目录一个 case.json）。
//
// 输出刻意做成一行一个用例：CI 里直接看最后一行和退出码即可。
func runEvalCommand(dir string, update bool) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "eval: read %s failed: %v\n", dir, err)
		return 2
	}

	var cases []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		caseDir := filepath.Join(dir, entry.Name())
		if _, err := os.Stat(filepath.Join(caseDir, "case.json")); err != nil {
			continue
		}
		cases = append(cases, caseDir)
	}
	sort.Strings(cases)
	if len(cases) == 0 {
		fmt.Fprintf(os.Stderr, "eval: no cases found under %s (each case needs case.json)\n", dir)
		return 2
	}

	failed := 0
	for _, caseDir := range cases {
		if !runOneCase(caseDir, update) {
			failed++
		}
	}
	fmt.Printf("\n%d cases, %d passed, %d failed\n", len(cases), len(cases)-failed, failed)
	if failed > 0 {
		return 1
	}
	return 0
}

func runOneCase(caseDir string, update bool) bool {
	name := filepath.Base(caseDir)
	c, err := eval.LoadCase(caseDir)
	if err != nil {
		fmt.Printf("FAIL %-24s %v\n", name, err)
		return false
	}

	// 金标准缺失时只要求能重放成功（首次接入的正常状态）。
	golden, goldenErr := eval.LoadGolden(c.GoldenPath(caseDir))

	ctx := context.Background()
	res, runErr := c.Run(ctx, caseDir)
	trace := res.Trace

	if update {
		if runErr != nil {
			fmt.Printf("FAIL %-24s replay error: %v\n", name, runErr)
			return false
		}
		if err := eval.SaveTrace(c.GoldenPath(caseDir), trace); err != nil {
			fmt.Printf("FAIL %-24s %v\n", name, err)
			return false
		}
		fmt.Printf("UPDATED %-22s steps=%d tools=%d tokens=%d ctx=%d\n", name, trace.Steps, len(trace.Tools), trace.Usage.TotalTokens, trace.ContextTokens)
		return true
	}

	// 重放失败本身是一处行为变化（例如循环多走了步、工具被移除）。
	if runErr != nil {
		fmt.Printf("FAIL %-24s replay error: %v\n", name, runErr)
		return false
	}
	if goldenErr != nil {
		fmt.Printf("SKIP %-24s no golden.json yet (run with -eval -eval-update to create one)\n", name)
		return true
	}

	diffs := eval.Failed(eval.Compare(golden, trace, c.Tolerance))
	if len(diffs) == 0 {
		fmt.Printf("PASS %-24s steps=%d tools=%d tokens=%d cache=%.0f%% ctx=%d\n",
			name, trace.Steps, len(trace.Tools), trace.Usage.TotalTokens, trace.Usage.CacheHitRate()*100, trace.ContextTokens)
		return true
	}
	fmt.Printf("FAIL %-24s %d difference(s)\n", name, len(diffs))
	for _, d := range diffs {
		note := d.Note
		if note == "" {
			note = "changed"
		}
		fmt.Printf("     %-14s want=%-12s got=%-12s %s\n", d.Field, d.Want, d.Got, strings.TrimSpace(note))
	}
	return false
}
