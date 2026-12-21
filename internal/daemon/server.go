// Package daemon 实现 harnessd 的服务壳：租约、空闲退出、连接处理与方法分发。
// 传输无关——通过 Conn 接口收发 JSONL 帧，WS / TCP / stdio 由外层适配。
package daemon

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"time"

	"github.com/zouyilin0911/agent-harness/internal/engine"
	"github.com/zouyilin0911/agent-harness/internal/insight"
	"github.com/zouyilin0911/agent-harness/internal/policy"
	"github.com/zouyilin0911/agent-harness/internal/protocol"
)

// Server 是 daemon 服务实例：一个进程一个 Server，持有全部会话与租约状态。
type Server struct {
	cfg         Config
	caps        protocol.CapabilitySet
	leases      *LeaseManager
	idle        *IdleWatcher
	runner      engine.Runner
	store       *engine.SessionStore
	broker      *ApprovalBroker
	insight     insightSource // M4: 数据页只读聚合的事实源（calls.jsonl + config）
	configStore *configStore  // config.set 的可写配置（白名单补丁 + 原子写盘）

	mu          sync.Mutex
	conns       int
	activeTurns int
	initialized bool
	onClose     func()

	// subs: threadID → 订阅该 thread 的连接集合（通知扇出用）。
	subs map[string]map[string]Conn // threadID → connID → Conn
	// connOf: connID → Conn（连接关闭时从所有 subs 移除）。
	connOf map[string]Conn

	// turnCancels: turnID → cancel（M5 turn.cancel）。turn 结束或取消时清理。
	turnCancels map[string]context.CancelFunc
	// workspaces: 全局工作区注册表（M5 workspace.add/pin），受 s.mu 保护。
	workspaces []engine.Workspace
}

// Config 是 daemon 行为配置（与 cmd/harnessd 的 flag 对齐）。
type Config struct {
	IdleTimeout time.Duration
	LeaseTTL    time.Duration
	ServerName  string
	Version     string
	// M4 数据页事实源：calls.jsonl 所在 data-dir 与沙箱后端名。
	DataDir string
	Backend string
	// ConfigView 是预生成的脱敏配置视图（由 harnessd 用 insight.ConfigSnapshot 注入）；
	// nil 时 config.get 回退到默认配置，保证旧构造方式仍可工作。
	ConfigView *insight.ConfigView
	// WorkDir 是 agent 工作目录（harnessd -dir），file.tree 据此解析相对路径。
	WorkDir string
}

// insightSource 是 M4 数据页的只读事实源投影。
type insightSource struct {
	callsPath  string
	backend    string
	dataDir    string
	configView *insight.ConfigView
}

// NewServer 构造服务实例。onClose 在空闲超时触发，外层据此关闭监听并退出。
func NewServer(cfg Config, caps protocol.CapabilitySet, onClose func()) *Server {
	if cfg.ServerName == "" {
		cfg.ServerName = "harnessd"
	}
	src := insightSource{
		callsPath:  filepath.Join(cfg.DataDir, "logs", "calls.jsonl"),
		backend:    cfg.Backend,
		dataDir:    cfg.DataDir,
		configView: cfg.ConfigView,
	}
	s := &Server{
		cfg: cfg, caps: caps, onClose: onClose,
		store:       engine.NewSessionStore(),
		subs:        make(map[string]map[string]Conn),
		connOf:      make(map[string]Conn),
		turnCancels: make(map[string]context.CancelFunc),
		workspaces:  []engine.Workspace{{ID: "ws_main", Path: ".", Label: "workspace", Primary: true, Writable: true}},
		insight:     src,
		configStore: newConfigStore(cfg.DataDir, cfg.ConfigView),
	}
	// 启动时叠加已持久化的 config.set 补丁（重启后设置仍生效）。
	// data-dir 为空或 patch 损坏时静默降级到默认视图，不阻塞 daemon 启动。
	_ = s.configStore.load()
	// M3：审批代理用 notifyThread 推反向请求；引擎通过 broker.Authorizer 注入 ctx。
	s.broker = NewApprovalBroker(0, s.notifyThread)
	s.leases = NewLeaseManager(cfg.LeaseTTL)
	s.idle = NewIdleWatcher(cfg.IdleTimeout, func() {
		if s.onClose != nil {
			s.onClose()
		}
	})
	return s
}

