package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"

	"github.com/zouyilin0911/agent-harness/internal/protocol"
)

// turnEdit 实现「修改当前轮指令并重新执行」：先中断指定 turn，等它真正结束，
// 再用新 input 启动一个替代 turn（幂等键含旧 turn_id 与新指令指纹）。
// 旧轮在历史中保留 cancelled 记录，不改写已发出的事件，便于审计与断线回放。
func (s *Server) turnEdit(req *protocol.Request) protocol.Response {
	var p struct {
		ThreadID string `json:"thread_id"`
		TurnID   string `json:"turn_id"`
		Input    string `json:"input"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil {
		return protocol.NewError(req.ID, protocol.CodeInvalidRequest, "bad turn.edit params", nil)
	}
	if strings.TrimSpace(p.Input) == "" {
		return protocol.NewError(req.ID, protocol.CodeInvalidRequest, "empty input", nil)
	}
	if s.store.GetThread(p.ThreadID) == nil {
		return protocol.NewError(req.ID, protocol.CodeThreadNotFound, "thread not found", nil)
	}
	if p.TurnID == "" {
		return protocol.NewError(req.ID, protocol.CodeInvalidRequest, "empty turn_id", nil)
	}
	s.mu.Lock()
	owner, belongs := s.turnOwner[p.TurnID]
	cancel, ok := s.turnCancels[p.TurnID]
	done := s.turnDone[p.TurnID]
	s.mu.Unlock()
	if belongs && owner != p.ThreadID {
		return protocol.NewError(req.ID, protocol.CodeInvalidRequest, "turn does not belong to thread", nil)
	}
	if ok {
		cancel()
	}
	if done != nil {
		// 等旧 turn 的最后一条通知（thread.state / turn.completed）发出，
		// 避免同 thread 两个 turn 并发写时间线与状态。
		select {
		case <-done:
		case <-time.After(3 * time.Second):
		}
	}

	sum := sha256.Sum256([]byte(p.Input))
	params, err := json.Marshal(turnStartParams{
		ThreadID:        p.ThreadID,
		Input:           p.Input,
		ClientMessageID: "edit:" + p.TurnID + ":" + hex.EncodeToString(sum[:6]),
	})
	if err != nil {
		return protocol.NewError(req.ID, protocol.CodeInternal, err.Error(), nil)
	}
	startResp := s.turnStart(&protocol.Request{ID: req.ID, Method: protocol.MethodTurnStart, Params: params})
	if startResp.Error != nil {
		return startResp
	}
	var result struct {
		TurnID    string `json:"turn_id"`
		Duplicate bool   `json:"duplicate"`
	}
	_ = json.Unmarshal(startResp.Result, &result)
	return protocol.NewResult(req.ID, map[string]any{
		"turn_id":          result.TurnID,
		"replaced_turn_id": p.TurnID,
		"accepted":         true,
		"duplicate":        result.Duplicate,
	})
}
