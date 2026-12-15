package sched

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zouyilin0911/agent-harness/internal/board"
	"github.com/zouyilin0911/agent-harness/internal/event"
	"github.com/zouyilin0911/agent-harness/internal/schema"
)

type recorder struct {
	mu      sync.Mutex
	starts  map[board.TaskID]time.Time
	ends    map[board.TaskID]time.Time
	inputs  map[board.TaskID]map[board.TaskID]any
	order   []board.TaskID
	current int
	max     int
}

func newRecorder() *recorder {
	return &recorder{
		starts: make(map[board.TaskID]time.Time),
		ends:   make(map[board.TaskID]time.Time),
		inputs: make(map[board.TaskID]map[board.TaskID]any),
	}
}

func (r *recorder) runner(durations map[board.TaskID]time.Duration) Runner {
	return func(ctx context.Context, task board.Task, in map[board.TaskID]any) (any, error) {
		r.mu.Lock()
		r.starts[task.ID] = time.Now()
		r.order = append(r.order, task.ID)
		copied := make(map[board.TaskID]any, len(in))
		for id, value := range in {
			copied[id] = value
		}
		r.inputs[task.ID] = copied
		r.current++
		if r.current > r.max {
			r.max = r.current
		}
		r.mu.Unlock()

		duration := durations[task.ID]
		if duration <= 0 {
			duration = 10 * time.Millisecond
		}
		timer := time.NewTimer(duration)
		defer timer.Stop()

		var err error
		select {
		case <-timer.C:
		case <-ctx.Done():
			err = ctx.Err()
		}

		r.mu.Lock()
		r.ends[task.ID] = time.Now()
		r.current--
		r.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return task.ID, nil
	}
}

func (r *recorder) start(id board.TaskID) time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.starts[id]
}

func (r *recorder) end(id board.TaskID) time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ends[id]
}

func (r *recorder) maxConcurrent() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.max
}

func (r *recorder) input(id board.TaskID) map[board.TaskID]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.inputs[id]
}

func TestSchedulerRespectsDependenciesAndEvents(t *testing.T) {
	b := board.New()
	for _, task := range []board.Task{
		{ID: "A", Subject: "A"},
		{ID: "B", Subject: "B"},
		{ID: "C", Subject: "C", BlockedBy: []board.TaskID{"A"}},
		{ID: "D", Subject: "D", BlockedBy: []board.TaskID{"A", "B"}},
		{ID: "E", Subject: "E", BlockedBy: []board.TaskID{"D"}},
	} {
		if err := b.Add(task); err != nil {
			t.Fatalf("Add %s: %v", task.ID, err)
		}
	}

	bus := event.NewBus()
	sink := event.NewMemorySink()
	bus.AddSink(sink)
	rec := newRecorder()
	s := &Scheduler{MaxParallel: 4, Bus: bus, RunID: "run-test", AgentID: "test"}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	results, err := s.Run(ctx, b, rec.runner(map[board.TaskID]time.Duration{
		"A": 20 * time.Millisecond,
		"B": 30 * time.Millisecond,
		"C": 10 * time.Millisecond,
		"D": 10 * time.Millisecond,
		"E": 10 * time.Millisecond,
	}))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !b.Settled() {
		t.Fatal("board did not settle")
	}
	for _, id := range []board.TaskID{"A", "B", "C", "D", "E"} {
		task, _ := b.Task(id)
		if task.Status != board.Completed {
			t.Fatalf("%s status = %s, want completed", id, task.Status)
		}
		if results[id] != id {
			t.Fatalf("results[%s] = %v, want %v", id, results[id], id)
		}
	}
	if got := rec.input("D"); len(got) != 2 || got["A"] != board.TaskID("A") || got["B"] != board.TaskID("B") {
		t.Fatalf("D input = %v, want A and B values", got)
	}
	if got := rec.input("E"); len(got) != 1 || got["D"] != board.TaskID("D") {
		t.Fatalf("E input = %v, want D value", got)
	}

	starts := map[board.TaskID]time.Time{}
	ends := map[board.TaskID]time.Time{}
	for _, id := range []board.TaskID{"A", "B", "C", "D", "E"} {
		starts[id] = rec.start(id)
		ends[id] = rec.end(id)
	}
	if starts["C"].Before(ends["A"]) {
		t.Fatal("C started before A finished")
	}
	if starts["D"].Before(ends["A"]) || starts["D"].Before(ends["B"]) {
		t.Fatal("D started before A and B finished")
	}
	if starts["E"].Before(ends["D"]) {
		t.Fatal("E started before D finished")
	}

	var started, finished, settled int
	for _, ev := range sink.Events() {
		switch ev.Kind {
		case schema.KindTaskStarted:
			started++
			var data map[string]any
			if err := json.Unmarshal(ev.Data, &data); err != nil {
				t.Fatalf("unmarshal event data: %v", err)
			}
			for _, key := range []string{"task_id", "subject", "attempt", "duration_ms"} {
				if _, ok := data[key]; !ok {
					t.Fatalf("task.started missing %q: %s", key, ev.Data)
				}
			}
		case schema.KindTaskFinished:
			finished++
		case schema.KindBoardSettled:
			settled++
		}
	}
	if started != 5 || finished != 5 || settled != 1 {
		t.Fatalf("started=%d finished=%d settled=%d, want 5/5/1", started, finished, settled)
	}
}

