package daemon

import (
	"sort"
	"strings"

	"github.com/zouyilin0911/agent-harness/internal/protocol"
	"github.com/zouyilin0911/agent-harness/internal/skills"
)

// skillInfo 对齐 protocol-v1 §5.2 的 SkillInfo（只下发 validated/trusted）。
type skillInfo struct {
	Name        string `json:"name"`
	Version     int    `json:"version"`
	Status      string `json:"status"`
	Description string `json:"description"`
	Source      string `json:"source,omitempty"`
}

// skillList 返回已加载的技能索引，供输入框 `/` 唤起本地筛选菜单。
// 与 internal/engine/assembly.go + skills.LoadRoots 的加载口径一致：
// 项目级优先于安装级（同名遮蔽），draft/deprecated 不下发，损坏清单跳过。
func (s *Server) skillList(req *protocol.Request) protocol.Response {
	installed := s.cfg.SkillsDir
	if installed == "" {
		if home, err := skills.DefaultHome(); err == nil {
			installed = home
		}
	}
	roots := []skills.Root{
		{Dir: s.cfg.ProjectSkillsDir, Label: "project"},
		{Dir: installed, Label: "installed"},
	}
	out := make([]skillInfo, 0)
	seen := make(map[string]bool)
	for _, root := range roots {
		dir := strings.TrimSpace(root.Dir)
		if dir == "" {
			continue
		}
		entries, err := skills.LoadEntries(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.Err != nil || seen[e.Manifest.Name] {
				continue
			}
			status := e.Manifest.Status
			if status != "validated" && status != "trusted" {
				continue
			}
			seen[e.Manifest.Name] = true
			out = append(out, skillInfo{
				Name:        e.Manifest.Name,
				Version:     e.Manifest.Version,
				Status:      status,
				Description: e.Manifest.Description,
				Source:      root.Label,
			})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return protocol.NewResult(req.ID, out)
}
