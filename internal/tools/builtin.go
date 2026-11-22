package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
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
	return "list the direct children of a directory inside the working directory; directories end with /. path defaults to the working directory root."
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
		if entry.IsDir() {
			name += "/"
		}
		lines = append(lines, name)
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
	if !overwrite {
		if _, err := os.Lstat(toPath); err == nil {
			return Result{Content: fmt.Sprintf("target %q already exists", to), IsError: true}
		} else if !os.IsNotExist(err) {
			return Result{Content: fmt.Sprintf("stat target failed: %v", err), IsError: true}
		}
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

// resolvePath 将路径解析到 root 内，拒绝任何 .. 或绝对路径逃逸。
func resolvePath(root, p string) (string, error) {
	if strings.TrimSpace(p) == "" {
		return "", fmt.Errorf("path must not be empty")
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("resolve working directory failed: %w", err)
	}
	target := p
	if !filepath.IsAbs(target) {
		target = filepath.Join(rootAbs, target)
	}
	target = filepath.Clean(target)
	rel, err := filepath.Rel(rootAbs, target)
	if err != nil {
		return "", fmt.Errorf("resolve path failed: %w", err)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path %q escapes working directory %s, rejected", p, rootAbs)
	}
	return target, nil
}