func TestSchedulerMaxParallel(t *testing.T) {
	b := board.New()
	ids := []board.TaskID{"A", "B", "C", "D", "E"}
	for _, id := range ids {
		if err := b.Add(board.Task{ID: id, Subject: string(id)}); err != nil {
			t.Fatalf("Add %s: %v", id, err)
		}
	}
	rec := newRecorder()
	s := &Scheduler{MaxParallel: 2, RunID: "run-max"}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := s.Run(ctx, b, rec.runner(nil)); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := rec.maxConcurrent(); got > 2 {
		t.Fatalf("max concurrent = %d, want <= 2", got)
	}
	for _, id := range ids {
		task, _ := b.Task(id)
		if task.Status != board.Completed {
			t.Fatalf("%s status = %s, want completed", id, task.Status)
		}
	}
}

func TestSchedulerCancelMarksInFlightCancelled(t *testing.T) {
	b := board.New()
	for _, id := range []board.TaskID{"A", "B"} {
		if err := b.Add(board.Task{ID: id, Subject: string(id)}); err != nil {
			t.Fatalf("Add %s: %v", id, err)
		}
	}
	started := make(chan struct{}, 2)
	var running atomic.Int32
	run := func(ctx context.Context, _ board.Task, _ map[board.TaskID]any) (any, error) {
		running.Add(1)
		defer running.Add(-1)
		started <- struct{}{}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	s := &Scheduler{MaxParallel: 2, RunID: "run-cancel"}
	bus := event.NewBus()
	sink := event.NewMemorySink()
	bus.AddSink(sink)
	s.Bus = bus
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, err := s.Run(ctx, b, run)
		errCh <- err
	}()

	for i := 0; i < 2; i++ {
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("timeout waiting for tasks to start")
		}
	}
	cancel()
	select {
	case err := <-errCh:
		if err == nil {
			t.Fatal("Run should return an error after cancellation")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for scheduler to stop")
	}
	deadline := time.Now().Add(2 * time.Second)
	for running.Load() != 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := running.Load(); got != 0 {
		t.Fatalf("workers still running after Run returned: %d", got)
	}

	for _, id := range []board.TaskID{"A", "B"} {
		task, _ := b.Task(id)
		if task.Status != board.Cancelled {
			t.Fatalf("%s status = %s, want cancelled", id, task.Status)
		}
	}
	var cancelled, failed int
	for _, kind := range sink.Kinds() {
		switch kind {
		case schema.KindTaskCancelled:
			cancelled++
		case schema.KindTaskFailed:
			failed++
		}
	}
	if cancelled != 2 || failed != 0 {
		t.Fatalf("cancelled=%d failed=%d, want 2/0", cancelled, failed)
	}
}

func TestJoinAnyCancelsLoserContext(t *testing.T) {
	b := board.New()
	for _, task := range []board.Task{
		{ID: "A"},
		{ID: "B"},
		{ID: "C"},
	} {
		if err := b.Add(task); err != nil {
			t.Fatalf("Add %s: %v", task.ID, err)
		}
	}
	if err := b.AddEdge("A", "C", board.JoinAny); err != nil {
		t.Fatalf("AddEdge A->C: %v", err)
	}
	if err := b.AddEdge("B", "C", board.JoinAny); err != nil {
		t.Fatalf("AddEdge B->C: %v", err)
	}

	aStarted := make(chan struct{})
	bStarted := make(chan struct{})
	run := func(ctx context.Context, task board.Task, _ map[board.TaskID]any) (any, error) {
		switch task.ID {
		case "A":
			close(aStarted)
			<-bStarted
			return "A", nil
		case "B":
			close(bStarted)
			select {
			case <-ctx.Done():
				t.Log("canceled")
			case <-time.After(2 * time.Second):
				t.Error("loser not canceled")
				return nil, nil
			}
			return nil, ctx.Err()
		default:
			return nil, nil
		}
	}

	bus := event.NewBus()
	sink := event.NewMemorySink()
	bus.AddSink(sink)
	s := &Scheduler{MaxParallel: 4, Bus: bus, RunID: "run-joinany"}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := s.Run(ctx, b, run); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if task, _ := b.Task("B"); task.Status != board.Cancelled {
		t.Fatalf("B status = %s, want cancelled", task.Status)
	}
	var cancelled, failed int
	for _, kind := range sink.Kinds() {
		switch kind {
		case schema.KindTaskCancelled:
			cancelled++
		case schema.KindTaskFailed:
			failed++
		}
	}
	if cancelled != 1 || failed != 0 {
		t.Fatalf("cancelled=%d failed=%d, want 1/0", cancelled, failed)
	}
}

