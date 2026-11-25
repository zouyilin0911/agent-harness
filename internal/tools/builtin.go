package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/zouyilin0911/ai_agent/internal/sandbox"
)

const maxReadBytes = 1 << 20 // 1 MiB

// turnState 是本轮对话的共享状态，串起 write_file 与 exec：
// agent 本轮写出的文件，在执行引用到它的命令前必须人工确认。
// 每轮由 REPL 通过 Resettable.Reset 清空，不跨轮累积。
type turnState struct {
	mu           sync.Mutex
	written      map[string]struct{} // 相对工作区的 POSIX 路径
	declinedExec map[string]struct{}
}

func newTurnState() *turnState {
	return &turnState{
		written:      make(map[string]struct{}),
		declinedExec: make(map[string]struct{}),
	}
}

func (s *turnState) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.written = make(map[string]struct{})
	s.declinedExec = make(map[string]struct{})
}

func (s *turnState) markWritten(rel string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.written[filepath.ToSlash(filepath.Clean(rel))] = struct{}{}
}

// mentionsWritten 返回命令引用到的、本轮由 agent 写出的文件路径。
func (s *turnState) mentionsWritten(command string) []string {
	norm := filepath.ToSlash(command)
	s.mu.Lock()
	defer s.mu.Unlock()
	var hits []string
	for rel := range s.written {
		candidates := []string{rel, path.Base(rel)}
		// 目录形式（go run ./wxcheck）也要覆盖；太短的目录名容易误报，跳过。
		if dir := path.Dir(rel); dir != "." && len(dir) >= 4 {
			candidates = append(candidates, dir)
		}
		for _, c := range candidates {
			if strings.Contains(norm, c) {
				hits = append(hits, rel)
				break
			}
		}
	}
	sort.Strings(hits)
	return hits
}

func (s *turnState) isDeclinedExec(command string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.declinedExec[command]
	return ok
}

func (s *turnState) markDeclinedExec(command string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.declinedExec[command] = struct{}{}
}

// NewBuiltinSet 返回内置工具：read_file / write_file / list_dir / rename_file /
// delete_file / exec / finish。
// 文件类工具被限制在工作区内；delete_file 与"执行本轮写出的程序"都要求人工确认
// （见 tools.Approver）；exec 通过 runner 执行。
func NewBuiltinSet(root string, runner sandbox.Runner) []Tool {
	return NewBuiltinSetWithScopes(root, nil, runner)
}

// NewBuiltinSetWithScopes 同 NewBuiltinSet，但额外放行软件自己的运行目录
// （技能目录 / 记忆目录 / 数据目录）：
//   - 这些目录里的**读**不受工作区限制，写要按 Scope.Writable 判断；
//   - Sensitive 的目录覆盖已有文件 / 移动 / 删除都要人工确认，非交互模式 fail closed。
func NewBuiltinSetWithScopes(workDir string, extra []Scope, runner sandbox.Runner) []Tool {
	scopes, err := NewScopes(workDir, extra...)
	if err != nil {
		scopes = mustScopes(workDir)
	}
	state := newTurnState()
	return []Tool{
		newReadFileToolWithScopes(scopes),
		newWriteFileToolWithScopes(scopes, state),
		newListDirToolWithScopes(scopes),
		newRenameFileToolWithScopes(scopes),
		newDeleteFileToolWithScopes(scopes),
		newExecToolWithScope(runner, state, scopes.Primary().Label),
		newFinishTool(),
	}
}

type finishTool struct{}

func newFinishTool() Tool { return finishTool{} }

