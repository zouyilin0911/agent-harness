package tools

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/zouyilin0911/ai_agent/internal/policy"
)

// Scope 是一处允许文件工具访问的目录。
//
// 语义刻意分开：「能读」和「能写」不是一回事，「写」和「敏感写」也不是一回事：
//   - Writable=false 只读（例如日志/事件目录，agent 不该篡改自己的审计轨迹）；
//   - Sensitive=true 时，覆盖已有文件、移动、删除都要人工确认——
//     软件运行目录属于"可以改，但改之前要点头"的那一类。
type Scope struct {
	Dir       string
	Label     string
	Writable  bool
	Sensitive bool
}

// Target 把 Scope 转成 policy 的标注结构（policy 不 import tools，避免反向依赖）。
func (s Scope) Target() policy.Target {
	return policy.Target{Dir: s.Dir, Label: s.Label, Writable: s.Writable, Sensitive: s.Sensitive}
}

// Scopes 是「工作区 + 软件运行目录」的访问集合。
//
// 解析规则：相对路径只在主工作区里解释；绝对路径必须落在某个 Scope 内。
// 这样 agent 既能读 ~/.ai_agent/skills，也不会因为给了一个绝对路径就把 /etc 打开。
type Scopes struct {
	primary Scope
	all     []Scope
}

// NewScopes 创建工作区与附加目录的访问集合；附加目录不存在时会创建。
func NewScopes(workDir string, extra ...Scope) (*Scopes, error) {
	primary, err := normalizeScope(Scope{Dir: workDir, Label: "workspace", Writable: true})
	if err != nil {
		return nil, err
	}
	scopes := &Scopes{primary: primary, all: []Scope{primary}}
	for _, scope := range extra {
		if strings.TrimSpace(scope.Dir) == "" {
			continue
		}
		normalized, err := normalizeScope(scope)
		if err != nil {
			return nil, err
		}
		duplicate := false
		for _, existing := range scopes.all {
			if sameDir(existing.Dir, normalized.Dir) {
				duplicate = true
				break
			}
		}
		if duplicate {
			continue
		}
		scopes.all = append(scopes.all, normalized)
	}
	return scopes, nil
}

// mustScopes 是给老构造函数用的兜底：路径异常时保留裸根目录，由 resolvePath 报具体错误。
func mustScopes(workDir string) *Scopes {
	if scopes, err := NewScopes(workDir); err == nil {
		return scopes
	}
	scope := Scope{Dir: workDir, Label: "workspace", Writable: true}
	return &Scopes{primary: scope, all: []Scope{scope}}
}

// Primary 返回主工作区。
func (s *Scopes) Primary() Scope {
	if s == nil {
		return Scope{}
	}
	return s.primary
}

// All 返回所有范围（含主工作区）。
func (s *Scopes) All() []Scope {
	if s == nil {
		return nil
	}
	return append([]Scope(nil), s.all...)
}

// Resolve 把模型给的路径解析成绝对路径，并返回它落在哪个 Scope。
func (s *Scopes) Resolve(p string) (string, Scope, error) {
	if strings.TrimSpace(p) == "" {
		return "", Scope{}, fmt.Errorf("path must not be empty")
	}
	if !filepath.IsAbs(p) {
		target, err := resolvePath(s.primary.Dir, p)
		return target, s.primary, err
	}

	clean := filepath.Clean(p)
	for _, scope := range s.all {
		if withinRoot(scope.Dir, clean) {
			target, err := resolvePath(scope.Dir, p)
			return target, scope, err
		}
	}
	return "", Scope{}, fmt.Errorf("path %q is outside the allowed directories (%s); use a relative path inside the workspace, or an absolute path inside one of the listed software directories", p, s.Describe())
}

// Describe 返回「label=dir」的紧凑列表，用于错误信息。
func (s *Scopes) Describe() string {
	if s == nil {
		return ""
	}
	parts := make([]string, 0, len(s.all))
	for _, scope := range s.all {
		parts = append(parts, fmt.Sprintf("%s: %s", scope.Label, scope.Dir))
	}
	return strings.Join(parts, ", ")
}

