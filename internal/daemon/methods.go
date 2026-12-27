package daemon

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/zouyilin0911/agent-harness/internal/config"
	"github.com/zouyilin0911/agent-harness/internal/engine"
	"github.com/zouyilin0911/agent-harness/internal/insight"
	"github.com/zouyilin0911/agent-harness/internal/protocol"
	"github.com/zouyilin0911/agent-harness/internal/schema"
)

// methods.go 实现 M2 会话闭环方法：thread.create/list/pin、workspace.list、
// event.subscribe/history、turn.start。只读数据页（config.get）顺带接上，
// 因为前端 initSession 一定会调用它；失败前端会降级，但接上后可验证多模型配置。

type threadCreateParams struct {
	Workspaces  []engine.Workspace `json:"workspaces"`
	WorkspaceID string             `json:"workspace_id"`
	Model       string             `json:"model"`
	Reasoning   string             `json:"reasoning"`
	Permission  string             `json:"permission"`
}

func (s *Server) threadCreate(req *protocol.Request) protocol.Response {
	var p threadCreateParams
	if err := json.Unmarshal(req.Params, &p); err != nil {
		return protocol.NewError(req.ID, protocol.CodeInvalidRequest, "bad thread.create params: "+err.Error(), nil)
	}
	th, err := s.store.CreateThread(p.WorkspaceID, p.Model, p.Reasoning, p.Permission, p.Workspaces)
	if err != nil {
		return protocol.NewError(req.ID, protocol.CodeInternal, err.Error(), nil)
	}
	return protocol.NewResult(req.ID, th)
}

func (s *Server) threadPin(req *protocol.Request) protocol.Response {
	var p struct {
		ThreadID string `json:"thread_id"`
		Pinned   bool   `json:"pinned"`
	}
	_ = json.Unmarshal(req.Params, &p)
	if !s.store.PinThread(p.ThreadID, p.Pinned) {
		return protocol.NewError(req.ID, protocol.CodeThreadNotFound, "thread not found", nil)
	}
	return protocol.NewResult(req.ID, s.store.ListThreads())
}

func (s *Server) workspaceList(req *protocol.Request) protocol.Response {
	// M5：返回全局工作区注册表（含 workspace.add 新增的）。
	s.mu.Lock()
	ws := append([]engine.Workspace(nil), s.workspaces...)
	s.mu.Unlock()
	return protocol.NewResult(req.ID, ws)
}

func (s *Server) configGet(req *protocol.Request) protocol.Response {
	// M4：优先返回 harnessd 注入的真实脱敏配置视图（含 config.set 叠加），
	// 旧构造方式回退到默认配置。
	if s.configStore != nil && s.configStore.view != nil {
		return protocol.NewResult(req.ID, s.configStore.snapshot())
	}
	if s.insight.configView != nil {
		return protocol.NewResult(req.ID, *s.insight.configView)
	}
	v := insight.ConfigSnapshot(config.Default())
	return protocol.NewResult(req.ID, v)
}

// configSet 应用白名单补丁：校验通过才原子写盘 + 更新内存视图，返回更新后的脱敏视图。
// 凭据 / base_url / 路径 / 策略规则不在白名单里，无法经此路径写入（协议 §5.5 D8）。
func (s *Server) configSet(req *protocol.Request) protocol.Response {
	if s.configStore == nil {
		return protocol.NewError(req.ID, protocol.CodeInternal, "config store unavailable", nil)
	}
	var patch configPatch
	if err := json.Unmarshal(req.Params, &patch); err != nil {
		return protocol.NewError(req.ID, protocol.CodeInvalidRequest, "bad config.set params", nil)
	}
	view, err := s.configStore.update(patch)
	if err != nil {
		return protocol.NewError(req.ID, protocol.CodeInvalidRequest, err.Error(), nil)
	}
	return protocol.NewResult(req.ID, *view)
}

