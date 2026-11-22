// Package board 提供基于 DAG 的任务板：依赖、就绪集合与状态迁移。
//
// 设计约束：
//   - Add 允许前向声明依赖，AddEdge 要求两端节点已存在；
//   - ReadySet 只反映图依赖，写集冲突由调度器在派发时串行化；
//   - 所有返回的 ID 列表都按 ID 排序，保证确定性。
package board

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
)

// TaskID 是任务标识。
type TaskID string

// Status 是任务状态。
type Status uint8

const (
	Pending Status = iota
	Running
	Completed
	Failed
	Blocked
	Cancelled
)

// String 返回稳定的状态名，用于快照与日志。
func (s Status) String() string {
	switch s {
	case Pending:
		return "pending"
	case Running:
		return "running"
	case Completed:
		return "completed"
	case Failed:
		return "failed"
	case Blocked:
		return "blocked"
	case Cancelled:
		return "cancelled"
	default:
		return fmt.Sprintf("unknown(%d)", uint8(s))
	}
}

// Task 是任务板上的一个节点。
type Task struct {
	ID         TaskID   `json:"id"`
	Subject    string   `json:"subject"`
	Prompt     string   `json:"prompt,omitempty"`
	BlockedBy  []TaskID `json:"blocked_by,omitempty"`
	WriteScope []string `json:"write_scope,omitempty"`
	Status     Status   `json:"status"`
	Attempt    int      `json:"attempt"`
}

// JoinMode 是入边汇聚语义。
type JoinMode uint8

const (
	JoinAll JoinMode = iota
	JoinAny
)

// String 返回稳定的汇聚模式名。
func (m JoinMode) String() string {
	if m == JoinAny {
		return "any"
	}
	return "all"
}

type edgeKey struct {
	from TaskID
	to   TaskID
}

// Board 是 DAG 任务板。
type Board struct {
	tasks map[TaskID]Task
	edges map[edgeKey]JoinMode
	out   map[TaskID]map[TaskID]JoinMode
	in    map[TaskID]map[TaskID]JoinMode

	// OnCancel 在任务被置为 Cancelled 后同步调用，供调度器取消执行中的 ctx。
	OnCancel func(TaskID)
}

// New 创建空任务板。
func New() *Board {
	return &Board{
		tasks: make(map[TaskID]Task),
		edges: make(map[edgeKey]JoinMode),
		out:   make(map[TaskID]map[TaskID]JoinMode),
		in:    make(map[TaskID]map[TaskID]JoinMode),
	}
}

// Add 添加任务。空 ID / 重复 ID 报错；BlockedBy 会按 JoinAll 建立前向边。
func (b *Board) Add(t Task) error {
	if t.ID == "" {
		return errors.New("board: task id must not be empty")
	}
	if _, exists := b.tasks[t.ID]; exists {
		return fmt.Errorf("board: task %q already exists", t.ID)
	}
	t.Status = Pending
	t.Attempt = 0
	if t.BlockedBy != nil {
		t.BlockedBy = append([]TaskID(nil), t.BlockedBy...)
	}
	if t.WriteScope != nil {
		t.WriteScope = append([]string(nil), t.WriteScope...)
	}
	b.tasks[t.ID] = t
	b.ensure(t.ID)
	for _, from := range t.BlockedBy {
		b.addEdge(from, t.ID, JoinAll)
	}
	return nil
}

// AddEdge 添加依赖边；两端节点必须已存在，自环报错。
func (b *Board) AddEdge(from, to TaskID, mode JoinMode) error {
	if from == to {
		return fmt.Errorf("board: self loop on task %q is not allowed", from)
	}
	if mode != JoinAll && mode != JoinAny {
		return fmt.Errorf("board: invalid join mode %d", uint8(mode))
	}
	if _, ok := b.tasks[from]; !ok {
		return fmt.Errorf("board: edge source %q does not exist", from)
	}
	if _, ok := b.tasks[to]; !ok {
		return fmt.Errorf("board: edge target %q does not exist", to)
	}
	b.addEdge(from, to, mode)
	return nil
}

