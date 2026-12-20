package daemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zouyilin0911/agent-harness/internal/config"
	"github.com/zouyilin0911/agent-harness/internal/engine"
	"github.com/zouyilin0911/agent-harness/internal/llm"
	"github.com/zouyilin0911/agent-harness/internal/protocol"
	"github.com/zouyilin0911/agent-harness/internal/schema"
)

// capturedConn 记录写出的通知，供断言。
type capturedConn struct {
	mu       sync.Mutex
	notifs   []protocol.Notification
	frameSrc *reqLines
}

func (c *capturedConn) ReadFrame() (protocol.Frame, error) {
	return c.frameSrc.readFrame()
}

func (c *capturedConn) WriteResponse(protocol.Response) error { return nil }
func (c *capturedConn) WriteNotification(n protocol.Notification) error {
	c.mu.Lock()
	c.notifs = append(c.notifs, n)
	c.mu.Unlock()
	return nil
}
func (c *capturedConn) Close() error { return nil }

func (c *capturedConn) methods() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, n := range c.notifs {
		out = append(out, n.Method)
	}
	return out
}

// 让 reqLines 支持 Frame 读取（复用 m2_test 的定义）。
func (r *reqLines) readFrame() (protocol.Frame, error) {
	line, err := r.ReadLine()
	if err != nil {
		return protocol.Frame{}, err
	}
	return protocol.Decode(line)
}

func TestM3ApprovalFlowThroughDaemon(t *testing.T) {
	caps := protocol.CapabilitySet{Threads: true, Turns: true, Events: true, Approval: true, Config: true}
	s := NewServer(Config{IdleTimeout: 0, ServerName: "harnessd", Version: "0.1"}, caps, nil)

	// 脚本：delete（触发审批）→ finish。
	script := []llm.Response{
		{Message: schema.Message{Role: schema.RoleAssistant,
			ToolCalls: []schema.ToolCall{{Name: "delete", Arguments: map[string]any{"path": "old.txt"}}}},
			Usage: schema.Usage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15}},
		{Message: schema.Message{Role: schema.RoleAssistant,
			ToolCalls: []schema.ToolCall{{Name: "finish", Arguments: map[string]any{"summary": "done"}}}},
			Usage: schema.Usage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15}},
	}
	workDir := t.TempDir()
	// delete 工具会先 Lstat，目标文件必须存在才会走到授权环节。
	if err := os.WriteFile(filepath.Join(workDir, "old.txt"), []byte("old data"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 隔离 memory/skills/mcp 目录，避免测试读写用户 home 与包目录。
	cfg := config.Default()
	cfg.Harness.MemoryDir = filepath.Join(t.TempDir(), "memory")
	cfg.Harness.SkillsDir = filepath.Join(t.TempDir(), "skills")
	cfg.Harness.MCPDir = filepath.Join(t.TempDir(), "mcp")
	dataDir := t.TempDir()
	rr, err := engine.NewRealRunner(engine.RealConfig{
		Cfg: cfg, Provider: llm.NewFakeProvider(script...),
		DataDir: dataDir, WorkDir: workDir,
		Authorizer: s.ApprovalAuthorizer(),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer rr.Close()
	s.SetRunner(rr)

	// 先握手（协议要求 initialize 在前）。
	s.handleRequest("c1", &protocol.Request{
		JSONRPC: "2.0", ID: protocol.NewID(0), Method: protocol.MethodInitialize,
		Params: json.RawMessage(`{"protocol_version":1}`),
	})

	th, _ := s.store.CreateThread("", "", "", "", nil)

	// 手动注册订阅（模拟 event.subscribe）。
	conn := &capturedConn{frameSrc: &reqLines{}}
	s.mu.Lock()
	s.connOf["c1"] = conn
	if s.subs[th.ID] == nil {
		s.subs[th.ID] = map[string]Conn{}
	}
	s.subs[th.ID]["c1"] = conn
	s.mu.Unlock()

	// 启动 turn（真实内核跑 delete → 触发远程审批 → 阻塞）。
	startResp := s.handleRequest("c1", &protocol.Request{
		JSONRPC: "2.0", ID: protocol.NewID(1), Method: protocol.MethodTurnStart,
		Params: json.RawMessage(mustJSON(map[string]any{
			"thread_id": th.ID, "input": "delete it", "client_message_id": "cm_m3",
		})),
	})
	if startResp.Error != nil {
		t.Fatalf("turn.start error: %+v", startResp.Error)
	}

	// 等 server.request/approval 到达。
	deadline := time.Now().Add(2 * time.Second)
	for !containsMethod(conn.methods(), "server.request/approval") && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !containsMethod(conn.methods(), "server.request/approval") {
		t.Fatalf("no approval request; methods=%v", conn.methods())
	}
	// 找到 ticket。
	var ticket string
	conn.mu.Lock()
	for _, n := range conn.notifs {
		if n.Method == "server.request/approval" {
			var p struct {
				Ticket string `json:"ticket"`
			}
			_ = json.Unmarshal(n.Params, &p)
			ticket = p.Ticket
		}
	}
	conn.mu.Unlock()
	if ticket == "" {
		t.Fatal("no ticket in approval request")
	}

	// 回 approval.resolve（allow）。
	resolveResp := s.handleRequest("c1", &protocol.Request{
		JSONRPC: "2.0", ID: protocol.NewID(2), Method: protocol.MethodApprovalResolve,
		Params: json.RawMessage(mustJSON(map[string]any{
			"ticket": ticket, "decision": "allow", "grant": "once",
		})),
	})
	if resolveResp.Error != nil {
		t.Fatalf("approval.resolve error: %+v", resolveResp.Error)
	}

	// 等 turn.completed。
	deadline = time.Now().Add(2 * time.Second)
	for !containsMethod(conn.methods(), "turn.completed") && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !containsMethod(conn.methods(), "turn.completed") {
		t.Fatalf("turn never completed; methods=%v", conn.methods())
	}
	methods := conn.methods()
	if !containsMethod(methods, "approval.decision") {
		t.Fatalf("no approval.decision notification; methods=%v", methods)
	}
	// P2-1：审批决策必须落 calls.jsonl 事实源，audit.list 才能看到 daemon 自己的审批。
	callsRaw, err := os.ReadFile(filepath.Join(dataDir, "logs", "calls.jsonl"))
	if err != nil {
		t.Fatalf("read calls.jsonl: %v", err)
	}
	if !strings.Contains(string(callsRaw), `"kind":"approval.decision"`) {
		t.Fatalf("calls.jsonl missing approval.decision audit record: %s", callsRaw)
	}
	// ticket 已消费，重复 resolve 应失败。
	dup := s.handleRequest("c1", &protocol.Request{
		JSONRPC: "2.0", ID: protocol.NewID(3), Method: protocol.MethodApprovalResolve,
		Params: json.RawMessage(mustJSON(map[string]any{"ticket": ticket, "decision": "allow"})),
	})
	if dup.Error == nil {
		t.Fatal("duplicate approval.resolve should fail")
	}
	_ = context.Background()
}

func containsMethod(methods []string, want string) bool {
	for _, m := range methods {
		if m == want {
			return true
		}
	}
	return false
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// 保证 strings 导入被使用（测试里做通知参数匹配）。
var _ = strings.Contains
