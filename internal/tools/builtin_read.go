package tools

// 只读类内置工具：read_file / list_dir。
import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
)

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
