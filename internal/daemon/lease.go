// Package daemon 实现 harnessd 的服务壳：租约、空闲退出、连接处理与方法分发。
// 传输无关——通过 Conn 接口收发 JSONL 帧，WS / TCP / stdio 由外层适配。
package daemon

import (
	"sync"
	"time"
)

// LeaseManager 维护客户端租约。每个连接持有一个 lease id，心跳续租；
// TTL 到期未续的租约自动失效，避免客户端崩溃导致 daemon 永不退出。
type LeaseManager struct {
	mu   sync.Mutex
	ttl  time.Duration
	now  func() time.Time
	item map[string]time.Time // leaseID → 到期时间
}

// NewLeaseManager 创建租约管理器。ttl<=0 时用默认 2 分钟。
func NewLeaseManager(ttl time.Duration) *LeaseManager {
	if ttl <= 0 {
		ttl = 2 * time.Minute
	}
	return &LeaseManager{ttl: ttl, now: time.Now, item: make(map[string]time.Time)}
}

// Grant 发放或续租一个租约，返回新的到期时间。
func (m *LeaseManager) Grant(leaseID string) time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	exp := m.now().Add(m.ttl)
	m.item[leaseID] = exp
	return exp
}

// Revoke 释放租约（连接关闭时调用）。
func (m *LeaseManager) Revoke(leaseID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.item, leaseID)
}

// Active 返回当前有效租约数（惰性清理过期项）。
func (m *LeaseManager) Active() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := m.now()
	for id, exp := range m.item {
		if !now.Before(exp) {
			delete(m.item, id)
		}
	}
	return len(m.item)
}

// TTL 返回租约有效期（供配置展示与测试）。
func (m *LeaseManager) TTL() time.Duration { return m.ttl }
