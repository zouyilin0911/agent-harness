package daemon

import (
	"sync"
	"time"
)

// IdleWatcher 实现"租约与活跃 turn 归零后等待 idleTimeout 再退出"。
// 宽限期内任何一次 Wake()（新租约 / 新 turn）都会重置倒计时。
// idleTimeout<=0 表示永不退出。
type IdleWatcher struct {
	mu        sync.Mutex
	timeout   time.Duration
	now       func() time.Time
	deadline  time.Time
	onTimeout func()
	timer     *time.Timer
	held      bool
	stopped   bool
}

// NewIdleWatcher 创建空闲监视器。onTimeout 在倒计时归零时调用一次。
func NewIdleWatcher(timeout time.Duration, onTimeout func()) *IdleWatcher {
	w := &IdleWatcher{timeout: timeout, now: time.Now, onTimeout: onTimeout}
	if timeout > 0 {
		w.timer = time.AfterFunc(timeout, w.fire)
		w.timer.Stop()
	}
	return w
}

// Wake 表示有活动，取消当前倒计时并重新开始。
func (w *IdleWatcher) Wake() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped || w.held || w.timeout <= 0 {
		return
	}
	w.deadline = w.now().Add(w.timeout)
	if w.timer == nil {
		w.timer = time.AfterFunc(w.timeout, w.fire)
	}
	w.timer.Reset(w.timeout)
}

// Sleep 表示进入空闲状态，按当前 timeout 启动倒计时。
// 与 Wake 分开是为了让调用方语义清晰：Sleep 只在确认 N=0 且 M=0 时调用。
func (w *IdleWatcher) Sleep() { w.Wake() }

// Hold 暂停空闲倒计时（系统 pin 存在时调用）：取消当前 timer 并清零 deadline。
// 与 Stop 的区别是 Hold 可恢复，Stop 是永久终止。
func (w *IdleWatcher) Hold() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped {
		return
	}
	w.held = true
	w.deadline = time.Time{}
	if w.timer != nil {
		w.timer.Stop()
	}
}

// Unhold 解除暂停；调用方随后应调 Sleep() 或 Wake() 重新计时。
func (w *IdleWatcher) Unhold() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.held = false
}

func (w *IdleWatcher) fire() {
	w.mu.Lock()
	if w.stopped || w.held {
		w.mu.Unlock()
		return
	}
	// 防止旧 timer 回调误触发：只有已到 deadline 才退出。
	if !w.deadline.IsZero() && w.now().Before(w.deadline) {
		w.mu.Unlock()
		return
	}
	w.stopped = true
	w.mu.Unlock()
	if w.onTimeout != nil {
		w.onTimeout()
	}
}

// Stop 停止监视器，不再触发超时。
func (w *IdleWatcher) Stop() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.stopped = true
	if w.timer != nil {
		w.timer.Stop()
	}
}

// Deadline 返回当前退出截止时间（零表示未计时），供状态查询与测试。
func (w *IdleWatcher) Deadline() time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.deadline
}
