package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/zouyilin0911/ai_agent/internal/sandbox"
)

const maxReadBytes = 1 << 20 // 1 MiB

// NewBuiltinSet 返回内置工具：read_file / write_file / list_dir / rename_file / exec / finish。
// 文件类工具被限制在 root 内；exec 通过 runner 执行。
func NewBuiltinSet(root string, runner sandbox.Runner) []Tool {
	return []Tool{
		newReadFileTool(root),
		newWriteFileTool(root),
		newListDirTool(root),
		newRenameFileTool(root),
		newExecTool(runner),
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

type readFileTool struct{ root string }

func newReadFileTool(root string) Tool { return &readFileTool{root: root} }

func (*readFileTool) Name() string { return "read_file" }
func (*readFileTool) Description() string {
	return "read a text file inside the working directory and return its contents."
}
func (*readFileTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"path":{"type":"string","description":"file path relative to the working directory"}},"required":["path"]}`)
}
func (t *readFileTool) Execute(_ context.Context, args map[string]any) Result {
	path, err := stringArg(args, "path")
	if err != nil {
		return Result{Content: err.Error(), IsError: true}
	}
	full, err := resolvePath(t.root, path)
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

type writeFileTool struct{ root string }

func newWriteFileTool(root string) Tool { return &writeFileTool{root: root} }

func (*writeFileTool) Name() string { return "write_file" }
func (*writeFileTool) Description() string {
	return "create or overwrite a text file inside the working directory, creating parent directories as needed."
}
func (*writeFileTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"},"content":{"type":"string"}},"required":["path","content"]}`)
}
func (t *writeFileTool) Execute(_ context.Context, args map[string]any) Result {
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
	full, err := resolvePath(t.root, path)
	if err != nil {
		return Result{Content: err.Error(), IsError: true}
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
	return Result{
		Content: fmt.Sprintf("wrote %s (%d bytes)", path, len(content)),
		Data:    map[string]any{"path": full, "bytes": len(content)},
	}
}

type listDirTool struct{ root string }

func newListDirTool(root string) Tool { return &listDirTool{root: root} }

func (*listDirTool) Name() string { return "list_dir" }
func (*listDirTool) Description() string {
	return "list the direct children of a directory inside the working directory, one per line as \"name size mode\"; directories end with /. path defaults to the working directory root."
}
func (*listDirTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"path":{"type":"string","description":"directory path relative to the working directory, defaults to ."}}}`)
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
	full, err := resolvePath(t.root, path)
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

type renameFileTool struct{ root string }

func newRenameFileTool(root string) Tool { return &renameFileTool{root: root} }

func (*renameFileTool) Name() string { return "rename_file" }
func (*renameFileTool) Description() string {
	return "rename or move a file inside the workspace"
}
func (*renameFileTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"from":{"type":"string","description":"source path relative to the working directory"},"to":{"type":"string","description":"destination path relative to the working directory"},"overwrite":{"type":"boolean","description":"overwrite the destination if it already exists, defaults to false"}},"required":["from","to"]}`)
}
func (t *renameFileTool) Execute(_ context.Context, args map[string]any) Result {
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
	fromPath, err := resolvePath(t.root, from)
	if err != nil {
		return Result{Content: err.Error(), IsError: true}
	}
	toPath, err := resolvePath(t.root, to)
	if err != nil {
		return Result{Content: err.Error(), IsError: true}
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

type execTool struct {
	runner sandbox.Runner
}

func newExecTool(runner sandbox.Runner) Tool { return &execTool{runner: runner} }

func (*execTool) Name() string { return "exec" }
func (*execTool) Description() string {
	return "execute a shell command inside the working directory under the sandbox; only whitelisted commands are allowed, with a 30s timeout and 8KB output truncation."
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
