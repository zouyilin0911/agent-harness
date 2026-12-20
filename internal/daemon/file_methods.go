package daemon

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/zouyilin0911/agent-harness/internal/protocol"
	"github.com/zouyilin0911/agent-harness/internal/tools"
)

// fileEntry 对齐前端 types.ts 的 FileEntry（M5 只填 name/path/kind/size/mode，
// status/additions/deletions 是 git diff 语义，file.diff 实现后再填）。
type fileEntry struct {
	Name        string `json:"name"`
	Path        string `json:"path"`
	Kind        string `json:"kind"` // "dir" | "file"
	Size        int64  `json:"size,omitempty"`
	Mode        string `json:"mode,omitempty"`
	WorkspaceID string `json:"workspace_id,omitempty"`
}

// fileTree 返回工作区根目录的直接子项（非递归，前端按需展开）。
// 路径经 tools.Scopes 解析，防目录穿越；workDir 为空时回退到当前目录。
func (s *Server) fileTree(req *protocol.Request) protocol.Response {
	var p struct {
		ThreadID    string `json:"thread_id"`
		WorkspaceID string `json:"workspace_id"`
		Path        string `json:"path"`
	}
	_ = json.Unmarshal(req.Params, &p)

	workDir := s.cfg.WorkDir
	if strings.TrimSpace(workDir) == "" {
		workDir = "."
	}
	scopes, err := tools.NewScopes(workDir)
	if err != nil {
		return protocol.NewError(req.ID, protocol.CodeInternal, "file.tree: bad work dir: "+err.Error(), nil)
	}
	rel := p.Path
	if strings.TrimSpace(rel) == "" {
		rel = "."
	}
	// 若前端传的是 workspace 的绝对路径且在 scope 内，Resolve 也能处理。
	full, _, err := scopes.Resolve(rel)
	if err != nil {
		return protocol.NewError(req.ID, protocol.CodeInvalidRequest, "file.tree: "+err.Error(), nil)
	}
	entries, err := os.ReadDir(full)
	if err != nil {
		return protocol.NewError(req.ID, protocol.CodeInvalidRequest,
			fmt.Sprintf("file.tree: read dir failed: %v", err), nil)
	}
	out := make([]fileEntry, 0, len(entries))
	for _, e := range entries {
		// 跳过隐藏文件（.git/.mcp 等），与 CLI list_dir 的清晰度一致；
		// 前端文件树不需要展示这些内部目录。
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		kind := "file"
		if e.IsDir() {
			kind = "dir"
		}
		entry := fileEntry{
			Name: name,
			Path: filepath.ToSlash(filepath.Join(rel, name)),
			Kind: kind,
		}
		if info, ierr := e.Info(); ierr == nil {
			entry.Mode = info.Mode().String()
			if !e.IsDir() {
				entry.Size = info.Size()
			}
		}
		if p.WorkspaceID != "" {
			entry.WorkspaceID = p.WorkspaceID
		}
		out = append(out, entry)
	}
	// 目录在前、名字升序，前端展示稳定。
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind == "dir"
		}
		return out[i].Name < out[j].Name
	})
	return protocol.NewResult(req.ID, out)
}
