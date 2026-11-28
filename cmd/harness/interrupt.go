package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sync"
	"syscall"
)

// interrupts 统一处理 Ctrl+C / SIGTERM。
//
// 交互模式下正在跑一轮对话时，**第一次只取消这一轮**（不退出进程），
// 再按一次才退出；空闲时或非交互模式，第一次就取消整个 run。
type interrupts struct {
	ctx    context.Context
	cancel context.CancelFunc
	out    io.Writer

	mu         sync.Mutex
	gen        int
	armed      bool
	cancelTurn context.CancelFunc

	signals chan os.Signal
	once    sync.Once
}

func newInterrupts(parent context.Context, out io.Writer) *interrupts {
	ctx, cancel := context.WithCancel(parent)
	i := &interrupts{
		ctx:     ctx,
		cancel:  cancel,
		out:     out,
		signals: make(chan os.Signal, 4),
	}
	signal.Notify(i.signals, os.Interrupt, syscall.SIGTERM)
	go i.loop()
	return i
}

func (i *interrupts) loop() {
	for sig := range i.signals {
		i.mu.Lock()
		armed := i.armed
		cancelTurn := i.cancelTurn
		i.armed = false
		i.mu.Unlock()

		if armed && cancelTurn != nil {
			fmt.Fprintln(i.out, "\n[interrupted] Ctrl+C again to exit")
			cancelTurn()
			continue
		}

		// 没有正在跑的轮次：退出整个 run。先把信号交还给默认处理，
		// 这样进程清理期间再按一次 Ctrl+C 能立刻结束（不必等收尾）。
		signal.Stop(i.signals)
		fmt.Fprintf(i.out, "\n[exit] %s\n", sig)
		i.cancel()
		return
	}
}

// ArmTurn 登记当前轮次的取消函数，返回的函数在轮次结束时调用以解除登记。
// 用代次号判断，避免把下一轮才登记的取消函数误清掉。
func (i *interrupts) ArmTurn(cancel context.CancelFunc) func() {
	i.mu.Lock()
	i.gen++
	gen := i.gen
	i.armed = true
	i.cancelTurn = cancel
	i.mu.Unlock()
	return func() {
		i.mu.Lock()
		if i.gen == gen {
			i.armed = false
			i.cancelTurn = nil
		}
		i.mu.Unlock()
	}
}

// Close 停止监听并取消上下文；可重复调用。
func (i *interrupts) Close() {
	i.once.Do(func() {
		signal.Stop(i.signals)
		i.cancel()
	})
}
