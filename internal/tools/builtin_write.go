package tools

// 写入类内置工具：write_file / rename_file / delete_file。
// 有副作用的动作先经 policy.AssessFile 判三态，再交由 authorize 决策。
import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/zouyilin0911/ai_agent/internal/policy"
)

type writeFileTool struct {
	scopes *Scopes
	state  *turnState
}

func newWriteFileTool(root string, state *turnState) Tool {
	return &writeFileTool{scopes: mustScopes(root), state: state}
}

func newWriteFileToolWithScopes(scopes *Scopes, state *turnState) Tool {
	return &writeFileTool{scopes: scopes, state: state}
}

func (t *writeFileTool) Reset() {
	if t.state != nil {
		t.state.Reset()
	}
}

func (*writeFileTool) Name() string { return "write_file" }
func (*writeFileTool) Description() string {
	return "create or overwrite a text file inside the working directory (or an accessible software directory), creating parent directories as needed. writing into a software directory may require human confirmation."
}
func (*writeFileTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"},"content":{"type":"string"}},"required":["path","content"]}`)
}
func (t *writeFileTool) Execute(ctx context.Context, args map[string]any) Result {
	path, err := stringArg(args, "path")
	if err != nil {
		return Result{Content: err.Error(), IsError: true}
	}
	raw, ok := args["content"]
	if !ok {
		return Result{Content: "missing content argument", IsError: true}
	}
	content, ok := raw.(string)
	if !ok {
		return Result{Content: "content argument must be a string", IsError: true}
	}
	full, scope, err := t.scopes.Resolve(path)
	if err != nil {
		return Result{Content: err.Error(), IsError: true}
	}
	if !scope.Writable {
		return Result{Content: fmt.Sprintf("write rejected: %s directory %s is read-only", scope.Label, scope.Dir), IsError: true}
	}
	if scope.Sensitive {
		if _, statErr := os.Lstat(full); statErr == nil {
			// 覆盖软件目录里的既有文件算敏感操作：新增文件放行，改已有的要点头。
			assessment := policy.AssessFile("write_file", scope.Target(), policy.CategoryOverwrite,
				[]string{full}, true, fmt.Sprintf("overwrite existing file %s in %s?", path, scope.Label))
			decision := authorize(ctx, policy.NewRequest(assessment, assessment.Risk.Summary,
				"scope: "+scope.Dir, "reversible: yes (overwrite)"))
			if !decision.Allow {
				return Result{
					Content: fmt.Sprintf("write canceled: overwriting %s in %s requires human confirmation (%s). The file was NOT modified. Create a new file instead, or ask the user.", path, scope.Label, decision.Reason),
					IsError: true,
					Data:    map[string]any{"declined": true, "scope": scope.Label, "path": full, "decided_by": decision.DecidedBy},
				}
			}
		} else if !os.IsNotExist(statErr) {
			return Result{Content: fmt.Sprintf("stat target failed: %v", statErr), IsError: true}
		}
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return Result{Content: fmt.Sprintf("create directory failed: %v", err), IsError: true}
	}
	if info, err := os.Lstat(full); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return Result{Content: fmt.Sprintf("refusing to write through symlink %q", path), IsError: true}
		}
	} else if !os.IsNotExist(err) {
		return Result{Content: fmt.Sprintf("stat target failed: %v", err), IsError: true}
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		return Result{Content: fmt.Sprintf("write file failed: %v", err), IsError: true}
	}
	if t.state != nil && sameDir(scope.Dir, t.scopes.Primary().Dir) {
		if rel, err := filepath.Rel(t.scopes.Primary().Dir, full); err == nil {
			t.state.markWritten(rel)
		}
	}
	return Result{
		Content: fmt.Sprintf("wrote %s (%d bytes)", path, len(content)),
		Data:    map[string]any{"path": full, "bytes": len(content)},
	}
}

type renameFileTool struct{ scopes *Scopes }