func (b *Board) addEdge(from, to TaskID, mode JoinMode) {
	b.ensure(from)
	b.ensure(to)
	key := edgeKey{from: from, to: to}
	if _, exists := b.edges[key]; exists {
		b.edges[key] = mode
		b.out[from][to] = mode
		b.in[to][from] = mode
		return
	}
	b.edges[key] = mode
	b.out[from][to] = mode
	b.in[to][from] = mode
}

func (b *Board) ensure(id TaskID) {
	if b.out[id] == nil {
		b.out[id] = make(map[TaskID]JoinMode)
	}
	if b.in[id] == nil {
		b.in[id] = make(map[TaskID]JoinMode)
	}
}

// Validate 校验边两端存在并做 DFS 环检测。
func (b *Board) Validate() error {
	for key := range b.edges {
		if _, ok := b.tasks[key.from]; !ok {
			return fmt.Errorf("board: edge source %q does not exist", key.from)
		}
		if _, ok := b.tasks[key.to]; !ok {
			return fmt.Errorf("board: edge target %q does not exist", key.to)
		}
	}

	const (
		unvisited = 0
		visiting  = 1
		done      = 2
	)
	state := make(map[TaskID]uint8, len(b.tasks))
	var visit func(TaskID) error
	visit = func(id TaskID) error {
		switch state[id] {
		case visiting:
			return fmt.Errorf("board: cycle detected at task %q", id)
		case done:
			return nil
		}
		state[id] = visiting
		for next := range b.out[id] {
			if err := visit(next); err != nil {
				return err
			}
		}
		state[id] = done
		return nil
	}
	for id := range b.tasks {
		if state[id] == unvisited {
			if err := visit(id); err != nil {
				return err
			}
		}
	}
	return nil
}

