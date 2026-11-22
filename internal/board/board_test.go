package board

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func mustAdd(t *testing.T, b *Board, tasks ...Task) {
	t.Helper()
	for _, task := range tasks {
		if err := b.Add(task); err != nil {
			t.Fatalf("Add %s: %v", task.ID, err)
		}
	}
}

func mustEdge(t *testing.T, b *Board, from, to TaskID, mode JoinMode) {
	t.Helper()
	if err := b.AddEdge(from, to, mode); err != nil {
		t.Fatalf("AddEdge %s->%s: %v", from, to, err)
	}
}

func TestReadySetSortedAndForwardDeclaration(t *testing.T) {
	b := New()
	mustAdd(t, b,
		Task{ID: "C"},
		Task{ID: "B", BlockedBy: []TaskID{"A"}},
		Task{ID: "A"},
	)
	if err := b.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if got, want := b.ReadySet(), []TaskID{"A", "C"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ReadySet = %v, want %v", got, want)
	}

	if err := b.Start("A"); err != nil {
		t.Fatalf("Start A: %v", err)
	}
	fresh := b.Complete("A")
	if got, want := fresh, []TaskID{"B"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Complete A new ready = %v, want %v", got, want)
	}
	if got, want := b.ReadySet(), []TaskID{"B", "C"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ReadySet after A = %v, want %v", got, want)
	}
}

func TestJoinAll(t *testing.T) {
	b := New()
	mustAdd(t, b, Task{ID: "A"}, Task{ID: "B"}, Task{ID: "C"})
	mustEdge(t, b, "A", "C", JoinAll)
	mustEdge(t, b, "B", "C", JoinAll)

	if err := b.Start("A"); err != nil {
		t.Fatalf("Start A: %v", err)
	}
	if got := b.Complete("A"); len(got) != 0 {
		t.Fatalf("Complete A new ready = %v, want none", got)
	}
	if err := b.Start("B"); err != nil {
		t.Fatalf("Start B: %v", err)
	}
	if got, want := b.Complete("B"), []TaskID{"C"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Complete B new ready = %v, want %v", got, want)
	}
}

func TestJoinAnyCancelsOtherPredecessors(t *testing.T) {
	b := New()
	mustAdd(t, b, Task{ID: "A"}, Task{ID: "B"}, Task{ID: "C"})
	mustEdge(t, b, "A", "C", JoinAny)
	mustEdge(t, b, "B", "C", JoinAny)

	if err := b.Start("A"); err != nil {
		t.Fatalf("Start A: %v", err)
	}
	b.Complete("A")
	if task, _ := b.Task("B"); task.Status != Cancelled {
		t.Fatalf("B status = %s, want cancelled", task.Status)
	}
	if got, want := b.ReadySet(), []TaskID{"C"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ReadySet = %v, want %v", got, want)
	}
}

func TestValidateDetectsCycle(t *testing.T) {
	b := New()
	mustAdd(t, b, Task{ID: "A"}, Task{ID: "B"}, Task{ID: "C"})
	mustEdge(t, b, "A", "B", JoinAll)
	mustEdge(t, b, "B", "C", JoinAll)
	mustEdge(t, b, "C", "A", JoinAll)
	err := b.Validate()
	if err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("Validate error = %v, want cycle", err)
	}
}

func TestFailBlocksMultiLayer(t *testing.T) {
	b := New()
	mustAdd(t, b, Task{ID: "A"}, Task{ID: "B"}, Task{ID: "C"})
	mustEdge(t, b, "A", "B", JoinAll)
	mustEdge(t, b, "B", "C", JoinAll)

	if err := b.Start("A"); err != nil {
		t.Fatalf("Start A: %v", err)
	}
	b.Fail("A")
	for _, id := range []TaskID{"B", "C"} {
		task, _ := b.Task(id)
		if task.Status != Blocked {
			t.Fatalf("%s status = %s, want blocked", id, task.Status)
		}
	}
	if !b.Settled() {
		t.Fatal("board should be settled")
	}
}

