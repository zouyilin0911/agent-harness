package logx

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestConcurrentWrite(t *testing.T) {
	dir := t.TempDir()
	if err := Init(dir, true); err != nil {
		t.Fatalf("Init: %v", err)
	}

	const n = 50
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ctx := With(context.Background(),
				"run_id", fmt.Sprintf("run-%d", i),
				"agent_id", "tester",
			)
			Infof(ctx, "concurrent log %d", i)
		}(i)
	}
	wg.Wait()
	if err := Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	logData, err := os.ReadFile(filepath.Join(dir, "logs", "app.log"))
	if err != nil {
		t.Fatalf("读取 app.log: %v", err)
	}
	if len(logData) == 0 {
		t.Fatal("app.log 为空")
	}
	if !strings.Contains(string(logData), "run_id=") {
		t.Fatalf("app.log 缺少 run_id 前缀: %s", string(logData[:min(200, len(logData))]))
	}

	jsonlData, err := os.ReadFile(filepath.Join(dir, "logs", "app.jsonl"))
	if err != nil {
		t.Fatalf("读取 app.jsonl: %v", err)
	}
	if len(jsonlData) == 0 {
		t.Fatal("app.jsonl 为空")
	}
	if got := strings.Count(string(jsonlData), "\n"); got != n {
		t.Fatalf("app.jsonl 行数 = %d，期望 %d", got, n)
	}
	if !strings.Contains(string(jsonlData), `"run_id":"run-0"`) {
		t.Fatal("app.jsonl 缺少结构化 run_id 字段")
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