// ReadySet 返回图依赖已满足且仍为 Pending 的任务，按 ID 排序。
func (b *Board) ReadySet() []TaskID {
	ids := make([]TaskID, 0)
	for id, task := range b.tasks {
		if task.Status == Pending && b.isReady(id) {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

func (b *Board) isReady(id TaskID) bool {
	in := b.in[id]
	if len(in) == 0 {
		return true
	}
	allJoinAllCompleted := true
	hasJoinAny := false
	anyCompleted := false
	for from, mode := range in {
		status := b.tasks[from].Status
		if mode == JoinAny {
			hasJoinAny = true
			if status == Completed {
				anyCompleted = true
			}
			continue
		}
		if status != Completed {
			allJoinAllCompleted = false
		}
	}
	if !allJoinAllCompleted {
		return false
	}
	if hasJoinAny && !anyCompleted {
		return false
	}
	return true
}

// Predecessors 返回任务的直接前驱，按 ID 排序。
func (b *Board) Predecessors(id TaskID) []TaskID {
	ids := make([]TaskID, 0, len(b.in[id]))
	for from := range b.in[id] {
		ids = append(ids, from)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids
}

// Start 将 Pending 任务置为 Running，并递增 Attempt。
func (b *Board) Start(id TaskID) error {
	task, ok := b.tasks[id]
	if !ok {
		return fmt.Errorf("board: task %q does not exist", id)
	}
	if task.Status != Pending {
		return fmt.Errorf("board: task %q is %s, want pending", id, task.Status)
	}
	task.Status = Running
	task.Attempt++
	b.tasks[id] = task
	return nil
}

// Complete 将 Running 任务置为 Completed，返回因此新就绪的 ID。
func (b *Board) Complete(id TaskID) []TaskID {
	task, ok := b.tasks[id]
	if !ok || task.Status != Running {
		return nil
	}
	before := b.readySet(b.ReadySet())
	task.Status = Completed
	b.tasks[id] = task

	// JoinAny：任一前驱完成后取消其余前驱，但不让取消失败反向阻塞当前汇聚节点。
	for to, mode := range b.out[id] {
		if mode != JoinAny {
			continue
		}
		target := b.tasks[to]
		if target.Status != Pending {
			continue
		}
		for from, edgeMode := range b.in[to] {
			if from == id || edgeMode != JoinAny {
				continue
			}
			other := b.tasks[from]
			if other.Status == Pending || other.Status == Running {
				b.cancelTask(from, to)
			}
		}
	}
	return b.newReady(before)
}

// Fail 将 Running 任务置为 Failed，并把下游递归置为 Blocked。
func (b *Board) Fail(id TaskID) []TaskID {
	task, ok := b.tasks[id]
	if !ok || task.Status != Running {
		return nil
	}
	before := b.readySet(b.ReadySet())
	task.Status = Failed
	b.tasks[id] = task
	b.blockDownstream(id)
	return b.newReady(before)
}

// Cancel 将任务置为 Cancelled，并把下游递归置为 Blocked。
func (b *Board) Cancel(id TaskID) {
	b.cancelTask(id, "")
}

func (b *Board) cancelTask(id, skip TaskID) {
	task, ok := b.tasks[id]
	if !ok {
		return
	}
	if task.Status != Pending && task.Status != Running {
		return
	}
	task.Status = Cancelled
	b.tasks[id] = task
	b.notifyCancel(id)
	for next := range b.out[id] {
		if next == skip {
			continue
		}
		child := b.tasks[next]
		if child.Status == Pending {
			child.Status = Blocked
			b.tasks[next] = child
			b.blockDownstream(next)
		}
	}
}

func (b *Board) notifyCancel(id TaskID) {
	if b.OnCancel != nil {
		b.OnCancel(id)
	}
}

// blockDownstream 递归阻断 Pending 下游；Running 子节点不降级，
// 因为它已经在执行，是否取消由调度器决定。
func (b *Board) blockDownstream(id TaskID) {
	for next := range b.out[id] {
		task := b.tasks[next]
		if task.Status == Pending {
			task.Status = Blocked
			b.tasks[next] = task
			b.blockDownstream(next)
		}
	}
}

// Settled 表示没有 Pending / Running 的任务。
func (b *Board) Settled() bool {
	for _, task := range b.tasks {
		if task.Status == Pending || task.Status == Running {
			return false
		}
	}
	return true
}

// Task 返回任务副本。
func (b *Board) Task(id TaskID) (Task, bool) {
	task, ok := b.tasks[id]
	return task, ok
}

// Tasks 返回按 ID 排序的任务副本。
func (b *Board) Tasks() []Task {
	tasks := make([]Task, 0, len(b.tasks))
	for _, task := range b.tasks {
		tasks = append(tasks, task)
	}
	sort.Slice(tasks, func(i, j int) bool { return tasks[i].ID < tasks[j].ID })
	return tasks
}

func (b *Board) readySet(ids []TaskID) map[TaskID]bool {
	set := make(map[TaskID]bool, len(ids))
	for _, id := range ids {
		set[id] = true
	}
	return set
}

func (b *Board) newReady(before map[TaskID]bool) []TaskID {
	var fresh []TaskID
	for _, id := range b.ReadySet() {
		if !before[id] {
			fresh = append(fresh, id)
		}
	}
	return fresh
}

// Snapshot 返回包含 tasks、edges、status 的 JSON，便于审计与调试。
func (b *Board) Snapshot() ([]byte, error) {
	type edgeSnapshot struct {
		From TaskID   `json:"from"`
		To   TaskID   `json:"to"`
		Join JoinMode `json:"join"`
	}
	tasks := b.Tasks()
	edges := make([]edgeSnapshot, 0, len(b.edges))
	for key, mode := range b.edges {
		edges = append(edges, edgeSnapshot{From: key.from, To: key.to, Join: mode})
	}
	sort.Slice(edges, func(i, j int) bool {
		if edges[i].From != edges[j].From {
			return edges[i].From < edges[j].From
		}
		return edges[i].To < edges[j].To
	})
	status := make(map[TaskID]string, len(tasks))
	for _, task := range tasks {
		status[task.ID] = task.Status.String()
	}
	payload := struct {
		Tasks  []Task            `json:"tasks"`
		Edges  []edgeSnapshot    `json:"edges"`
		Status map[TaskID]string `json:"status"`
	}{
		Tasks:  tasks,
		Edges:  edges,
		Status: status,
	}
	return json.MarshalIndent(payload, "", "  ")
}
