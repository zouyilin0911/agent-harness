package main

import (
	"strings"
	"testing"
)

func TestParsePlanWithProseAndFence(t *testing.T) {
	content := "Sure! here is the plan:\n```json\n" +
		`[{"id":"a","subject":"a","prompt":"do a","blocked_by":[]},` +
		`{"id":"b","subject":"b","prompt":"do b","blocked_by":["a"]}]` +
		"\n```\n"
	steps, err := parsePlan(content)
	if err != nil {
		t.Fatalf("parsePlan: %v", err)
	}
	if len(steps) != 2 || steps[1].ID != "b" || len(steps[1].BlockedBy) != 1 || steps[1].BlockedBy[0] != "a" {
		t.Fatalf("steps = %+v", steps)
	}
}

func TestParsePlanRejectsUnknownBlockedBy(t *testing.T) {
	content := `[{"id":"a","subject":"a","prompt":"do a"},{"id":"b","subject":"b","prompt":"do b","blocked_by":["missing"]}]`
	_, err := parsePlan(content)
	if err == nil || !strings.Contains(err.Error(), "unknown blocked_by") {
		t.Fatalf("error = %v, want unknown blocked_by", err)
	}
}

func TestParsePlanRejectsSelfLoop(t *testing.T) {
	content := `[{"id":"a","subject":"a","prompt":"do a","blocked_by":["a"]}]`
	_, err := parsePlan(content)
	if err == nil || !strings.Contains(err.Error(), "self-loop") {
		t.Fatalf("error = %v, want self-loop", err)
	}
}

func TestParsePlanRejectsInvalidID(t *testing.T) {
	content := `[{"id":"bad id","subject":"a","prompt":"do a"}]`
	_, err := parsePlan(content)
	if err == nil || !strings.Contains(err.Error(), "must match") {
		t.Fatalf("error = %v, want id validation error", err)
	}
}