func (finishTool) Name() string { return FinishToolName }
func (finishTool) Description() string {
	return "finish the current task with a final summary; the run stops immediately after this tool is called."
}
func (finishTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"summary":{"type":"string","description":"final task summary"}},"required":["summary"]}`)
}
func (finishTool) Execute(_ context.Context, args map[string]any) Result {
	summary := "task completed"
	if raw, ok := args["summary"]; ok {
		if s, ok := raw.(string); ok && strings.TrimSpace(s) != "" {
			summary = s
		}
	}
	return Result{Content: summary, Data: map[string]any{"finished": true}}
}

type readFileTool struct{ scopes *Scopes }

func newReadFileTool(root string) Tool { return &readFileTool{scopes: mustScopes(root)} }

func newReadFileToolWithScopes(scopes *Scopes) Tool { return &readFileTool{scopes: scopes} }

func (*readFileTool) Name() string { return "read_file" }
func (*readFileTool) Description() string {
	return "read a text file inside the working directory or the software runtime directories (see accessible directories), and return its contents."
}
func (*readFileTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"path":{"type":"string","description":"file path relative to the working directory, or an absolute path inside an accessible directory"}},"required":["path"]}`)
}
func (t *readFileTool) Execute(_ context.Context, args map[string]any) Result {
	path, err := stringArg(args, "path")
	if err != nil {
		return Result{Content: err.Error(), IsError: true}
	}
	full, _, err := t.scopes.Resolve(path)
	if err != nil {
		return Result{Content: err.Error(), IsError: true}
	}
	data, err := os.ReadFile(full)
	if err != nil {
		return Result{Content: fmt.Sprintf("read file failed: %v", err), IsError: true}
	}
	truncated := false
	if len(data) > maxReadBytes {
		data = data[:maxReadBytes]
		truncated = true
	}
	content := strings.ToValidUTF8(string(data), "�")
	if truncated {
		content += "\n...[file exceeds 1 MiB, truncated]"
	}
	return Result{Content: content, Truncated: truncated, Data: map[string]any{"path": full}}
}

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
			assessment := assessFileAction("write_file", scope, CategoryOverwrite,
				[]string{full}, true, fmt.Sprintf("overwrite existing file %s in %s?", path, scope.Label))
			decision := authorize(ctx, NewRequest(assessment, assessment.Risk.Summary,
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

type listDirTool struct{ scopes *Scopes }

func newListDirTool(root string) Tool { return &listDirTool{scopes: mustScopes(root)} }

func newListDirToolWithScopes(scopes *Scopes) Tool { return &listDirTool{scopes: scopes} }

func (*listDirTool) Name() string { return "list_dir" }
func (*listDirTool) Description() string {
	return "list the direct children of a directory inside the working directory or an accessible software directory, one per line as \"name size mode\"; directories end with /. path defaults to the working directory root."
}
func (*listDirTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"path":{"type":"string","description":"directory path relative to the working directory, or an absolute path inside an accessible directory; defaults to ."}}}`)
}
func (t *listDirTool) Execute(_ context.Context, args map[string]any) Result {
	path := "."
	if raw, ok := args["path"]; ok {
		s, ok := raw.(string)
		if !ok {
			return Result{Content: "path argument must be a string", IsError: true}
		}
		if strings.TrimSpace(s) != "" {
			path = s
		}
	}
	full, _, err := t.scopes.Resolve(path)
	if err != nil {
		return Result{Content: err.Error(), IsError: true}
	}
	entries, err := os.ReadDir(full)
	if err != nil {
		return Result{Content: fmt.Sprintf("read directory failed: %v", err), IsError: true}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	lines := make([]string, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		size := "-"
		mode := "----------"
		if info, err := entry.Info(); err == nil {
			mode = info.Mode().String()
			if !entry.IsDir() {
				size = strconv.FormatInt(info.Size(), 10)
			}
		}
		if entry.IsDir() {
			name += "/"
		}
		lines = append(lines, fmt.Sprintf("%s\t%s\t%s", name, size, mode))
	}
	if len(lines) == 0 {
		return Result{Content: "(empty directory)", Data: map[string]any{"path": full, "count": 0}}
	}
	return Result{Content: strings.Join(lines, "\n"), Data: map[string]any{"path": full, "count": len(lines)}}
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
	assessment := combineAssessments(
		assessFileAction("rename_file", fromScope, CategoryMove, []string{fromPath}, true, ""),
		assessFileAction("rename_file", toScope, CategoryMove, []string{toPath}, true, ""),
	)
	if assessment.NeedsApproval() {
		summary := fmt.Sprintf("move %s -> %s in %s?", from, to, toScope.Label)
		decision := authorize(ctx, NewRequest(assessment, summary,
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
	var assessment Assessment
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
		current := assessFileAction("delete_file", scope, CategoryDelete, []string{full}, false, "")
		if i == 0 {
			assessment = current
		} else {
			assessment = combineAssessments(assessment, current)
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
	decision := authorize(ctx, NewRequest(assessment, prompt,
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

type execTool struct {
	runner sandbox.Runner
	state  *turnState
	// scope 是主工作区的 label，用于风险判定与授权申请。
	scope string
}

func newExecTool(runner sandbox.Runner, state *turnState) Tool {
	return &execTool{runner: runner, state: state, scope: ScopeWorkspace}
}

func newExecToolWithScope(runner sandbox.Runner, state *turnState, scope string) Tool {
	if strings.TrimSpace(scope) == "" {
		scope = ScopeWorkspace
	}
	return &execTool{runner: runner, state: state, scope: scope}
}

func (t *execTool) Reset() {
	if t.state != nil {
		t.state.Reset()
	}
}

func (*execTool) Name() string { return "exec" }
func (*execTool) Description() string {
	return "execute a shell command inside the working directory under the sandbox; only whitelisted commands are allowed, with a 30s timeout and 8KB output truncation. Running a program written by the agent in this turn requires human confirmation."
}
func (*execTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"command":{"type":"string","description":"shell command to execute"}},"required":["command"]}`)
}
func (t *execTool) Execute(ctx context.Context, args map[string]any) Result {
	command, err := stringArg(args, "command")
	if err != nil {
		return Result{Content: err.Error(), IsError: true}
	}
	if t.runner == nil {
		return Result{Content: "exec tool has no sandbox runner configured", IsError: true}
	}

	// agent 本轮自己写出的程序，执行前必须人工确认；非交互模式 fail closed。
	if t.state != nil {
		if hits := t.state.mentionsWritten(command); len(hits) > 0 {
			if t.state.isDeclinedExec(command) {
				return Result{
					Content: fmt.Sprintf("exec blocked: the user already declined running %q in this turn. Do NOT retry; tell the user what was created and let them decide.", command),
					IsError: true,
					Data:    map[string]any{"declined": true, "self_written": hits},
				}
			}
			if !approvalChannel(ctx) {
				return Result{
					Content: fmt.Sprintf("exec blocked: command %q runs a program the agent wrote this turn (%s), but no approver is configured. Non-interactive runs must not execute self-written programs.", command, strings.Join(hits, ", ")),
					IsError: true,
					Data:    map[string]any{"self_written": hits},
				}
			}
			assessment := assessExec(t.scope, command)
			decision := authorize(ctx, NewRequest(assessment, assessment.Risk.Summary,
				"written this turn: "+strings.Join(hits, ", "), "reversible: no (exec)"))
			if !decision.Allow {
				t.state.markDeclinedExec(command)
				return Result{
					Content: "exec canceled: the user declined to run this self-written program (" + decision.Reason + "). The program was NOT executed. Do NOT retry this turn; report what was created and let the user decide.",
					IsError: true,
					Data:    map[string]any{"declined": true, "self_written": hits, "decided_by": decision.DecidedBy},
				}
			}
		}
	}

	out, err := t.runner.Run(ctx, command)
	if err != nil {
		return Result{Content: err.Error(), IsError: true, Data: map[string]any{"command": command}}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "exit code: %d\n", out.ExitCode)
	if out.Stdout != "" {
		b.WriteString("--- stdout ---\n")
		b.WriteString(out.Stdout)
		b.WriteString("\n")
	}
	if out.Stderr != "" {
		b.WriteString("--- stderr ---\n")
		b.WriteString(out.Stderr)
		b.WriteString("\n")
	}
	return Result{
		Content:   b.String(),
		IsError:   out.ExitCode != 0,
		Truncated: out.Truncated,
		Data:      map[string]any{"command": command, "exit_code": out.ExitCode},
	}
}

func stringArg(args map[string]any, key string) (string, error) {
	raw, ok := args[key]
	if !ok {
		return "", fmt.Errorf("missing argument %s", key)
	}
	s, ok := raw.(string)
	if !ok {
		return "", fmt.Errorf("argument %s must be a string", key)
	}
	if strings.TrimSpace(s) == "" {
		return "", fmt.Errorf("argument %s must not be empty", key)
	}
	return s, nil
}

// resolvePath 将路径解析到 root 内。
//
// 先做词法 Rel 校验挡住 .. 逃逸，再对真实路径做两层 symlink 校验：
//   - 目标已存在：EvalSymlinks(target) 必须仍在 root 内；
//   - 目标不存在：找到最近的已存在父目录，EvalSymlinks 后必须仍在 root 内。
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
