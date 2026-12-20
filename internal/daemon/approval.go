package daemon

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"sync"
	"time"

	"github.com/zouyilin0911/agent-harness/internal/policy"
)

// ApprovalBroker 持有未决审批 ticket，把 policy 的人工确认桥接到协议反向请求。
//
// 流程：
//  1. RealRunner 的 policy.Engine.Ask 调用 Broker.Authorizer(threadID, turnID).Authorize
//  2. policy 判定需要人工时 → Ask → broker.request() 发 server.request/approval + 建 pending
//  3. 阻塞等 approval.resolve(ticket, decision, grant)
//  4. resolve 唤醒等待，返回 policy.Decision；同时推 approval.decision 通知
//
// ticket 在 event.subscribe 时可重放（断线续传），同 ticket 幂等。
type ApprovalBroker struct {
	mu      sync.Mutex
	ttl     time.Duration
	seq     uint64
	pending map[string]*pendingTicket
	notify  func(threadID, method string, params any) // 由 Server.notifyThread 注入
}

type pendingTicket struct {
	ticket    string
	threadID  string
	turnID    string
	req       policy.Request
	createdAt time.Time
	expiresAt time.Time
	decision  chan policy.Decision
	resolved  bool
}

// NewApprovalBroker 创建审批代理。ttl<=0 用默认 5 分钟。
func NewApprovalBroker(ttl time.Duration, notify func(threadID, method string, params any)) *ApprovalBroker {
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	return &ApprovalBroker{ttl: ttl, notify: notify, pending: make(map[string]*pendingTicket)}
}

// Authorizer 返回一个绑定到 thread/turn 的 policy.Authorizer，供 RealRunner 注入 ctx。
func (b *ApprovalBroker) Authorizer(threadID, turnID string) policy.Authorizer {
	return &remoteAuthorizer{broker: b, threadID: threadID, turnID: turnID}
}

type remoteAuthorizer struct {
	broker   *ApprovalBroker
	threadID string
	turnID   string
}

// Authorize 实现 policy.Authorizer：把需要人工的请求转成远程审批并阻塞等待。
// 注意：这里只处理"需要人工"的情况——规则/已授权/自动由 policy.Engine 在其之前处理，
// 因此本 Authorizer 作为 Engine.Ask 的替代被注入时，只会被问到需要 ask 的请求。
func (a *remoteAuthorizer) Authorize(ctx context.Context, req policy.Request) (policy.Decision, error) {
	ticket, ch, err := a.broker.request(a.threadID, a.turnID, req)
	if err != nil {
		return policy.Decision{Allow: false, DecidedBy: "system", Reason: err.Error()}, nil
	}
	select {
	case d := <-ch:
		return d, nil
	case <-ctx.Done():
		_ = a.broker.cancel(ticket, "canceled")
		return policy.Decision{Allow: false, DecidedBy: "system", Reason: "canceled"}, ctx.Err()
	case <-time.After(a.broker.ttl):
		_ = a.broker.cancel(ticket, "expired")
		return policy.Decision{Allow: false, DecidedBy: "system", Reason: "approval expired"}, nil
	}
}

// request 建 pending ticket 并推 server.request/approval 通知。
func (b *ApprovalBroker) request(threadID, turnID string, req policy.Request) (string, <-chan policy.Decision, error) {
	b.mu.Lock()
	b.seq++
	raw := make([]byte, 6)
	_, _ = rand.Read(raw)
	ticket := "sig_" + hex.EncodeToString(raw) + hex.EncodeToString([]byte{byte(b.seq)})
	now := time.Now()
	pt := &pendingTicket{
		ticket: ticket, threadID: threadID, turnID: turnID, req: req,
		createdAt: now, expiresAt: now.Add(b.ttl), decision: make(chan policy.Decision, 1),
	}
	b.pending[ticket] = pt
	params := approvalRequestParams(pt)
	notify := b.notify
	b.mu.Unlock()

	if notify != nil {
		notify(threadID, "server.request/approval", params)
	}
	return ticket, pt.decision, nil
}