func TestSchedulerReturnsTaskFailureRootCause(t *testing.T) {
	b := board.New()
	if err := b.Add(board.Task{ID: "A", Subject: "alpha"}); err != nil {
		t.Fatalf("Add A: %v", err)
	}
	s := &Scheduler{MaxParallel: 1, RunID: "run-fail"}
	_, err := s.Run(context.Background(), b, func(context.Context, board.Task, map[board.TaskID]any) (any, error) {
		return nil, errors.New("boom")
	})
	if err == nil {
		t.Fatal("expected failure error")
	}
	if !strings.Contains(err.Error(), "boom") || !strings.Contains(err.Error(), "A") {
		t.Fatalf("error = %q, want boom and task id A", err)
	}
}

func TestSchedulerSerializesWriteScopeConflicts(t *testing.T) {
	b := board.New()
	if err := b.Add(board.Task{ID: "a", Subject: "a", WriteScope: []string{"src"}}); err != nil {
		t.Fatalf("Add a: %v", err)
	}
	if err := b.Add(board.Task{ID: "b", Subject: "b", WriteScope: []string{"src/lib"}}); err != nil {
		t.Fatalf("Add b: %v", err)
	}
	rec := newRecorder()
	s := &Scheduler{MaxParallel: 4, RunID: "run-scope"}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := s.Run(ctx, b, rec.runner(map[board.TaskID]time.Duration{
		"a": 30 * time.Millisecond,
		"b": 20 * time.Millisecond,
	})); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := rec.maxConcurrent(); got != 1 {
		t.Fatalf("max concurrent = %d, want 1 (write scope conflict)", got)
	}
	if !rec.start("a").Before(rec.start("b")) || rec.end("a").After(rec.start("b")) {
		t.Fatal("overlapping write scopes were not serialized by lower ID first")
	}
}

// JoinAny 汇聚节点的 input 只应包含"赢家"的结果：
// 输家被取消、没有 completed 值，绝不能出现在 in 里（否则下游会拿到 nil 当结果）。
func TestJoinAnyJoinNodeGetsOnlyWinnerInput(t *testing.T) {
	b := board.New()
	for _, task := range []board.Task{{ID: "A"}, {ID: "B"}, {ID: "C"}} {
		if err := b.Add(task); err != nil {
			t.Fatalf("Add %s: %v", task.ID, err)
		}
	}
	if err := b.AddEdge("A", "C", board.JoinAny); err != nil {
		t.Fatalf("AddEdge A->C: %v", err)
	}
	if err := b.AddEdge("B", "C", board.JoinAny); err != nil {
		t.Fatalf("AddEdge B->C: %v", err)
	}

	var mu sync.Mutex
	joinInput := map[board.TaskID]any{}
	bStarted := make(chan struct{})
	run := func(ctx context.Context, task board.Task, in map[board.TaskID]any) (any, error) {
		switch task.ID {
		case "A":
			<-bStarted // 保证 B 已开跑，才会被 JoinAny 取消
			return "A-value", nil
		case "B":
			close(bStarted)
			<-ctx.Done()
			return nil, ctx.Err()
		default:
			mu.Lock()
			for from, value := range in {
				joinInput[from] = value
			}
			mu.Unlock()
			return "C-value", nil
		}
	}

	bus := event.NewBus()
	bus.AddSink(event.NewMemorySink())
	s := &Scheduler{MaxParallel: 4, Bus: bus, RunID: "run-winner"}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	completed, err := s.Run(ctx, b, run)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(joinInput) != 1 {
		t.Fatalf("join input = %v, want only the winner", joinInput)
	}
	if got, ok := joinInput["A"]; !ok || got != "A-value" {
		t.Fatalf("join input[A] = %v (present=%v), want A-value", got, ok)
	}
	if _, ok := joinInput["B"]; ok {
		t.Fatalf("cancelled loser B leaked into join input: %v", joinInput)
	}
	if len(completed) != 2 { // A 与 C
		t.Fatalf("completed = %v, want A and C", completed)
	}
}

// 事件写失败必须上抛：事件流是审计与回放的唯一真源，静默丢事件等于假装那一步没发生。
func TestSchedulerSurfacesEmitFailure(t *testing.T) {
	b := board.New()
	if err := b.Add(board.Task{ID: "A"}); err != nil {
		t.Fatalf("Add: %v", err)
	}

	bus := event.NewBus()
	if err := bus.Close(); err != nil { // 关掉之后每次 Emit 都报 "bus is closed"
		t.Fatalf("Close: %v", err)
	}

	s := &Scheduler{Bus: bus, RunID: "run-emit"}
	completed, err := s.Run(context.Background(), b, func(_ context.Context, _ board.Task, _ map[board.TaskID]any) (any, error) {
		return "ok", nil
	})
	if err == nil || !strings.Contains(err.Error(), "emit") {
		t.Fatalf("err = %v, want emit failure", err)
	}
	// 任务本身跑完了：错误来自事件通道，不是执行失败。
	if len(completed) != 1 {
		t.Fatalf("completed = %v, want the task to have finished", completed)
	}
	if task, _ := b.Task("A"); task.Status != board.Completed {
		t.Fatalf("A status = %s, want completed", task.Status)
	}
}
