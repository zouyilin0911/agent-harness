package engine

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/zouyilin0911/agent-harness/internal/schema"
)

// Thread 是会话状态机，对齐 protocol-v1 §5.1 的 Thread 对象（骨架只保留必要字段）。
type Thread struct {
	ID          string      `json:"id"`
	Title       string      `json:"title"`
	WorkspaceID string      `json:"workspace_id"`
	Model       string      `json:"model,omitempty"`
	Reasoning   string      `json:"reasoning,omitempty"`
	Permission  string      `json:"permission,omitempty"`
	Pinned      bool        `json:"pinned"`
	State       string      `json:"state"` // idle|running|completed|failed|cancelled
	CreatedAt   time.Time   `json:"created_at"`
	UpdatedAt   time.Time   `json:"updated_at"`
	Workspaces  []Workspace `json:"workspaces,omitempty"`
}

// Workspace 对齐 protocol-v1 §5.2。
type Workspace struct {
	ID       string `json:"id"`
	Path     string `json:"path"`
	Label    string `json:"label"`
	Primary  bool   `json:"primary"`
	Writable bool   `json:"writable"`
	Pinned   bool   `json:"pinned"`
}

// Item 是时间线条目，对齐 protocol-v1 §5.1 Item。
// cursor 在 thread 内单调递增，是断线续传的唯一游标。
type Item struct {
	ID       string         `json:"id"`
	Cursor   int64          `json:"cursor"`
	ThreadID string         `json:"thread_id"`
	TurnID   string         `json:"turn_id,omitempty"`
	Type     string         `json:"type"`   // user_message|assistant_message|tool_call|...|final
	Status   string         `json:"status"` // in_progress|completed
	Payload  map[string]any `json:"payload,omitempty"`
}

// SessionStore 是 daemon 持有的会话堆状态：threads + 每 thread 的 items + 单调 cursor。
// 线程安全；一个 daemon 一个实例。
type SessionStore struct {
	mu      sync.RWMutex
	threads map[string]*Thread
	items   map[string][]Item // threadID → 按 cursor 升序
	cursors map[string]int64  // threadID → 当前最大 cursor
	turns   map[string]string // client_message_id → turnID（幂等）
	// streamedTurns: 收到过 KindLLMDelta 的 turnID。用于流式场景下跳过 KindLLMResponse
	// 的整段 content 追加，避免"逐字显示后又整体重复一遍"。
	streamedTurns map[string]bool
	seq           uint64
}

// NewSessionStore 创建空会话仓库。
func NewSessionStore() *SessionStore {
	return &SessionStore{
		threads:       make(map[string]*Thread),
		items:         make(map[string][]Item),
		cursors:       make(map[string]int64),
		turns:         make(map[string]string),
		streamedTurns: make(map[string]bool),
	}
}

func (s *SessionStore) nextID(prefix string) string {
	s.seq++
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return fmt.Sprintf("%s_%d%s", prefix, s.seq, hex.EncodeToString(b)[:6])
}