func newRenameFileTool(root string) Tool { return &renameFileTool{scopes: mustScopes(root)} }

func newRenameFileToolWithScopes(scopes *Scopes) Tool { return &renameFileTool{scopes: scopes} }

func (*renameFileTool) Name() string { return "rename_file" }
func (*renameFileTool) Description() string {
	return "rename or move a file inside the workspace or an accessible software directory; moving files in a software directory requires human confirmation"
}
func (*renameFileTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"from":{"type":"string","description":"source path relative to the working directory"},"to":{"type":"string","description":"destination path relative to the working directory"},"overwrite":{"type":"boolean","description":"overwrite the destination if it already exists, defaults to false"}},"required":["from","to"]}`)
}
func (t *renameFileTool) Execute(ctx context.Context, args map[string]any) Result {
	from, err := stringArg(args, "from")
	if err != nil {
		return Result{Content: err.Error(), IsError: true}
	}
	to, err := stringArg(args, "to")
	if err != nil {
		return Result{Content: err.Error(), IsError: true}
	}
	overwrite := false
	if raw, ok := args["overwrite"]; ok {
		value, ok := raw.(bool)
		if !ok {
			return Result{Content: "argument overwrite must be a boolean", IsError: true}
		}
		overwrite = value
	}
	fromPath, fromScope, err := t.scopes.Resolve(from)
	if err != nil {
		return Result{Content: err.Error(), IsError: true}
	}
	toPath, toScope, err := t.scopes.Resolve(to)
	if err != nil {
		return Result{Content: err.Error(), IsError: true}
	}
	for _, scope := range []Scope{fromScope, toScope} {
		if !scope.Writable {
			return Result{Content: fmt.Sprintf("rename rejected: %s directory %s is read-only", scope.Label, scope.Dir), IsError: true}
		}
	}
	// 移动涉及两端：取更严的那个 scope 的判定。
	assessment := policy.Combine(
		policy.AssessFile("rename_file", fromScope.Target(), policy.CategoryMove, []string{fromPath}, true, ""),
		policy.AssessFile("rename_file", toScope.Target(), policy.CategoryMove, []string{toPath}, true, ""),
	)
	if assessment.NeedsApproval() {
		summary := fmt.Sprintf("move %s -> %s in %s?", from, to, toScope.Label)
		decision := authorize(ctx, policy.NewRequest(assessment, summary,
			"from: "+fromPath, "to: "+toPath, "reversible: yes (rename)"))
		if !decision.Allow {
			return Result{
				Content: fmt.Sprintf("rename canceled: moving files in %s requires human confirmation (%s). Nothing was moved.", toScope.Label, decision.Reason),
				IsError: true,
				Data:    map[string]any{"declined": true, "scope": toScope.Label, "decided_by": decision.DecidedBy},
			}
		}
	}
	toInfo, toStatErr := os.Lstat(toPath)
	if toStatErr == nil && toInfo.Mode()&os.ModeSymlink != 0 {
		return Result{Content: fmt.Sprintf("refusing to rename over symlink %q", to), IsError: true}
	}
	if !overwrite {
		if toStatErr == nil {
			return Result{Content: fmt.Sprintf("target %q already exists", to), IsError: true}
		} else if !os.IsNotExist(toStatErr) {
			return Result{Content: fmt.Sprintf("stat target failed: %v", toStatErr), IsError: true}
		}
	} else if toStatErr != nil && !os.IsNotExist(toStatErr) {
		return Result{Content: fmt.Sprintf("stat target failed: %v", toStatErr), IsError: true}
	}
	if err := os.MkdirAll(filepath.Dir(toPath), 0o755); err != nil {
		return Result{Content: fmt.Sprintf("create destination directory failed: %v", err), IsError: true}
	}
	if err := os.Rename(fromPath, toPath); err != nil {
		return Result{Content: fmt.Sprintf("rename failed: %v", err), IsError: true}
	}
	return Result{
		Content: fmt.Sprintf("renamed %s to %s", from, to),
		Data:    map[string]any{"from": fromPath, "to": toPath, "overwrite": overwrite},
	}
}

// deleteFileTool 删除允许目录内的文件（或空目录）。
//
// 三道闸：
//  1. Scopes.Resolve 把路径锁在允许范围内，并拒绝 symlink——不能借删除逃逸；
//  2. 删除前必须通过 ctx 里的 Approver 人工确认；非交互模式没有 Approver，默认拒绝；
//  3. 被用户拒绝过的路径在整个会话内持续有效：agent 再请求直接拒绝、不再弹确认，
//     避免每轮都拿同一个文件来烦用户。只有用户自己明确再次提到该路径才解除。
//
// 故意不做递归删除：rm -rf 的语义不该由一个内置工具悄悄提供。
type deleteFileTool struct {
	scopes   *Scopes
	mu       sync.Mutex
	declined map[string]struct{} // 会话级拒绝名单（规范化绝对路径）
}

// Resettable 由每轮开始时重置"本轮状态"的工具实现（如 write_file/exec 的关联状态）。
// 删除拒绝名单刻意不实现它——拒绝是会话级的，不随聊天轮次重置。
type Resettable interface{ Reset() }

func newDeleteFileTool(root string) Tool {
	return &deleteFileTool{scopes: mustScopes(root), declined: make(map[string]struct{})}
}

func newDeleteFileToolWithScopes(scopes *Scopes) Tool {
	return &deleteFileTool{scopes: scopes, declined: make(map[string]struct{})}
}

func (*deleteFileTool) Name() string { return "delete_file" }
func (*deleteFileTool) Description() string {
	return "delete one or more files (or empty directories) inside the workspace or an accessible software directory. Requires human confirmation; paths outside the allowed directories and symlinks are rejected. Does not support recursive deletion. If the user declines a path, do not ask again this session unless the user explicitly asks for that path."
}

// GrantDeletions 根据用户本轮输入解除拒绝：只有当输入里明确出现某个被拒路径
// （完整相对路径或文件名）时才视为重新授权，普通闲聊不会把拒绝名单清掉。
func (t *deleteFileTool) GrantDeletions(input string) {
	if strings.TrimSpace(input) == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for full := range t.declined {
		rel, err := filepath.Rel(t.scopes.Primary().Dir, full)
		if err != nil {
			continue
		}
		if strings.Contains(input, rel) || strings.Contains(input, filepath.Base(full)) {
			delete(t.declined, full)
		}
	}
}

func (t *deleteFileTool) declinedBy(resolved []string) []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []string
	for _, full := range resolved {
		if _, ok := t.declined[filepath.Clean(full)]; ok {
			out = append(out, full)
		}
	}
	return out
}

func (t *deleteFileTool) markDeclined(resolved []string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, full := range resolved {
		t.declined[filepath.Clean(full)] = struct{}{}
	}
}
func (*deleteFileTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"paths":{"type":"array","items":{"type":"string"},"description":"file paths relative to the working directory"},"path":{"type":"string","description":"single file path relative to the working directory (alternative to paths)"}},"anyOf":[{"required":["paths"]},{"required":["path"]}]}`)
}