// SetRunner 注入执行内核（M2 调用）。
func (s *Server) SetRunner(r engine.Runner) { s.runner = r }

// SetInsightSource 注入 M4 数据页的事实源（calls.jsonl 路径、沙箱后端、脱敏配置视图）。
// 在配置加载完成后调用；未注入时数据页返回空聚合 / 默认配置，不报错。
func (s *Server) SetInsightSource(dataDir, backend string, view *insight.ConfigView) {
	callsPath := ""
	if dataDir != "" {
		callsPath = filepath.Join(dataDir, "logs", "calls.jsonl")
	}
	s.insight = insightSource{
		callsPath: callsPath, backend: backend, dataDir: dataDir, configView: view,
	}
	// 重建 configStore 指向新视图并重新叠加补丁（SetInsightSource 在 NewServer 之后调用）。
	s.configStore = newConfigStore(dataDir, view)
	_ = s.configStore.load()
}

// Store 返回会话仓库（供 M4 / tests 注入初始数据）。
func (s *Server) Store() *engine.SessionStore { return s.store }

// ApprovalAuthorizer 返回远程审批桥的授权器工厂，供 RealRunner 注入 ctx（M3）。
func (s *Server) ApprovalAuthorizer() engine.AuthorizerFactory {
	return func(threadID, turnID string) policy.Authorizer {
		return s.broker.Authorizer(threadID, turnID)
	}
}

// HandleConn 处理一个连接：逐帧读取、分发、回写。leaseID 通常等于 connID。
func (s *Server) HandleConn(leaseID string, c Conn) error {
	s.mu.Lock()
	s.conns++
	s.connOf[leaseID] = c
	s.mu.Unlock()
	s.leases.Grant(leaseID)
	s.wake()

	defer func() {
		s.mu.Lock()
		delete(s.connOf, leaseID)
		for tid, set := range s.subs {
			delete(set, leaseID)
			if len(set) == 0 {
				delete(s.subs, tid)
			}
		}
		s.mu.Unlock()
		s.leases.Revoke(leaseID)
		s.mu.Lock()
		s.conns--
		s.mu.Unlock()
		s.evaluateIdle()
	}()

	for {
		frame, err := c.ReadFrame()
		if err != nil {
			return err
		}
		resp := s.dispatch(leaseID, frame)
		if resp != nil {
			if werr := c.WriteResponse(*resp); werr != nil {
				return werr
			}
		}
	}
}

// dispatch 处理一帧，返回响应（通知无响应）。
func (s *Server) dispatch(leaseID string, frame protocol.Frame) *protocol.Response {
	switch frame.Kind {
	case protocol.KindRequest:
		resp := s.handleRequest(leaseID, frame.Request)
		return &resp
	case protocol.KindResponse:
		return nil // M3 approval.resolve
	case protocol.KindNotification:
		if frame.Notification.Method == "heartbeat" {
			s.leases.Grant(leaseID)
			s.wake()
		}
		return nil
	default:
		r := protocol.NewError(nil, protocol.CodeInvalidRequest, "unknown frame", nil)
		return &r
	}
}

