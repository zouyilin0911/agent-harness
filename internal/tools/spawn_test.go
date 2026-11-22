package tools

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestSpawnToolExecute(t *testing.T) {
	var gotTask, gotRole string
	var gotSteps int
	tool := NewSpawnTool(func(_ context.Context, task, role string, steps int) (string, error) {
		gotTask = task
		gotRole = role
		gotSteps = steps
		return "child summary", nil
	})
	res := tool.Execute(context.Background(), map[string]any{
		"task":      "inspect repo",
		"role":      "researcher",
		"max_steps": float64(3),
	})
	if res.IsError || res.Content != "child summary" {
		t.Fatalf("result = IsError:%v content:%q", res.IsError, res.Content)
	}
	if gotTask != "inspect repo" || gotRole != "researcher" || gotSteps != 3 {
		t.Fatalf("spawn args = task:%q role:%q steps:%d", gotTask, gotRole, gotSteps)
	}
}

func TestSpawnToolPropagatesError(t *testing.T) {
	tool := NewSpawnTool(func(context.Context, string, string, int) (string, error) {
		return "", errors.New("child exploded")
	})
	res := tool.Execute(context.Background(), map[string]any{"task": "fail"})
	if !res.IsError || res.Content != "child exploded" {
		t.Fatalf("result = IsError:%v content:%q", res.IsError, res.Content)
	}
}

func TestSpawnToolRejectsTooLargeSteps(t *testing.T) {
	tool := NewSpawnTool(func(context.Context, string, string, int) (string, error) {
		return "unused", nil
	})
	res := tool.Execute(context.Background(), map[string]any{
		"task":      "x",
		"max_steps": float64(maxPositiveInt + 1),
	})
	if !res.IsError || !strings.Contains(res.Content, "too large") {
		t.Fatalf("result = IsError:%v content:%q, want too large", res.IsError, res.Content)
	}
}

func TestRegistryWithoutSpawn(t *testing.T) {
	reg := NewRegistry()
	reg.MustRegister(NewSpawnTool(nil))
	if _, ok := reg.Get(SpawnAgentToolName); !ok {
		t.Fatal("spawn_agent should exist in parent registry")
	}
	restricted := reg.Without(SpawnAgentToolName)
	if _, ok := restricted.Get(SpawnAgentToolName); ok {
		t.Fatal("child registry must not contain spawn_agent")
	}
}