func (t *deleteFileTool) Execute(ctx context.Context, args map[string]any) Result {
	var rawPaths []string
	if v, ok := args["paths"]; ok {
		items, ok := v.([]any)
		if !ok {
			return Result{Content: "paths must be an array of strings", IsError: true}
		}
		for _, item := range items {
			s, ok := item.(string)
			if !ok || strings.TrimSpace(s) == "" {
				return Result{Content: "paths must contain non-empty strings", IsError: true}
			}
			rawPaths = append(rawPaths, s)
		}
	} else if v, ok := args["path"]; ok {
		s, ok := v.(string)
		if !ok || strings.TrimSpace(s) == "" {
			return Result{Content: "path must be a non-empty string", IsError: true}
		}
		rawPaths = []string{s}
	} else {
		return Result{Content: "missing argument path or paths", IsError: true}
	}
	if len(rawPaths) == 0 {
		return Result{Content: "no paths to delete", IsError: true}
	}

	// 先把所有路径解析并校验完，确认前不做任何删除，避免删一半被拒。
	// 同时把每个路径的 scope 汇总成一次风险判定（取更严的那个）。
	resolved := make([]string, 0, len(rawPaths))
	var assessment policy.Assessment
	for i, p := range rawPaths {
		full, scope, err := t.scopes.Resolve(p)
		if err != nil {
			return Result{Content: err.Error(), IsError: true}
		}
		if !scope.Writable {
			return Result{Content: fmt.Sprintf("delete rejected: %s directory %s is read-only", scope.Label, scope.Dir), IsError: true}
		}
		info, err := os.Lstat(full)
		if err != nil {
			return Result{Content: fmt.Sprintf("stat %q failed: %v", p, err), IsError: true}
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return Result{Content: fmt.Sprintf("refusing to delete symlink %q", p), IsError: true}
		}
		resolved = append(resolved, full)
		current := policy.AssessFile("delete_file", scope.Target(), policy.CategoryDelete, []string{full}, false, "")
		if i == 0 {
			assessment = current
		} else {
			assessment = policy.Combine(assessment, current)
		}
	}

	// 本轮已拒绝过的路径直接挡掉，不再弹确认——避免 agent 反复试探用户。
	if blocked := t.declinedBy(resolved); len(blocked) > 0 {
		return Result{
			Content: fmt.Sprintf("delete blocked: the user already declined deleting %s in this turn. Do NOT retry; leave the file(s) in place and tell the user in your final summary.", strings.Join(rawPaths, ", ")),
			IsError: true,
			Data:    map[string]any{"declined": true, "paths": rawPaths},
		}
	}

	prompt := "delete " + strings.Join(rawPaths, ", ") + "?"
	decision := authorize(ctx, policy.NewRequest(assessment, prompt,
		"scope: "+assessment.Risk.Scope, "reversible: no (delete)"))
	// 只有"确实弹了确认且用户拒绝"才记入本轮黑名单；没有确认通道时的默认拒绝
	// 不代表用户表态，不能挡住后续交互轮里真正的人工确认。
	hasChannel := approvalChannel(ctx)
	if !decision.Allow {
		if hasChannel && decision.DecidedBy == "human" {
			t.markDeclined(resolved)
			return Result{
				Content: "delete canceled: human confirmation required but not granted. The file was NOT deleted. Do NOT retry this turn; mention the remaining path in your final summary and let the user decide.",
				IsError: true,
				Data:    map[string]any{"declined": true, "paths": rawPaths, "decided_by": decision.DecidedBy},
			}
		}
		return Result{
			Content: fmt.Sprintf("delete canceled: human confirmation required but not granted (%s) (interactive mode with y/N is required)", decision.Reason),
			IsError: true,
			Data:    map[string]any{"decided_by": decision.DecidedBy},
		}
	}

	var deleted []string
	for i, full := range resolved {
		if err := os.Remove(full); err != nil {
			// 目录非空时 os.Remove 会失败——这正是我们想要的：不支持递归删除。
			if len(deleted) > 0 {
				return Result{Content: fmt.Sprintf("deleted %d file(s), then failed on %q: %v", len(deleted), rawPaths[i], err), IsError: true}
			}
			return Result{Content: fmt.Sprintf("delete %q failed: %v (non-empty directories are not supported)", rawPaths[i], err), IsError: true}
		}
		deleted = append(deleted, rawPaths[i])
	}
	return Result{
		Content: fmt.Sprintf("deleted %d path(s): %s", len(deleted), strings.Join(deleted, ", ")),
		Data:    map[string]any{"paths": rawPaths, "count": len(deleted)},
	}
}