// approvalRequestParams 构造前端 ApprovalRequest（对齐 types.ts）。
func approvalRequestParams(pt *pendingTicket) map[string]any {
	req := pt.req
	policyReq := map[string]any{
		"tool": req.Tool, "category": string(req.Category), "level": string(req.Level),
		"scope": req.Scope, "targets": req.Targets, "reversible": req.Reversible,
		"summary": req.Summary, "details": req.Details, "preview": req.Preview,
	}
	return map[string]any{
		"ticket": pt.ticket, "thread_id": pt.threadID, "turn_id": pt.turnID,
		"kind": "action", "request": policyReq,
		"expires_at": pt.expiresAt.Format(time.RFC3339),
	}
}

// Resolve 处理 approval.resolve：ticket 存在且未过期/未解决时唤醒等待者。
// 返回 (是否成功处理, 错误)。
func (b *ApprovalBroker) Resolve(ticket, decision, grant string) (bool, error) {
	b.mu.Lock()
	pt := b.pending[ticket]
	if pt == nil || pt.resolved {
		b.mu.Unlock()
		return false, errTicketInvalid
	}
	if time.Now().After(pt.expiresAt) {
		pt.resolved = true
		delete(b.pending, ticket)
		b.mu.Unlock()
		return false, errTicketExpired
	}
	pt.resolved = true
	delete(b.pending, ticket)
	allow := decision == "allow"
	g := policy.Grant(grant)
	if g == "" {
		g = policy.GrantOnce
	}
	d := policy.Decision{Allow: allow, Grant: g, DecidedBy: "human(remote)"}
	notify := b.notify
	params := map[string]any{
		"thread_id": pt.threadID, "turn_id": pt.turnID, "ticket": ticket,
		"allow": allow, "decided_by": d.DecidedBy, "grant": string(g),
	}
	pt.decision <- d
	b.mu.Unlock()

	if notify != nil {
		notify(pt.threadID, "approval.decision", params)
	}
	return true, nil
}

// cancel 取消一个 ticket（turn 取消/过期），唤醒等待者并推拒绝通知。
func (b *ApprovalBroker) cancel(ticket, reason string) bool {
	b.mu.Lock()
	pt := b.pending[ticket]
	if pt == nil || pt.resolved {
		b.mu.Unlock()
		return false
	}
	pt.resolved = true
	delete(b.pending, ticket)
	notify := b.notify
	params := map[string]any{
		"thread_id": pt.threadID, "turn_id": pt.turnID, "ticket": ticket,
		"allow": false, "decided_by": "system", "grant": "", "reason": reason,
	}
	pt.decision <- policy.Decision{Allow: false, DecidedBy: "system", Reason: reason}
	b.mu.Unlock()
	if notify != nil {
		notify(pt.threadID, "approval.decision", params)
	}
	return true
}

// ReplayForThread 重放该 thread 所有未过期未决 ticket（断线续传，同 ticket 幂等）。
func (b *ApprovalBroker) ReplayForThread(threadID string) {
	b.mu.Lock()
	now := time.Now()
	var params []map[string]any
	for _, pt := range b.pending {
		if pt.threadID != threadID || pt.resolved || now.After(pt.expiresAt) {
			continue
		}
		params = append(params, approvalRequestParams(pt))
	}
	notify := b.notify
	b.mu.Unlock()
	for _, p := range params {
		notify(threadID, "server.request/approval", p)
	}
}

// PendingCount 返回未决 ticket 数（status / 测试）。
func (b *ApprovalBroker) PendingCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.pending)
}

var (
	errTicketInvalid = &approvalError{"ticket invalid or already used"}
	errTicketExpired = &approvalError{"ticket expired"}
)

type approvalError struct{ msg string }

func (e *approvalError) Error() string { return e.msg }