// CreateThread 创建会话。workspaces 为空时给一个默认工作区。
func (s *SessionStore) CreateThread(wsID, model, reasoning, permission string, workspaces []Workspace) (*Thread, error) {
	if wsID == "" {
		wsID = "ws_main"
	}
	if len(workspaces) == 0 {
		workspaces = []Workspace{{ID: wsID, Path: ".", Label: "workspace", Primary: true, Writable: true}}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	t := &Thread{
		ID: s.nextID("th"), Title: "新会话", WorkspaceID: wsID,
		Model: model, Reasoning: reasoning, Permission: permission,
		State: "idle", CreatedAt: now, UpdatedAt: now, Workspaces: workspaces,
	}
	s.threads[t.ID] = t
	copyT := *t
	return &copyT, nil
}

// ListThreads 返回全部会话，置顶优先（稳定排序），其余按创建顺序。
func (s *SessionStore) ListThreads() []Thread {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Thread, 0, len(s.threads))
	for _, t := range s.threads {
		out = append(out, *t)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Pinned != out[j].Pinned {
			return out[i].Pinned
		}
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out
}

// GetThread 返回会话副本；不存在返回 nil。
func (s *SessionStore) GetThread(id string) *Thread {
	s.mu.RLock()
	defer s.mu.RUnlock()
	t := s.threads[id]
	if t == nil {
		return nil
	}
	copyT := *t
	return &copyT
}

// SetThreadState 更新会话状态。
func (s *SessionStore) SetThreadState(id, state string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t := s.threads[id]; t != nil {
		t.State = state
		t.UpdatedAt = time.Now()
	}
}

// PinThread 置顶/取消置顶。
func (s *SessionStore) PinThread(id string, pinned bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if t := s.threads[id]; t != nil {
		t.Pinned = pinned
		t.UpdatedAt = time.Now()
		return true
	}
	return false
}

// ResolveTurn 处理 turn 幂等：同一 clientMessageID 在同一 thread 内返回同一 turnID
// （不重复执行），新消息则生成 turnID 并记录。返回 (turnID, 是否新 turn)。
//
// 幂等键必须含 threadID：协议 §93 规定 client_message_id 在 thread 内唯一，
// 不同 thread 复用同一 id 是合法的；用全局 map 会静默吞掉第二个 thread 的 turn。
// 用 \x00 分隔避免 id 内容含分隔符时碰撞。
func (s *SessionStore) ResolveTurn(threadID, clientMessageID string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := threadID + "\x00" + clientMessageID
	if clientMessageID != "" {
		if existing, ok := s.turns[key]; ok {
			return existing, false
		}
	}
	turnID := s.nextID("tu")
	if clientMessageID != "" {
		s.turns[key] = turnID
	}
	if t := s.threads[threadID]; t != nil {
		t.UpdatedAt = time.Now()
	}
	return turnID, true
}

// AppendItem 追加一条 item，分配 thread 内单调递增 cursor。
func (s *SessionStore) AppendItem(threadID, turnID, itemType, status string, payload map[string]any) Item {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cursors[threadID]++
	item := Item{
		ID: s.nextID("it"), Cursor: s.cursors[threadID],
		ThreadID: threadID, TurnID: turnID, Type: itemType, Status: status,
		Payload: payload,
	}
	s.items[threadID] = append(s.items[threadID], item)
	return item
}

// UpdateItem 按 ID 更新 item（用于 delta 累积与 completed）。
func (s *SessionStore) UpdateItem(threadID string, item Item) {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := s.items[threadID]
	for i := range list {
		if list[i].ID == item.ID {
			list[i] = item
			return
		}
	}
}

// FindItem 按 ID 找 item 副本。
func (s *SessionStore) FindItem(threadID, itemID string) *Item {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, it := range s.items[threadID] {
		if it.ID == itemID {
			copyIt := it
			return &copyIt
		}
	}
	return nil
}

// Cursor 返回 thread 当前最大 cursor。
func (s *SessionStore) Cursor(threadID string) int64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cursors[threadID]
}

// ItemsAfter 返回 cursor > after 的 item（断线续传 / event.history）。
func (s *SessionStore) ItemsAfter(threadID string, after int64, limit int) []Item {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []Item
	for _, it := range s.items[threadID] {
		if it.Cursor > after {
			out = append(out, it)
			if limit > 0 && len(out) >= limit {
				break
			}
		}
	}
	return out
}

