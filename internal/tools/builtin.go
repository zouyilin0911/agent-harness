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

// NewBuiltinSet 返回内置工具：read_file / write_file / list_dir / exec / finish。
// 文件类工具被限制在 root 内；exec 通过 runner 执行。
func NewBuiltinSet(root string, runner sandbox.Runner) []Tool {
	return []Tool{
		newReadFileTool(root),
		newWriteFileTool(root),
		newListDirTool(root),
		newExecTool(runner),
		newFinishTool(),
	}
}

type finishTool struct{}

func newFinishTool() Tool { return finishTool{} }

func (finishTool) Name() string { return FinishToolName }
func (finishTool) Description() string {
	return "结束当前任务并给出最终摘要。调用后执行循环立即终止。"
}
func (finishTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"summary":{"type":"string","description":"任务最终摘要"}},"required":["summary"]}`)
}
func (finishTool) Execute(_ context.Context, args map[string]any) Result {
	summary := "任务完成"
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
	return "读取工作目录内的文本文件，返回文件内容。"
}
func (*readFileTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"path":{"type":"string","description":"相对工作目录的文件路径"}},"required":["path"]}`)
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
		return Result{Content: fmt.Sprintf("读取文件失败: %v", err), IsError: true}
	}
	truncated := false
	if len(data) > maxReadBytes {
		data = data[:maxReadBytes]
		truncated = true
	}
	content := strings.ToValidUTF8(string(data), "�")
	if truncated {
		content += "\n...[文件超过 1 MiB，已截断]"
	}
	return Result{Content: content, Truncated: truncated, Data: map[string]any{"path": full}}
}

type writeFileTool struct{ root string }

func newWriteFileTool(root string) Tool { return &writeFileTool{root: root} }

func (*writeFileTool) Name() string { return "write_file" }
func (*writeFileTool) Description() string {
	return "在工作目录内创建或覆盖文本文件，父目录不存在时自动创建。"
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
		return Result{Content: "缺少参数 content", IsError: true}
	}
	content, ok := raw.(string)
	if !ok {
		return Result{Content: "参数 content 必须是字符串", IsError: true}
	}
	full, err := resolvePath(t.root, path)
	if err != nil {
		return Result{Content: err.Error(), IsError: true}
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return Result{Content: fmt.Sprintf("创建目录失败: %v", err), IsError: true}
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		return Result{Content: fmt.Sprintf("写入文件失败: %v", err), IsError: true}
	}
	return Result{
		Content: fmt.Sprintf("已写入 %s（%d 字节）", path, len(content)),
		Data:    map[string]any{"path": full, "bytes": len(content)},
	}
}

type listDirTool struct{ root string }

func newListDirTool(root string) Tool { return &listDirTool{root: root} }

func (*listDirTool) Name() string { return "list_dir" }
func (*listDirTool) Description() string {
	return "列出工作目录内某个目录的直接子项，目录以 / 结尾。path 省略时使用工作目录根。"
}
func (*listDirTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"path":{"type":"string","description":"相对工作目录的目录路径，默认 ."}}}`)
}
func (t *listDirTool) Execute(_ context.Context, args map[string]any) Result {
	path := "."
	if raw, ok := args["path"]; ok {
		s, ok := raw.(string)
		if !ok {
			return Result{Content: "参数 path 必须是字符串", IsError: true}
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
		return Result{Content: fmt.Sprintf("读取目录失败: %v", err), IsError: true}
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
		return Result{Content: "（空目录）", Data: map[string]any{"path": full, "count": 0}}
	}
	return Result{Content: strings.Join(lines, "\n"), Data: map[string]any{"path": full, "count": len(lines)}}
}

type execTool struct {
	runner sandbox.Runner
}

func newExecTool(runner sandbox.Runner) Tool { return &execTool{runner: runner} }

func (*execTool) Name() string { return "exec" }
func (*execTool) Description() string {
	return "在工作目录内执行受沙箱约束的 shell 命令。仅允许白名单命令，默认 30s 超时，输出各截断 8KB。"
}
func (*execTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"command":{"type":"string","description":"要执行的 shell 命令"}},"required":["command"]}`)
}
func (t *execTool) Execute(ctx context.Context, args map[string]any) Result {
	command, err := stringArg(args, "command")
	if err != nil {
		return Result{Content: err.Error(), IsError: true}
	}
	if t.runner == nil {
		return Result{Content: "exec 工具未配置 sandbox runner", IsError: true}
	}
	out, err := t.runner.Run(ctx, command)
	if err != nil {
		return Result{Content: err.Error(), IsError: true, Data: map[string]any{"command": command}}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "退出码: %d\n", out.ExitCode)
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
		return "", fmt.Errorf("缺少参数 %s", key)
	}
	s, ok := raw.(string)
	if !ok {
		return "", fmt.Errorf("参数 %s 必须是字符串", key)
	}
	if strings.TrimSpace(s) == "" {
		return "", fmt.Errorf("参数 %s 不能为空", key)
	}
	return s, nil
}

// resolvePath 将路径解析到 root 内，拒绝任何 .. 或绝对路径逃逸。
func resolvePath(root, p string) (string, error) {
	if strings.TrimSpace(p) == "" {
		return "", fmt.Errorf("路径不能为空")
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("解析工作目录失败: %w", err)
	}
	target := p
	if !filepath.IsAbs(target) {
		target = filepath.Join(rootAbs, target)
	}
	target = filepath.Clean(target)
	rel, err := filepath.Rel(rootAbs, target)
	if err != nil {
		return "", fmt.Errorf("解析路径失败: %w", err)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("路径 %q 逃出工作目录 %s，已拒绝", p, rootAbs)
	}
	return target, nil
}
