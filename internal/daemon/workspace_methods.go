package daemon

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/zouyilin0911/agent-harness/internal/engine"
	"github.com/zouyilin0911/agent-harness/internal/protocol"
	"github.com/zouyilin0911/agent-harness/internal/tools"
)

// workspaceAdd 注册一个新工作区。路径必须存在、是目录，且落在 workDir 允许范围内
// （经 tools.Scopes 解析，防目录穿越）。与 CLI 的目录白名单口径一致。
func (s *Server) workspaceAdd(req *protocol.Request) protocol.Response {
	var p struct {
		Path     string `json:"path"`
		Label    string `json:"label"`
		Writable bool   `json:"writable"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil || strings.TrimSpace(p.Path) == "" {
		return protocol.NewError(req.ID, protocol.CodeInvalidRequest, "workspace.add: path required", nil)
	}
	workDir := s.cfg.WorkDir
	if strings.TrimSpace(workDir) == "" {
		workDir = "."
	}
	scopes, err := tools.NewScopes(workDir)
	if err != nil {
		return protocol.NewError(req.ID, protocol.CodeInternal, "workspace.add: bad work dir: "+err.Error(), nil)
	}
	full, _, err := scopes.Resolve(p.Path)
	if err != nil {
		return protocol.NewError(req.ID, protocol.CodeInvalidRequest, "workspace.add: "+err.Error(), nil)
	}
	info, err := os.Stat(full)
	if err != nil || !info.IsDir() {
		return protocol.NewError(req.ID, protocol.CodeInvalidRequest,
			fmt.Sprintf("workspace.add: not a directory: %s", p.Path), nil)
	}

	id, err := workspaceID()
	if err != nil {
		return protocol.NewError(req.ID, protocol.CodeInternal, "workspace.add: "+err.Error(), nil)
	}
	label := strings.TrimSpace(p.Label)
	if label == "" {
		label = filepath.Base(full)
	}
	ws := engine.Workspace{
		ID: id, Path: filepath.ToSlash(full), Label: label,
		Primary: false, Writable: p.Writable,
	}
	s.mu.Lock()
	// 同路径已注册则幂等返回已有项。
	for _, existing := range s.workspaces {
		if samePath(existing.Path, ws.Path) {
			s.mu.Unlock()
			return protocol.NewResult(req.ID, existing)
		}
	}
	s.workspaces = append(s.workspaces, ws)
	s.mu.Unlock()
	return protocol.NewResult(req.ID, ws)
}

// workspacePin 切换工作区置顶状态（只影响展示顺序，不改变 primary）。
func (s *Server) workspacePin(req *protocol.Request) protocol.Response {
	var p struct {
		ID     string `json:"id"`
		Pinned bool   `json:"pinned"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil || p.ID == "" {
		return protocol.NewError(req.ID, protocol.CodeInvalidRequest, "workspace.pin: id required", nil)
	}
	s.mu.Lock()
	found := false
	for i := range s.workspaces {
		if s.workspaces[i].ID == p.ID {
			s.workspaces[i].Pinned = p.Pinned
			found = true
			break
		}
	}
	out := append([]engine.Workspace(nil), s.workspaces...)
	s.mu.Unlock()
	if !found {
		return protocol.NewError(req.ID, protocol.CodeInvalidRequest, "workspace.pin: workspace not found", nil)
	}
	return protocol.NewResult(req.ID, out)
}

// workspaceID 生成短随机 id（与 SessionStore.nextID 风格一致）。
func workspaceID() (string, error) {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "ws_" + hex.EncodeToString(b), nil
}

// samePath 比较两个工作区路径是否指向同一位置（统一 Clean + ToSlash）。
func samePath(a, b string) bool {
	return filepath.ToSlash(filepath.Clean(a)) == filepath.ToSlash(filepath.Clean(b))
}
