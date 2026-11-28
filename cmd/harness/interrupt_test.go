package main

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condition not met within 2s")
}

// 第一次 Ctrl+C 只取消当前轮，run 的 ctx 仍然活着；第二次才取消整个 run。
func TestInterruptsCancelTurnThenRun(t *testing.T) {
	parent, cancelParent := context.WithCancel(context.Background())
	defer cancelParent()

	var buf bytes.Buffer
	ir := newInterrupts(parent, &buf)
	defer ir.Close()

	turnCtx, cancelTurn := context.WithCancel(parent)
	disarm := ir.ArmTurn(cancelTurn)
	defer disarm()

	ir.signals <- os.Interrupt
	waitFor(t, func() bool { return turnCtx.Err() != nil })
	if ir.ctx.Err() != nil {
		t.Fatal("first interrupt must not cancel the whole run")
	}
	if !strings.Contains(buf.String(), "Ctrl+C again to exit") {
		t.Fatalf("missing hint: %q", buf.String())
	}

	ir.signals <- os.Interrupt
	waitFor(t, func() bool { return ir.ctx.Err() != nil })
	if !strings.Contains(buf.String(), "[exit]") {
		t.Fatalf("missing exit notice: %q", buf.String())
	}
}

// 空闲时（没有登记轮次）第一次 Ctrl+C 就退出。
func TestInterruptsIdleExitsImmediately(t *testing.T) {
	parent, cancelParent := context.WithCancel(context.Background())
	defer cancelParent()

	var buf bytes.Buffer
	ir := newInterrupts(parent, &buf)
	defer ir.Close()

	ir.signals <- os.Interrupt
	waitFor(t, func() bool { return ir.ctx.Err() != nil })
	if !strings.Contains(buf.String(), "[exit]") {
		t.Fatalf("missing exit notice: %q", buf.String())
	}
}

// 轮次结束后解除登记：之后的 Ctrl+C 走退出，不会误取消上一轮的 ctx。
func TestInterruptsDisarmPreventsStaleCancel(t *testing.T) {
	parent, cancelParent := context.WithCancel(context.Background())
	defer cancelParent()

	var buf bytes.Buffer
	ir := newInterrupts(parent, &buf)
	defer ir.Close()

	first, cancelFirst := context.WithCancel(parent)
	disarmFirst := ir.ArmTurn(cancelFirst)
	disarmFirst() // 这一轮已经结束

	ir.signals <- os.Interrupt
	waitFor(t, func() bool { return ir.ctx.Err() != nil })
	if first.Err() != nil {
		t.Fatal("disarmed turn must not be canceled by a later interrupt")
	}
}
