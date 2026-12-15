// Package sched 提供基于 task Board 的单主循环 DAG 调度器。
//
// B1 只负责“图能跑、顺序对、可观测”：worker 并发执行，主循环负责状态迁移、
// 写集串行化与事件落盘；真正的子 agent 执行放到 B2。
package sched

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/zouyilin0911/agent-harness/internal/board"
	"github.com/zouyilin0911/agent-harness/internal/event"
	"github.com/zouyilin0911/agent-harness/internal/schema"
)

// Runner 是单个任务的执行函数，in 为所有已完成前驱的结果。
type Runner func(ctx context.Context, t board.Task, in map[board.TaskID]any) (any, error)

// Result 是 worker 回传的单任务结果。
type Result struct {
	TaskID   board.TaskID
	Value    any
	Error    error
	duration time.Duration
}

// Scheduler 是 DAG 调度器。零值 MaxParallel 视为 4。
type Scheduler struct {
	MaxParallel int
	Bus         *event.Bus
	RunID       string
	AgentID     string
}

type runningTask struct {
	cancel  context.CancelFunc
	started time.Time
	scope   []string
}

// Run 执行任务板直到所有任务 Settled、出错或 ctx 取消。
// 返回已成功完成任务的 value 映射。
func (s *Scheduler) Run(ctx context.Context, b *board.Board, run Runner) (map[board.TaskID]any, error) {
	if b == nil {
		return nil, errors.New("scheduler: board is required")
	}
	if run == nil {
		return nil, errors.New("scheduler: runner is required")
	}
	if err := b.Validate(); err != nil {
		return nil, fmt.Errorf("scheduler: %w", err)
	}
	predecessors := make(map[board.TaskID][]board.TaskID, len(b.Tasks()))
	for _, task := range b.Tasks() {
		predecessors[task.ID] = b.Predecessors(task.ID)
	}
	completed := make(map[board.TaskID]any)
	var firstFailure error
	var wg sync.WaitGroup
	defer wg.Wait()
	start := time.Now()
	maxParallel := s.MaxParallel
	if maxParallel <= 0 {
		maxParallel = 4
	}
	runID := s.RunID
	if runID == "" {
		runID = "sched"
	}
	agentID := s.AgentID
	if agentID == "" {
		agentID = "scheduler"
	}

	// 事件写失败不能静默吞掉：事件流是审计与断点恢复的唯一真源，
	// 丢一条就等于那一步从未发生。这里记下第一条错误，主循环在
	// 每次状态推进后检查（对齐 loop 的 H2 修法），不中断正在跑的任务。
	var emitMu sync.Mutex
	var emitErr error
	emit := func(kind schema.EventKind, data map[string]any) {
		if s.Bus == nil {
			return
		}
		if err := s.Bus.Emit(schema.Event{
			RunID:   runID,
			AgentID: agentID,
			Kind:    kind,
			Data:    schema.MarshalData(data),
		}); err != nil {
			emitMu.Lock()
			if emitErr == nil {
				emitErr = fmt.Errorf("scheduler: emit %s failed: %w", kind, err)
			}
			emitMu.Unlock()
		}
	}
	// emitFailure 返回事件写入的第一条错误（没有则为 nil）。
	emitFailure := func() error {
		emitMu.Lock()
		defer emitMu.Unlock()
		return emitErr
	}
	emitTask := func(kind schema.EventKind, task board.Task, duration time.Duration, err error) {
		data := map[string]any{
			"task_id":     string(task.ID),
			"subject":     task.Subject,
			"attempt":     task.Attempt,
			"duration_ms": duration.Milliseconds(),
		}
		if err != nil {
			data["error"] = err.Error()
		}
		emit(kind, data)
	}

	announced := make(map[board.TaskID]bool)
	emitReady := func(ids []board.TaskID) {
		for _, id := range ids {
			if announced[id] {
				continue
			}
			task, ok := b.Task(id)
			if !ok || task.Status != board.Pending {
				continue
			}
			announced[id] = true
			emitTask(schema.KindTaskReady, task, 0, nil)
		}
	}
	beforeStatus := func() map[board.TaskID]board.Status {
		statuses := make(map[board.TaskID]board.Status, len(b.Tasks()))
		for _, task := range b.Tasks() {
			statuses[task.ID] = task.Status
		}
		return statuses
	}
	emitBlocked := func(before map[board.TaskID]board.Status) {
		for _, task := range b.Tasks() {
			if task.Status == board.Blocked && before[task.ID] != board.Blocked {
				emitTask(schema.KindTaskBlocked, task, 0, nil)
			}
		}
	}
	active := make(map[board.TaskID]*runningTask)
	results := make(chan Result, maxParallel)
	b.OnCancel = func(id board.TaskID) {
		if info, ok := active[id]; ok {
			info.cancel()
			delete(active, id)
			cancelled, _ := b.Task(id)
			emitTask(schema.KindTaskCancelled, cancelled, time.Since(info.started), nil)
		}
	}
	handleCancel := func() error {
		before := beforeStatus()
		ids := make([]board.TaskID, 0, len(active))
		for id := range active {
			ids = append(ids, id)
		}
		sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
		for _, id := range ids {
			if _, ok := active[id]; !ok {
				continue
			}
			b.Cancel(id)
		}
		emitBlocked(before)
		return fmt.Errorf("scheduler: context canceled: %w", ctx.Err())
	}

	emitReady(b.ReadySet())
	if ctx.Err() != nil {
		return completed, fmt.Errorf("scheduler: context canceled: %w", ctx.Err())
	}

	dispatch := func() {
		if ctx.Err() != nil {
			return
		}
		for len(active) < maxParallel {
			started := 0
			occupied := activeScopes(active)
			for _, id := range b.ReadySet() {
				if ctx.Err() != nil {
					return
				}
				task, ok := b.Task(id)
				if !ok || conflicts(task.WriteScope, occupied) {
					continue
				}
				input := make(map[board.TaskID]any)
				for _, from := range predecessors[id] {
					if value, ok := completed[from]; ok {
						input[from] = value
					}
				}
				if err := b.Start(id); err != nil {
					continue
				}
				startedTask, _ := b.Task(id)
				childCtx, cancel := context.WithCancel(ctx)
				info := &runningTask{
					cancel:  cancel,
					started: time.Now(),
					scope:   append([]string(nil), task.WriteScope...),
				}
				active[id] = info
				occupied = append(occupied, task.WriteScope...)
				started++
				emitTask(schema.KindTaskStarted, startedTask, 0, nil)
				wg.Add(1)
				go func(t board.Task, input map[board.TaskID]any, runCtx context.Context) {
					defer wg.Done()
					begin := time.Now()
					value, err := run(runCtx, t, input)
					results <- Result{TaskID: t.ID, Value: value, Error: err, duration: time.Since(begin)}
				}(startedTask, input, childCtx)
				if len(active) >= maxParallel {
					break
				}
			}
			if started == 0 {
				return
			}
		}
	}

	dispatch()
	for {
		if ctx.Err() != nil {
			return completed, handleCancel()
		}
		if b.Settled() {
			emit(schema.KindBoardSettled, map[string]any{
				"tasks":       len(b.Tasks()),
				"duration_ms": time.Since(start).Milliseconds(),
			})
			// 事件缺失优先于任务失败上报：失败原因还能从返回值里看到，
			// 丢事件则意味着事后无法回放这一步。
			if err := emitFailure(); err != nil {
				return completed, err
			}
			return completed, firstFailure
		}
		if len(active) == 0 {
			if err := emitFailure(); err != nil {
				return completed, err
			}
			return completed, errors.New("board did not settle")
		}

		select {
		case <-ctx.Done():
			return completed, handleCancel()
		case res := <-results:
			info, ok := active[res.TaskID]
			if !ok {
				continue
			}
			delete(active, res.TaskID)
			info.cancel()

			task, ok := b.Task(res.TaskID)
			if !ok {
				continue
			}
			if task.Status != board.Running {
				// 已被 JoinAny 取消或外部取消，忽略迟到的结果。
				continue
			}

			if res.Error != nil {
				if ctx.Err() != nil {
					b.Cancel(res.TaskID)
					cancelled, _ := b.Task(res.TaskID)
					emitTask(schema.KindTaskCancelled, cancelled, res.duration, nil)
					continue
				}
				before := beforeStatus()
				newReady := b.Fail(res.TaskID)
				failed, _ := b.Task(res.TaskID)
				if firstFailure == nil {
					firstFailure = fmt.Errorf("task %q (%s): %w", res.TaskID, failed.Subject, res.Error)
				}
				emitTask(schema.KindTaskFailed, failed, res.duration, res.Error)
				emitBlocked(before)
				emitReady(newReady)
			} else {
				completed[res.TaskID] = res.Value
				newReady := b.Complete(res.TaskID)
				finished, _ := b.Task(res.TaskID)
				emitTask(schema.KindTaskFinished, finished, res.duration, nil)
				emitReady(newReady)
			}
			dispatch()
		}
	}
}

func activeScopes(active map[board.TaskID]*runningTask) []string {
	scopes := make([]string, 0)
	for _, info := range active {
		scopes = append(scopes, info.scope...)
	}
	return scopes
}

func conflicts(scope []string, occupied []string) bool {
	for _, left := range scope {
		for _, right := range occupied {
			if scopeOverlap(left, right) {
				return true
			}
		}
	}
	return false
}

func scopeOverlap(a, b string) bool {
	a = normalizeScope(a)
	b = normalizeScope(b)
	if a == "" || b == "" {
		return false
	}
	return strings.HasPrefix(a, b) || strings.HasPrefix(b, a)
}

func normalizeScope(s string) string {
	s = strings.TrimSpace(filepath.ToSlash(s))
	return strings.TrimRight(s, "/")
}
