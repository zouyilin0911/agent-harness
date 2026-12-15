package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/zouyilin0911/agent-harness/internal/llm"
	"github.com/zouyilin0911/agent-harness/internal/schema"
	"github.com/zouyilin0911/agent-harness/internal/super"
)

// llmPlanner 用模型生成 DAG 计划；模型未返回合法 JSON 时直接报错。
func llmPlanner(provider llm.Provider, model string) super.Planner {
	return func(ctx context.Context, task string) ([]super.PlanStep, error) {
		if provider == nil {
			return nil, errors.New("planner: provider is required")
		}
		response, err := provider.Chat(ctx, llm.Request{
			Messages: []schema.Message{
				{Role: schema.RoleSystem, Content: plannerPrompt},
				{Role: schema.RoleUser, Content: task},
			},
			Temperature: 0,
			MaxTokens:   1500,
		})
		if err != nil {
			return nil, fmt.Errorf("planner: chat failed: %w", err)
		}
		if response == nil {
			return nil, errors.New("planner: model returned a nil response")
		}
		steps, err := parsePlan(response.Message.Content)
		if err != nil {
			return nil, fmt.Errorf("planner: parse plan from %s failed: %w", model, err)
		}
		return steps, nil
	}
}

const plannerPrompt = `you are a planner for a dag task board. return only a json array, no prose and no markdown.
each item must have: id, subject, prompt, blocked_by.
rules:
- ids must be unique, match [A-Za-z0-9_-]{1,40}, and be non-empty
- prompts must be non-empty
- blocked_by lists existing ids that must finish first; use [] for no dependencies
- keep the plan small (2-5 steps)

example 1:
[{"id":"inspect","subject":"inspect repo","prompt":"list the workspace and note the files","blocked_by":[]}]

example 2:
[{"id":"a","subject":"write module","prompt":"write hello.go","blocked_by":[]},{"id":"b","subject":"write test","prompt":"write hello_test.go","blocked_by":[]},{"id":"c","subject":"verify","prompt":"run go test ./...","blocked_by":["a","b"]}]`

var planIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,40}$`)

func parsePlan(content string) ([]super.PlanStep, error) {
	text := stripJSONFence(content)
	var steps []super.PlanStep
	if err := json.Unmarshal([]byte(text), &steps); err != nil {
		return nil, err
	}
	if len(steps) == 0 {
		return nil, errors.New("plan is empty")
	}
	seen := make(map[string]bool, len(steps))
	for _, step := range steps {
		if !planIDPattern.MatchString(step.ID) {
			return nil, fmt.Errorf("plan step id %q must match %s", step.ID, planIDPattern.String())
		}
		if seen[step.ID] {
			return nil, fmt.Errorf("duplicate plan step id %q", step.ID)
		}
		seen[step.ID] = true
	}
	for _, step := range steps {
		if strings.TrimSpace(step.Prompt) == "" {
			return nil, fmt.Errorf("plan step %q prompt must not be empty", step.ID)
		}
		for _, dependency := range step.BlockedBy {
			if dependency == step.ID {
				return nil, fmt.Errorf("plan step %q has a self-loop", step.ID)
			}
			if !seen[dependency] {
				return nil, fmt.Errorf("plan step %q refers to unknown blocked_by id %q", step.ID, dependency)
			}
		}
	}
	return steps, nil
}

func stripJSONFence(content string) string {
	text := strings.TrimSpace(content)
	if strings.HasPrefix(text, "```") {
		if index := strings.IndexByte(text, '\n'); index >= 0 {
			text = text[index+1:]
		} else {
			text = strings.TrimPrefix(text, "```json")
			text = strings.TrimPrefix(text, "```")
		}
	}
	text = strings.TrimSpace(text)
	start := strings.Index(text, "[")
	end := strings.LastIndex(text, "]")
	if start >= 0 && end > start {
		return strings.TrimSpace(text[start : end+1])
	}
	return text
}

// fakePlanner 返回固定的三节点计划，供 -fake -dag 离线演示。
func fakePlanner() super.Planner {
	return func(context.Context, string) ([]super.PlanStep, error) {
		return []super.PlanStep{
			{ID: "A", Subject: "list workspace", Prompt: "list the workspace and report what you see"},
			{ID: "B", Subject: "write hello", Prompt: "write hello.txt with the text hello harness"},
			{ID: "C", Subject: "write summary", Prompt: "write a summary to result.md using the upstream results", BlockedBy: []string{"A", "B"}},
		}, nil
	}
}
