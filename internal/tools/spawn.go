package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
)

// SpawnAgentToolName 是派生中 agent 的保留工具名。
const SpawnAgentToolName = "spawn_agent"

// NewSpawnTool 创建 spawn_agent 工具。
// spawn 由调用方注入，负责构造受限工具集、子 memory 与预算切块。
func NewSpawnTool(spawn func(ctx context.Context, task, role string, budgetSteps int) (string, error)) Tool {
	return &spawnAgentTool{spawn: spawn}
}

type spawnAgentTool struct {
	spawn func(ctx context.Context, task, role string, budgetSteps int) (string, error)
}

func (*spawnAgentTool) Name() string { return SpawnAgentToolName }
func (*spawnAgentTool) Description() string {
	return "runs a sub-agent in an isolated context and returns only a summary"
}
func (*spawnAgentTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"task":{"type":"string","description":"task for the sub-agent"},"role":{"type":"string","description":"optional role hint for the sub-agent"},"max_steps":{"type":"integer","description":"optional positive step budget for the sub-agent"}},"required":["task"]}`)
}

func (t *spawnAgentTool) Execute(ctx context.Context, args map[string]any) Result {
	task, err := requiredText(args, "task")
	if err != nil {
		return Result{Content: err.Error(), IsError: true}
	}
	role := ""
	if raw, ok := args["role"]; ok {
		value, ok := raw.(string)
		if !ok {
			return Result{Content: "argument role must be a string", IsError: true}
		}
		role = value
	}
	steps := 0
	if raw, ok := args["max_steps"]; ok {
		value, err := positiveInt(raw)
		if err != nil {
			return Result{Content: "argument max_steps " + err.Error(), IsError: true}
		}
		steps = value
	}
	if t.spawn == nil {
		return Result{Content: "spawn_agent is not configured", IsError: true}
	}
	summary, err := t.spawn(ctx, task, role, steps)
	if err != nil {
		return Result{Content: err.Error(), IsError: true}
	}
	return Result{
		Content: summary,
		Data: map[string]any{
			"role":      role,
			"max_steps": steps,
		},
	}
}

func requiredText(args map[string]any, key string) (string, error) {
	raw, ok := args[key]
	if !ok {
		return "", fmt.Errorf("missing argument %s", key)
	}
	value, ok := raw.(string)
	if !ok {
		return "", fmt.Errorf("argument %s must be a string", key)
	}
	if value == "" {
		return "", fmt.Errorf("argument %s must not be empty", key)
	}
	return value, nil
}

const maxPositiveInt = 1_000_000

func positiveInt(raw any) (int, error) {
	switch value := raw.(type) {
	case int:
		if value <= 0 {
			return 0, fmt.Errorf("must be greater than 0")
		}
		if value > maxPositiveInt {
			return 0, fmt.Errorf("must be at most %d (too large)", maxPositiveInt)
		}
		return value, nil
	case int64:
		if value <= 0 {
			return 0, fmt.Errorf("must be greater than 0")
		}
		if value > maxPositiveInt {
			return 0, fmt.Errorf("must be at most %d (too large)", maxPositiveInt)
		}
		return int(value), nil
	case float64:
		if math.Trunc(value) != value || value <= 0 {
			return 0, fmt.Errorf("must be a positive integer")
		}
		if value > maxPositiveInt {
			return 0, fmt.Errorf("must be at most %d (too large)", maxPositiveInt)
		}
		return int(value), nil
	case json.Number:
		parsed, err := value.Int64()
		if err != nil || parsed <= 0 {
			return 0, fmt.Errorf("must be a positive integer")
		}
		if parsed > maxPositiveInt {
			return 0, fmt.Errorf("must be at most %d (too large)", maxPositiveInt)
		}
		return int(parsed), nil
	default:
		return 0, fmt.Errorf("must be an integer")
	}
}
