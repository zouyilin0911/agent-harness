package main

import (
	"context"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/zouyilin0911/agent-harness/internal/board"
	"github.com/zouyilin0911/agent-harness/internal/event"
	"github.com/zouyilin0911/agent-harness/internal/sched"
)

// runDAGDemo 构造 5 节点 DAG，用 sleep 模拟执行并打印肉眼可读的调度结果。
func runDAGDemo(ctx context.Context, bus *event.Bus, runID string, maxParallel int) error {
	b := board.New()
	tasks := []board.Task{
		{ID: "A", Subject: "A"},
		{ID: "B", Subject: "B"},
		{ID: "C", Subject: "C", BlockedBy: []board.TaskID{"A"}},
		{ID: "D", Subject: "D", BlockedBy: []board.TaskID{"A", "B"}},
		{ID: "E", Subject: "E", BlockedBy: []board.TaskID{"D"}},
	}
	for _, task := range tasks {
		if err := b.Add(task); err != nil {
			return err
		}
	}
	durations := map[board.TaskID]time.Duration{
		"A": 120 * time.Millisecond,
		"B": 200 * time.Millisecond,
		"C": 60 * time.Millisecond,
		"D": 80 * time.Millisecond,
		"E": 40 * time.Millisecond,
	}

	type startRecord struct {
		id     board.TaskID
		offset int64
	}
	var (
		mu            sync.Mutex
		records       []startRecord
		current       int
		maxConcurrent int
	)
	demoStart := time.Now()
	runner := func(ctx context.Context, task board.Task, _ map[board.TaskID]any) (any, error) {
		mu.Lock()
		current++
		if current > maxConcurrent {
			maxConcurrent = current
		}
		records = append(records, startRecord{id: task.ID, offset: time.Since(demoStart).Milliseconds()})
		mu.Unlock()
		defer func() {
			mu.Lock()
			current--
			mu.Unlock()
		}()

		timer := time.NewTimer(durations[task.ID])
		defer timer.Stop()
		select {
		case <-timer.C:
			return task.ID, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	scheduler := &sched.Scheduler{
		MaxParallel: maxParallel,
		Bus:         bus,
		RunID:       runID,
		AgentID:     "main",
	}
	_, runErr := scheduler.Run(ctx, b, runner)

	mu.Lock()
	sort.Slice(records, func(i, j int) bool {
		if records[i].offset != records[j].offset {
			return records[i].offset < records[j].offset
		}
		return records[i].id < records[j].id
	})
	parts := make([]string, 0, len(records))
	for _, record := range records {
		parts = append(parts, fmt.Sprintf("%s(%d)", record.id, record.offset))
	}
	max := maxConcurrent
	mu.Unlock()

	fmt.Printf("order: %v\n", joinWithSpaces(parts))
	fmt.Printf("max concurrent: %d\n", max)
	fmt.Printf("settled: %v\n", b.Settled())
	return runErr
}

func joinWithSpaces(parts []string) string {
	out := ""
	for i, part := range parts {
		if i > 0 {
			out += " "
		}
		out += part
	}
	return out
}
