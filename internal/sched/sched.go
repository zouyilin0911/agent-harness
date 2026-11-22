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
	"time"

	"github.com/zouyilin0911/ai_agent/internal/board"
	"github.com/zouyilin0911/ai_agent/internal/event"
	"github.com/zouyilin0911/ai_agent/internal/schema"
)

// Runner 是单个任务的执行函数。
type Runner func(ctx context.Context, t board.Task) (any, error)

// Scheduler 是 DAG 调度器。零值 MaxParallel 视为 4。
type Scheduler struct {
	MaxParallel int
	Bus         *event.Bus
	RunID       string
	AgentID     string
}

type workerResult struct {
	id       board.TaskID
	value    any
	err      error
	duration time.Duration
}

type runningTask struct {
	cancel  context.CancelFunc
	started time.Time
	scope   []string
}

// Run 执行任务板直到所有任务 Settled、出错或 ctx 取消。
func (s *Scheduler) Run(ctx context.Context, b *board.Board, run func(ctx context.Context, t board.Task) (any, error)) error {
	if b == nil {
		return errors.New("scheduler: board is required")
	}
	if run == nil {
		return errors.New("scheduler: runner is required")
	}
	if err := b.Validate(); err != nil {
		return fmt.Errorf("scheduler: %w", err)
	}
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

	emit := func(kind schema.EventKind, data map[string]any) {
		if s.Bus == nil {
			return
		}
		_ = s.Bus.Emit(schema.Event{
			RunID:   runID,
			AgentID: agentID,
			Kind:    kind,
			Data:    schema.MarshalData(data),
		})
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
	results := make(chan workerResult, maxParallel)
	handleCancel := func() error {
		before := beforeStatus()
		ids := make([]board.TaskID, 0, len(active))
		for id := range active {
			ids = append(ids, id)
		}
		sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
		for _, id := range ids {
			info := active[id]
			info.cancel()
			b.Cancel(id)
			cancelled, _ := b.Task(id)
			emitTask(schema.KindTaskFailed, cancelled, time.Since(info.started), fmt.Errorf("canceled: %w", ctx.Err()))
		}
		emitBlocked(before)
		return fmt.Errorf("scheduler: context canceled: %w", ctx.Err())
	}

	emitReady(b.ReadySet())
	if ctx.Err() != nil {
		return fmt.Errorf("scheduler: context canceled: %w", ctx.Err())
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
				go func(t board.Task, runCtx context.Context) {
					begin := time.Now()
					value, err := run(runCtx, t)
					results <- workerResult{id: t.ID, value: value, err: err, duration: time.Since(begin)}
				}(startedTask, childCtx)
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
			return handleCancel()
		}
		if b.Settled() {
			emit(schema.KindBoardSettled, map[string]any{
				"tasks":       len(b.Tasks()),
				"duration_ms": 0,
			})
			return nil
		}
		if len(active) == 0 {
			return errors.New("board did not settle")
		}

		select {
		case <-ctx.Done():
			return handleCancel()
		case res := <-results:
			info, ok := active[res.id]
			if !ok {
				continue
			}
			delete(active, res.id)
			info.cancel()

			task, ok := b.Task(res.id)
			if !ok {
				continue
			}
			if task.Status != board.Running {
				// 已被 JoinAny 取消或外部取消，忽略迟到的结果。
				continue
			}

			if res.err != nil {
				if ctx.Err() != nil {
					b.Cancel(res.id)
					cancelled, _ := b.Task(res.id)
					emitTask(schema.KindTaskFailed, cancelled, res.duration, fmt.Errorf("canceled: %w", ctx.Err()))
					continue
				}
				before := beforeStatus()
				newReady := b.Fail(res.id)
				failed, _ := b.Task(res.id)
				emitTask(schema.KindTaskFailed, failed, res.duration, res.err)
				emitBlocked(before)
				emitReady(newReady)
			} else {
				newReady := b.Complete(res.id)
				finished, _ := b.Task(res.id)
				emitTask(schema.KindTaskFinished, finished, res.duration, nil)
				emitReady(newReady)
			}

			// JoinAny 可能取消仍在运行的兄弟任务，及时释放其并发槽位。
			for id, running := range active {
				if task, ok := b.Task(id); !ok || task.Status == board.Cancelled {
					running.cancel()
					delete(active, id)
				}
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