func TestSnapshotParses(t *testing.T) {
	b := New()
	mustAdd(t, b, Task{ID: "A"}, Task{ID: "B"})
	mustEdge(t, b, "A", "B", JoinAll)
	if err := b.Start("A"); err != nil {
		t.Fatalf("Start A: %v", err)
	}
	b.Complete("A")

	data, err := b.Snapshot()
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(data, &payload); err != nil {
		t.Fatalf("unmarshal snapshot: %v", err)
	}
	for _, key := range []string{"tasks", "edges", "status"} {
		if _, ok := payload[key]; !ok {
			t.Fatalf("snapshot missing %q: %s", key, data)
		}
	}
}

func TestOnCancelJoinAny(t *testing.T) {
	b := New()
	mustAdd(t, b, Task{ID: "A"}, Task{ID: "B"}, Task{ID: "C"})
	mustEdge(t, b, "A", "C", JoinAny)
	mustEdge(t, b, "B", "C", JoinAny)
	var cancelled []TaskID
	b.OnCancel = func(id TaskID) { cancelled = append(cancelled, id) }

	if err := b.Start("A"); err != nil {
		t.Fatalf("Start A: %v", err)
	}
	b.Complete("A")
	if !reflect.DeepEqual(cancelled, []TaskID{"B"}) {
		t.Fatalf("OnCancel = %v, want [B]", cancelled)
	}
}

func TestOnCancelPublicCancel(t *testing.T) {
	b := New()
	mustAdd(t, b, Task{ID: "A"})
	var cancelled []TaskID
	b.OnCancel = func(id TaskID) { cancelled = append(cancelled, id) }
	b.Cancel("A")
	if !reflect.DeepEqual(cancelled, []TaskID{"A"}) {
		t.Fatalf("OnCancel = %v, want [A]", cancelled)
	}
}

func TestJoinAnyDoesNotCancelJoinAllPredecessor(t *testing.T) {
	b := New()
	mustAdd(t, b, Task{ID: "A"}, Task{ID: "B"}, Task{ID: "C"})
	mustEdge(t, b, "A", "C", JoinAll)
	mustEdge(t, b, "B", "C", JoinAny)

	if err := b.Start("A"); err != nil {
		t.Fatalf("Start A: %v", err)
	}
	if err := b.Start("B"); err != nil {
		t.Fatalf("Start B: %v", err)
	}
	b.Complete("B")
	if a, _ := b.Task("A"); a.Status != Running {
		t.Fatalf("A status = %s, want running (JoinAll must not be canceled)", a.Status)
	}
	if c, _ := b.Task("C"); c.Status != Pending {
		t.Fatalf("C status = %s, want pending", c.Status)
	}
	if got := b.ReadySet(); len(got) != 0 {
		t.Fatalf("ReadySet = %v, want none", got)
	}
	if got, want := b.Complete("A"), []TaskID{"C"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Complete A new ready = %v, want %v", got, want)
	}
}

func TestPredecessorsSorted(t *testing.T) {
	b := New()
	mustAdd(t, b, Task{ID: "A"}, Task{ID: "B"}, Task{ID: "C"})
	mustEdge(t, b, "B", "C", JoinAll)
	mustEdge(t, b, "A", "C", JoinAny)
	if got, want := b.Predecessors("C"), []TaskID{"A", "B"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Predecessors = %v, want %v", got, want)
	}
	if got := b.Predecessors("A"); len(got) != 0 {
		t.Fatalf("Predecessors(A) = %v, want empty", got)
	}
}

func TestAddAndEdgeValidation(t *testing.T) {
	b := New()
	if err := b.Add(Task{ID: ""}); err == nil {
		t.Fatal("empty task ID should fail")
	}
	mustAdd(t, b, Task{ID: "A"})
	if err := b.Add(Task{ID: "A"}); err == nil {
		t.Fatal("duplicate task ID should fail")
	}
	if err := b.AddEdge("missing", "A", JoinAll); err == nil {
		t.Fatal("missing edge source should fail")
	}
	if err := b.AddEdge("A", "A", JoinAll); err == nil {
		t.Fatal("self loop should fail")
	}
}