// EmitItem 把一条 schema.Event 投影为协议通知所需的数据。
// 骨架阶段：llm.response 的 delta 累积到 assistant_message item。
func (s *SessionStore) EmitItem(threadID, turnID string, ev schema.Event, notify func(method string, params any)) {
	switch ev.Kind {
	case schema.KindRunStarted:
		// 不再预先创建空 assistant item：第一个 delta 到达时才建（appendAssistantDelta），
		// 避免前端先渲染一个空框再填字。item/started 通知保留，供需要显示"已开始"的客户端。
		notify("item/started", map[string]any{
			"thread_id": threadID, "turn_id": turnID, "item_type": "assistant_message",
		})
	case schema.KindLLMDelta:
		// 真正的 token 级流式分片：逐片累积到 assistant item 并推前端。
		var data struct {
			Delta string `json:"delta"`
		}
		if json.Unmarshal(ev.Data, &data) == nil && data.Delta != "" {
			s.mu.Lock()
			s.streamedTurns[turnID] = true
			s.mu.Unlock()
			s.appendAssistantDelta(threadID, turnID, data.Delta, notify, false)
		}
	case schema.KindLLMResponse:
		// 非流式：兼容 FakeRunner 的 delta 字段与真实 loop 的 assistant.content（多步累积）。
		// 流式：delta 已逐片推过，跳过整段 content，避免重复。
		s.mu.RLock()
		streamed := s.streamedTurns[turnID]
		s.mu.RUnlock()
		if streamed {
			return
		}
		delta := extractAssistantDelta(ev)
		if delta != "" {
			s.appendAssistantDelta(threadID, turnID, delta, notify, false)
		}
	case schema.KindToolResult:
		// 真实模型常用 finish 工具返回最终答案（summary 落在 tool.result.content），
		// 且不带 assistant.content。若本轮还没有任何文本，把 finish 内容作为答案推出去，
		// 否则前端时间线的助手消息会是空的。
		var data struct {
			Tool    string `json:"tool"`
			Content string `json:"content"`
			IsError bool   `json:"is_error"`
		}
		if json.Unmarshal(ev.Data, &data) == nil && data.Tool == "finish" && !data.IsError && data.Content != "" {
			s.appendAssistantDelta(threadID, turnID, data.Content, notify, true)
		}
	case schema.KindRunFinished:
		// completed 由 turn 结束时统一推（见 server.go completeTurn）。
	}
}

// appendAssistantDelta 把一段文本累积到当前 turn 的 assistant_message 并推 item/delta。
// onlyIfEmpty=true 时，仅当该 turn 还没有任何文本才写入（用于 finish 工具兜底，避免与
// 已有的 assistant.content 重复）。
func (s *SessionStore) appendAssistantDelta(threadID, turnID, delta string, notify func(string, any), onlyIfEmpty bool) {
	s.mu.Lock()
	var target *Item
	list := s.items[threadID]
	for i := len(list) - 1; i >= 0; i-- {
		if list[i].TurnID == turnID && list[i].Type == "assistant_message" {
			target = &list[i]
			break
		}
	}
	text := ""
	if target != nil {
		text, _ = target.Payload["text"].(string)
	}
	if onlyIfEmpty && strings.TrimSpace(text) != "" {
		s.mu.Unlock()
		return
	}
	if target == nil {
		item := Item{ID: s.nextID("it"), Cursor: s.nextCursorLocked(threadID), ThreadID: threadID,
			TurnID: turnID, Type: "assistant_message", Status: "in_progress",
			Payload: map[string]any{"text": ""}}
		s.items[threadID] = append(s.items[threadID], item)
		target = &item
	}
	target.Payload["text"] = text + delta
	updated := *target
	s.mu.Unlock()
	notify("item/delta", map[string]any{
		"thread_id": threadID, "turn_id": turnID, "item_id": updated.ID, "delta": delta,
	})
}

// nextCursorLocked 内部使用：调用方必须持有 s.mu 写锁。
func (s *SessionStore) nextCursorLocked(threadID string) int64 {
	s.cursors[threadID]++
	return s.cursors[threadID]
}

// CompleteTurnItems 把某 turn 所有 in_progress item 置为 completed 并推 item/completed。
func (s *SessionStore) CompleteTurnItems(threadID, turnID string, notify func(method string, params any)) {
	s.mu.Lock()
	delete(s.streamedTurns, turnID)
	var finished []Item
	for i := range s.items[threadID] {
		it := &s.items[threadID][i]
		if it.TurnID == turnID && it.Status == "in_progress" {
			it.Status = "completed"
			finished = append(finished, *it)
		}
	}
	s.mu.Unlock()
	for _, it := range finished {
		notify("item/completed", map[string]any{
			"thread_id": threadID, "turn_id": turnID, "item": it,
		})
	}
}