func (s *Server) eventSubscribe(leaseID string, req *protocol.Request) protocol.Response {
	var p struct {
		ThreadID    string `json:"thread_id"`
		AfterCursor int64  `json:"after_cursor"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil {
		return protocol.NewError(req.ID, protocol.CodeInvalidRequest, "bad event.subscribe params", nil)
	}
	if s.store.GetThread(p.ThreadID) == nil {
		return protocol.NewError(req.ID, protocol.CodeThreadNotFound, "thread not found", nil)
	}

	// 注册订阅：该连接的通知按 thread_id 路由。
	s.mu.Lock()
	if s.subs == nil {
		s.subs = make(map[string]map[string]Conn)
	}
	if s.subs[p.ThreadID] == nil {
		s.subs[p.ThreadID] = make(map[string]Conn)
	}
	if c, ok := s.connOf[leaseID]; ok {
		s.subs[p.ThreadID][leaseID] = c
	}
	s.mu.Unlock()

	// 回放 cursor 之后的历史 item（断线续传的数据部分）。
	items := s.store.ItemsAfter(p.ThreadID, p.AfterCursor, 0)
	for _, it := range items {
		s.notifyThread(p.ThreadID, "item/completed", map[string]any{
			"thread_id": p.ThreadID, "turn_id": it.TurnID, "item": it,
		})
	}
	// M3：重放该 thread 未过期未决的反向请求（同 ticket 幂等，前端按 ticket 去重）。
	s.broker.ReplayForThread(p.ThreadID)
	return protocol.NewResult(req.ID, map[string]any{
		"thread_id": p.ThreadID,
		"cursor":    s.store.Cursor(p.ThreadID),
		"replayed":  len(items),
	})
}

func (s *Server) eventHistory(req *protocol.Request) protocol.Response {
	var p struct {
		ThreadID    string `json:"thread_id"`
		AfterCursor int64  `json:"after_cursor"`
		Limit       int    `json:"limit"`
	}
	_ = json.Unmarshal(req.Params, &p)
	items := s.store.ItemsAfter(p.ThreadID, p.AfterCursor, p.Limit)
	return protocol.NewResult(req.ID, items)
}

type turnStartParams struct {
	ThreadID        string `json:"thread_id"`
	Input           string `json:"input"`
	ClientMessageID string `json:"client_message_id"`
	Model           string `json:"model"`
	Reasoning       string `json:"reasoning"`
	Permission      string `json:"permission"`
}

func (s *Server) turnStart(req *protocol.Request) protocol.Response {
	if s.runner == nil {
		return protocol.NewError(req.ID, protocol.CodeInternal, "execution runner not configured", nil)
	}
	var p turnStartParams
	if err := json.Unmarshal(req.Params, &p); err != nil {
		return protocol.NewError(req.ID, protocol.CodeInvalidRequest, "bad turn.start params", nil)
	}
	if s.store.GetThread(p.ThreadID) == nil {
		return protocol.NewError(req.ID, protocol.CodeThreadNotFound, "thread not found", nil)
	}
	if strings.TrimSpace(p.Input) == "" {
		return protocol.NewError(req.ID, protocol.CodeInvalidRequest, "empty input", nil)
	}

	turnID, fresh := s.store.ResolveTurn(p.ThreadID, p.ClientMessageID)
	if !fresh {
		// 幂等：同 client_message_id 直接返回同一 turn_id，不重复执行。
		return protocol.NewResult(req.ID, map[string]any{"turn_id": turnID, "duplicate": true})
	}

	// 用户消息先入时间线（供 history/重连回放），并立即推给订阅者；
	// 否则发送者本人要等刷新（event.subscribe 回放）才看得到自己刚发的消息。
	userItem := s.store.AppendItem(p.ThreadID, turnID, "user_message", "completed", map[string]any{"text": p.Input})
	s.notifyThread(p.ThreadID, "item/completed", map[string]any{
		"thread_id": p.ThreadID, "turn_id": turnID, "item": userItem,
	})

	s.BeginTurn()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	// M5：注册 cancel，供 turn.cancel 主动中断（P2-3 债）。
	s.mu.Lock()
	s.turnCancels[turnID] = cancel
	s.turnDone[turnID] = done
	s.turnOwner[turnID] = p.ThreadID
	s.mu.Unlock()
	go func() {
		// 最先注册、最后执行：等 thread.state / turn.completed 全部推完再放行 turn.edit，
		// 避免旧轮收尾把新轮的 running 状态覆盖成 cancelled。
		defer close(done)
		defer cancel()
		defer s.EndTurn()
		defer func() {
			s.mu.Lock()
			delete(s.turnCancels, turnID)
			delete(s.turnDone, turnID)
			delete(s.turnOwner, turnID)
			s.mu.Unlock()
		}()
		// 通知推发送进 goroutine：保证 turn.start 的 accepted 响应先于通知到达，
		// 避免与响应写入竞争（前端按 id 匹配响应，但先响应后通知更稳健）。
		s.store.SetThreadState(p.ThreadID, "running")
		s.notifyThread(p.ThreadID, "thread.state", map[string]any{"thread_id": p.ThreadID, "state": "running"})
		s.notifyThread(p.ThreadID, "turn.started", map[string]any{
			"thread_id": p.ThreadID, "turn_id": turnID,
			"model": p.Model, "reasoning": p.Reasoning,
			"context_used_tokens": 0, "context_limit": 120000,
		})
		runReq := engine.RunRequest{
			ThreadID: p.ThreadID, TurnID: turnID, Input: p.Input,
			Model: p.Model, Reasoning: p.Reasoning,
		}
		emit := func(threadID, turnID string, ev schema.Event) {
			s.store.EmitItem(threadID, turnID, ev, func(method string, params any) {
				s.notifyThread(threadID, method, params)
			})
		}
		result, err := s.runner.Run(ctx, runReq, emit)
		s.store.CompleteTurnItems(p.ThreadID, turnID, func(method string, params any) {
			s.notifyThread(p.ThreadID, method, params)
		})
		state := "completed"
		if err != nil || result.Err != "" {
			state = "failed"
		}
		if result.Canceled {
			state = "cancelled"
		}
		s.store.SetThreadState(p.ThreadID, state)
		s.notifyThread(p.ThreadID, "thread.state", map[string]any{"thread_id": p.ThreadID, "state": state})
		s.notifyThread(p.ThreadID, "turn.completed", map[string]any{
			"thread_id": p.ThreadID, "turn_id": turnID,
			"usage": result.Usage, "finish_reason": state,
			"finished_at": time.Now().Format(time.RFC3339),
		})
	}()

	// 立即回执：turn.start 只表示 accepted，结果全部走通知（协议 §5.1）。
	return protocol.NewResult(req.ID, map[string]any{"turn_id": turnID, "accepted": true})
}

// turnCancel 主动中断一个运行中的 turn。取消后 turn 的 goroutine 会走 ctx 取消路径，
// 经 RealRunner 设置 result.Canceled，最终推 turn.completed(finish_reason=cancelled)。
// 这里只负责触发 cancel，不重复推完成通知——由 turn 自身的收尾路径统一发。
func (s *Server) turnCancel(req *protocol.Request) protocol.Response {
	var p struct {
		ThreadID string `json:"thread_id"`
		TurnID   string `json:"turn_id"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil {
		return protocol.NewError(req.ID, protocol.CodeInvalidRequest, "bad turn.cancel params", nil)
	}
	s.mu.Lock()
	owner, belongs := s.turnOwner[p.TurnID]
	cancel, ok := s.turnCancels[p.TurnID]
	s.mu.Unlock()
	if belongs && owner != p.ThreadID {
		return protocol.NewError(req.ID, protocol.CodeInvalidRequest, "turn does not belong to thread", nil)
	}
	if !ok {
		// turn 已结束或不存在：幂等返回，不报错（前端可能重复点中断）。
		return protocol.NewResult(req.ID, map[string]any{"turn_id": p.TurnID, "cancelled": false})
	}
	cancel()
	return protocol.NewResult(req.ID, map[string]any{"turn_id": p.TurnID, "cancelled": true})
}

// turnSteer 向运行中的 turn 追加用户指令（turn.steer）：不中断当前轮，
// 指令写进该 turn 的消息流（loop 下一步会读到），同时作为 user_message 进时间线。
func (s *Server) turnSteer(req *protocol.Request) protocol.Response {
	var p struct {
		ThreadID    string `json:"thread_id"`
		TurnID      string `json:"turn_id"`
		Instruction string `json:"instruction"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil {
		return protocol.NewError(req.ID, protocol.CodeInvalidRequest, "bad turn.steer params", nil)
	}
	if strings.TrimSpace(p.Instruction) == "" {
		return protocol.NewError(req.ID, protocol.CodeInvalidRequest, "empty instruction", nil)
	}
	s.mu.Lock()
	_, running := s.turnCancels[p.TurnID]
	s.mu.Unlock()
	if !running {
		return protocol.NewError(req.ID, protocol.CodeInvalidRequest, "turn not running", nil)
	}
	steerer, ok := s.runner.(engine.Steerer)
	if !ok {
		return protocol.NewError(req.ID, protocol.CodeInternal, "runner does not support steer", nil)
	}
	if err := steerer.Steer(p.TurnID, p.Instruction); err != nil {
		return protocol.NewError(req.ID, protocol.CodeInternal, err.Error(), nil)
	}
	// 时间线上把追加的指令按用户消息展示（刷新后由 event.history 回放）。
	item := s.store.AppendItem(p.ThreadID, p.TurnID, "user_message", "completed", map[string]any{"text": p.Instruction})
	s.notifyThread(p.ThreadID, "item/completed", map[string]any{
		"thread_id": p.ThreadID, "turn_id": p.TurnID, "item": item,
	})
	return protocol.NewResult(req.ID, map[string]any{"turn_id": p.TurnID, "steered": true})
}

func (s *Server) approvalResolve(req *protocol.Request) protocol.Response {
	var p struct {
		Ticket   string `json:"ticket"`
		Decision string `json:"decision"`
		Grant    string `json:"grant"`
		Writable bool   `json:"writable"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil {
		return protocol.NewError(req.ID, protocol.CodeInvalidRequest, "bad approval.resolve params", nil)
	}
	ok, err := s.broker.Resolve(p.Ticket, p.Decision, p.Grant)
	if err != nil || !ok {
		code := protocol.CodeTicketInvalid
		msg := "ticket invalid or already used"
		if err != nil && err.Error() == "ticket expired" {
			code = protocol.CodeTicketInvalid
			msg = "ticket expired"
		}
		return protocol.NewError(req.ID, code, msg, nil)
	}
	return protocol.NewResult(req.ID, map[string]any{"ok": true})
}
