package protocol

import "encoding/json"

// 方法名常量（对齐 protocol-v1 §3 方法表）。骨架阶段只实现 initialize / capabilities.list，
// 其余按 M2–M5 逐步填充；常量先列全，便于 daemon 分发时对未知方法统一回 -32601。
const (
	MethodInitialize      = "initialize"
	MethodCapabilities    = "capabilities.list"
	MethodThreadCreate    = "thread.create"
	MethodThreadList      = "thread.list"
	MethodThreadPin       = "thread.pin"
	MethodTurnStart       = "turn.start"
	MethodTurnCancel      = "turn.cancel"
	MethodTurnSteer       = "turn.steer"
	MethodTurnEdit        = "turn.edit"
	MethodEventSubscribe  = "event.subscribe"
	MethodEventHistory    = "event.history"
	MethodApprovalResolve = "approval.resolve"
	MethodUsageSummary    = "usage.summary"
	MethodMonitorSnapshot = "monitor.snapshot"
	MethodAuditList       = "audit.list"
	MethodConfigGet       = "config.get"
	MethodConfigSet       = "config.set"
	MethodWorkspaceList   = "workspace.list"
	MethodWorkspaceAdd    = "workspace.add"
	MethodWorkspacePin    = "workspace.pin"
	MethodBackgroundList  = "background.list"
	MethodFileTree        = "file.tree"
	MethodFileRead        = "file.read"
	MethodFileDiff        = "file.diff"
	MethodFileAction      = "file.action"
)

// ClientInfo 是 initialize 的客户端自述。
type ClientInfo struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
}

// InitializeParams 对齐 protocol-v1 §2。
type InitializeParams struct {
	ProtocolVersion int        `json:"protocol_version"`
	ClientInfo      ClientInfo `json:"client_info,omitempty"`
}

// InitializeResult 是握手结果；capabilities 让客户端知道服务端实现了哪些能力。
type InitializeResult struct {
	ProtocolVersion int             `json:"protocol_version"`
	ServerInfo      ServerInfo      `json:"server_info"`
	Capabilities    map[string]bool `json:"capabilities"`
}

type ServerInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// CapabilitySet 是 daemon 声明的能力。骨架阶段全部为 false，M2 起按实现逐项打开。
// 客户端据此决定哪些 UI 可用，避免调用不存在的方法。
type CapabilitySet struct {
	Threads    bool `json:"threads"`
	Turns      bool `json:"turns"`
	Approval   bool `json:"approval"`
	Events     bool `json:"events"`
	Usage      bool `json:"usage"`
	Monitor    bool `json:"monitor"`
	Audit      bool `json:"audit"`
	Config     bool `json:"config"`
	Workspaces bool `json:"workspaces"`
	Files      bool `json:"files"`
	Background bool `json:"background"`
}

// ToMap 把能力集转成方法返回用的 map，false 项也保留（显式声明"未实现"）。
func (c CapabilitySet) ToMap() map[string]bool {
	return map[string]bool{
		"threads": c.Threads, "turns": c.Turns, "approval": c.Approval,
		"events": c.Events, "usage": c.Usage, "monitor": c.Monitor,
		"audit": c.Audit, "config": c.Config, "workspaces": c.Workspaces,
		"files": c.Files, "background": c.Background,
	}
}

// ParseInitializeParams 从 RawMessage 解析握手参数，缺失字段给默认值。
func ParseInitializeParams(raw json.RawMessage) InitializeParams {
	var p InitializeParams
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &p)
	}
	return p
}