func (s *Server) handleRequest(leaseID string, req *protocol.Request) protocol.Response {
	s.mu.Lock()
	initialized := s.initialized
	s.mu.Unlock()
	if !initialized && req.Method != protocol.MethodInitialize {
		return protocol.NewError(req.ID, protocol.CodeNotInitialized, protocol.ErrNotInit.Error(), nil)
	}

	switch req.Method {
	case protocol.MethodInitialize:
		p := protocol.ParseInitializeParams(req.Params)
		if p.ProtocolVersion != protocol.Version {
			return protocol.NewError(req.ID, protocol.CodeVersionMismatch,
				fmt.Sprintf("%v: want %d got %d", protocol.ErrVersion, protocol.Version, p.ProtocolVersion), nil)
		}
		s.mu.Lock()
		s.initialized = true
		s.mu.Unlock()
		return protocol.NewResult(req.ID, protocol.InitializeResult{
			ProtocolVersion: protocol.Version,
			ServerInfo:      protocol.ServerInfo{Name: s.cfg.ServerName, Version: s.cfg.Version},
			Capabilities:    s.caps.ToMap(),
		})

	case protocol.MethodCapabilities:
		return protocol.NewResult(req.ID, s.caps.ToMap())

	case "heartbeat":
		s.leases.Grant(leaseID)
		s.wake()
		return protocol.NewResult(req.ID, map[string]any{"ok": true})

	case protocol.MethodThreadCreate:
		return s.threadCreate(req)
	case protocol.MethodThreadList:
		return protocol.NewResult(req.ID, s.store.ListThreads())
	case protocol.MethodThreadPin:
		return s.threadPin(req)
	case protocol.MethodWorkspaceList:
		return s.workspaceList(req)
	case "workspace.add":
		return s.workspaceAdd(req)
	case "workspace.pin":
		return s.workspacePin(req)
	case protocol.MethodBackgroundList:
		return protocol.NewResult(req.ID, []any{})
	case protocol.MethodFileTree:
		return s.fileTree(req)
	case "scope/grant.list":
		return protocol.NewResult(req.ID, []any{})
	case "skill.list":
		return protocol.NewResult(req.ID, []any{})
	case protocol.MethodConfigGet:
		return s.configGet(req)
	case protocol.MethodConfigSet:
		return s.configSet(req)
	case protocol.MethodEventSubscribe:
		return s.eventSubscribe(leaseID, req)
	case protocol.MethodEventHistory:
		return s.eventHistory(req)
	case protocol.MethodUsageSummary:
		return s.usageSummary(req)
	case protocol.MethodMonitorSnapshot:
		return s.monitorSnapshot(req)
	case protocol.MethodAuditList:
		return s.auditList(req)
	case protocol.MethodTurnStart:
		return s.turnStart(req)
	case protocol.MethodTurnCancel:
		return s.turnCancel(req)
	case protocol.MethodTurnSteer:
		return s.turnSteer(req)
	case protocol.MethodApprovalResolve:
		return s.approvalResolve(req)

	default:
		return protocol.NewError(req.ID, protocol.CodeMethodNotFound,
			fmt.Sprintf("%v: %s", protocol.ErrMethod, req.Method), nil)
	}
}

func (s *Server) wake() { s.idle.Wake() }

func (s *Server) ObserveIdle() { s.evaluateIdle() }

func (s *Server) evaluateIdle() {
	s.mu.Lock()
	conns, turns := s.conns, s.activeTurns
	s.mu.Unlock()
	if conns == 0 && turns == 0 && s.leases.Active() == 0 {
		s.idle.Sleep()
	} else {
		s.idle.Wake()
	}
}

func (s *Server) LeaseCount() int { return s.leases.Active() }

func (s *Server) BeginTurn() {
	s.mu.Lock()
	s.activeTurns++
	s.mu.Unlock()
	s.wake()
}

func (s *Server) EndTurn() {
	s.mu.Lock()
	if s.activeTurns > 0 {
		s.activeTurns--
	}
	s.mu.Unlock()
	s.evaluateIdle()
}

// notifyThread 向订阅某 thread 的所有连接推通知；无订阅者时丢弃（断线期间的事件靠 cursor 回放）。
func (s *Server) notifyThread(threadID, method string, params any) {
	n := protocol.NewNotification(method, params)
	s.mu.Lock()
	conns := make([]Conn, 0, len(s.subs[threadID]))
	for _, c := range s.subs[threadID] {
		conns = append(conns, c)
	}
	s.mu.Unlock()
	for _, c := range conns {
		_ = c.WriteNotification(n)
	}
}
