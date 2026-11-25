package main

import (
	"context"
	"strings"
	"testing"
)

func TestRunInteractive(t *testing.T) {
	in := "say hello\n\n/help\n/exit\n"
	var out strings.Builder

	var calls []string
	turn := func(_ context.Context, line string) (string, error) {
		calls = append(calls, line)
		return "echo:" + line, nil
	}

	err := runInteractive(context.Background(), turn, strings.NewReader(in), &out, "/work", "fake", nil)
	if err != nil {
		t.Fatalf("runInteractive: %v", err)
	}
	got := out.String()
	if !strings.Contains(got, "echo:say hello") {
		t.Fatalf("missing echo output:\n%s", got)
	}
	if !strings.Contains(got, "/help") {
		t.Fatalf("missing help output:\n%s", got)
	}
	if len(calls) != 1 {
		t.Fatalf("expected 1 turn, got %d (%v)", len(calls), calls)
	}
}

func TestRunInteractiveEmptyTurnOutput(t *testing.T) {
	var out strings.Builder
	turn := func(_ context.Context, _ string) (string, error) { return "", nil }
	if err := runInteractive(context.Background(), turn, strings.NewReader("x\n/quit\n"), &out, "/w", "m", nil); err != nil {
		t.Fatalf("runInteractive: %v", err)
	}
	if !strings.Contains(out.String(), "(no output)") {
		t.Fatalf("expected (no output):\n%s", out.String())
	}
}

func TestRunInteractiveExitConfirm(t *testing.T) {
	// /exit 后输入 n 不退出；再 /exit 输入 y 退出。
	in := "one\n/exit\nn\ntwo\n/exit\ny\n"
	var out strings.Builder
	var calls []string
	turn := func(_ context.Context, line string) (string, error) {
		calls = append(calls, line)
		return "echo:" + line, nil
	}
	if err := runInteractive(context.Background(), turn, strings.NewReader(in), &out, "/w", "m", nil); err != nil {
		t.Fatalf("runInteractive: %v", err)
	}
	if len(calls) != 2 {
		t.Fatalf("expected 2 turns, got %d (%v)", len(calls), calls)
	}
	if !strings.Contains(out.String(), "exit session? [y/N]") {
		t.Fatalf("missing exit confirmation prompt:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "echo:two") {
		t.Fatalf("second turn should still run after declining exit:\n%s", out.String())
	}
}