// Prompt 生成 system prompt 里的目录说明；只有工作区时返回空串（保持旧行为）。
func (s *Scopes) Prompt() string {
	if s == nil || len(s.all) <= 1 {
		return ""
	}
	var b strings.Builder
	b.WriteString("## accessible directories\n")
	b.WriteString("relative paths always resolve inside the workspace. absolute paths are accepted only when they stay inside one of the directories below; anything else is rejected.\n")
	for _, scope := range s.all {
		access := "read-only"
		if scope.Writable {
			access = "read/write"
		}
		note := ""
		if scope.Sensitive {
			note = "; overwriting an existing file, moving or deleting needs human confirmation"
		}
		fmt.Fprintf(&b, "- %s (%s): %s%s\n", scope.Label, access, scope.Dir, note)
	}
	return strings.TrimRight(b.String(), "\n")
}

func normalizeScope(scope Scope) (Scope, error) {
	abs, err := filepath.Abs(scope.Dir)
	if err != nil {
		return Scope{}, fmt.Errorf("tools: resolve %s directory failed: %w", scope.Label, err)
	}
	abs = filepath.Clean(abs)
	if err := os.MkdirAll(abs, 0o755); err != nil {
		return Scope{}, fmt.Errorf("tools: create %s directory %q failed: %w", scope.Label, abs, err)
	}
	if scope.Label == "" {
		scope.Label = abs
	}
	scope.Dir = abs
	return scope, nil
}

func sameDir(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	absA, errA := filepath.Abs(a)
	absB, errB := filepath.Abs(b)
	if errA != nil || errB != nil {
		return a == b
	}
	return filepath.Clean(absA) == filepath.Clean(absB)
}

func resolvePath(root, p string) (string, error) {
	if strings.TrimSpace(p) == "" {
		return "", fmt.Errorf("path must not be empty")
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("resolve working directory failed: %w", err)
	}
	rootReal, err := filepath.EvalSymlinks(rootAbs)
	if err != nil {
		return "", fmt.Errorf("resolve working directory symlinks failed: %w", err)
	}
	target := p
	if !filepath.IsAbs(target) {
		target = filepath.Join(rootAbs, target)
	}
	target = filepath.Clean(target)

	// 第一道闸：纯词法检查，先挡住 .. 与绝对路径逃逸。
	rel, err := filepath.Rel(rootAbs, target)
	if err != nil {
		return "", fmt.Errorf("resolve path failed: %w", err)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path %q escapes working directory %s, rejected", p, rootAbs)
	}

	// 第二道闸：symlink 展开后仍必须在 root 内。
	_, statErr := os.Lstat(target)
	switch {
	case statErr == nil:
		resolved, err := filepath.EvalSymlinks(target)
		if err != nil {
			return "", fmt.Errorf("resolve path %q symlinks failed: %w", target, err)
		}
		if !withinRoot(rootReal, resolved) {
			return "", fmt.Errorf("path %q escapes working directory %s via symlink, rejected", p, rootReal)
		}
	case os.IsNotExist(statErr):
		ancestor, err := evalExistingAncestor(target)
		if err != nil {
			return "", err
		}
		if !withinRoot(rootReal, ancestor) {
			return "", fmt.Errorf("path %q escapes working directory %s via symlink, rejected", p, rootReal)
		}
	default:
		return "", fmt.Errorf("stat path %q failed: %w", target, statErr)
	}
	return target, nil
}

func withinRoot(rootReal, path string) bool {
	rel, err := filepath.Rel(rootReal, path)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// evalExistingAncestor 从目标的父目录开始向上找最近存在的目录，并返回其真实路径。
// write_file 的目标可能包含尚未创建的目录，直接用 EvalSymlinks(dir) 会报不存在。
func evalExistingAncestor(target string) (string, error) {
	dir := filepath.Dir(target)
	for {
		resolved, err := filepath.EvalSymlinks(dir)
		if err == nil {
			return resolved, nil
		}
		if !os.IsNotExist(err) {
			return "", fmt.Errorf("resolve parent directory %q failed: %w", dir, err)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("resolve parent directory %q failed: %w", dir, err)
		}
		dir = parent
	}
}
