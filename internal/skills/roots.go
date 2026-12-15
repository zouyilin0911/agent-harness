package skills

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/zouyilin0911/agent-harness/internal/logx"
	"github.com/zouyilin0911/agent-harness/internal/sandbox"
)

// Root 是一个技能根目录及其来源标签（project / installed / ...）。
type Root struct {
	Dir   string
	Label string
}

// LoadRoots 依次加载多个技能根目录：靠前的根目录优先，同名技能后面的被遮蔽。
// 与 LoadDir 不同，单个技能损坏只记录日志并跳过，不会让整个 harness 启动失败。
func LoadRoots(roots []Root, workDir string, runner sandbox.ArgvRunner) ([]*Skill, error) {
	var loaded []*Skill
	seen := make(map[string]Root)
	visited := make(map[string]bool)

	for _, root := range roots {
		dir := strings.TrimSpace(root.Dir)
		if dir == "" {
			continue
		}
		abs, err := filepath.Abs(dir)
		if err != nil {
			return nil, fmt.Errorf("skills: resolve root %q failed: %w", dir, err)
		}
		if visited[abs] {
			continue
		}
		visited[abs] = true

		info, err := os.Stat(abs)
		if err != nil {
			if os.IsNotExist(err) {
				// 安装目录在没人装技能时就不存在，这是正常情况。
				continue
			}
			return nil, fmt.Errorf("skills: stat root %q failed: %w", abs, err)
		}
		if !info.IsDir() {
			logx.Infof(context.Background(), "skills: skipping root %q: not a directory", abs)
			continue
		}

		current, err := loadDir(abs, workDir, runner, false)
		if err != nil {
			return nil, err
		}
		label := root.Label
		if label == "" {
			label = abs
		}
		for _, skill := range current {
			if prev, ok := seen[skill.Name()]; ok {
				logx.Infof(context.Background(), "skills: %q from %s shadowed by %s", skill.Name(), label, prev.Label)
				continue
			}
			seen[skill.Name()] = Root{Dir: abs, Label: label}
			loaded = append(loaded, skill)
		}
	}
	return loaded, nil
}
