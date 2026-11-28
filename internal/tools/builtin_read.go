package tools

// 只读类内置工具：read / list。
import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
)

type readTool struct{ scopes *Scopes }

func newReadTool(root string) Tool { return &readTool{scopes: mustScopes(root)} }

func newReadToolWithScopes(scopes *Scopes) Tool { return &readTool{scopes: scopes} }

func (*readTool) Name() string { return "read" }
func (*readTool) Description() string {
	return "read a text file inside the working directory or the software runtime directories (see accessible directories). Large files can be paged with offset/limit (line numbers, 1-based); when a range is returned the footer tells you the next offset."
}
func (*readTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"path":{"type":"string","description":"file path relative to the working directory, or an absolute path inside an accessible directory"},"offset":{"type":"integer","description":"first line to return, 1-based (default 1)"},"limit":{"type":"integer","description":"maximum number of lines to return (default 2000)"}},"required":["path"]}`)
}
func (t *readTool) Execute(_ context.Context, args map[string]any) Result {
	path, err := stringArg(args, "path")
	if err != nil {
		return Result{Content: err.Error(), IsError: true}
	}
	offset, err := intArgDefault(args, "offset", 1)
	if err != nil {
		return Result{Content: err.Error(), IsError: true}
	}
	if offset < 1 {
		return Result{Content: "offset must be >= 1 (line numbers are 1-based)", IsError: true}
	}
	limit, err := intArgDefault(args, "limit", maxReadLines)
	if err != nil {
		return Result{Content: err.Error(), IsError: true}
	}
	if limit < 1 {
		return Result{Content: "limit must be >= 1", IsError: true}
	}
	if limit > maxReadLines {
		limit = maxReadLines
	}

	full, _, err := t.scopes.Resolve(path)
	if err != nil {
		return Result{Content: err.Error(), IsError: true}
	}
	data, err := os.ReadFile(full)
	if err != nil {
		return Result{Content: fmt.Sprintf("read file failed: %v", err), IsError: true}
	}
	byteTruncated := false
	if len(data) > maxReadBytes {
		data = data[:maxReadBytes]
		byteTruncated = true
	}
	content := strings.ToValidUTF8(string(data), "�")

	lines := strings.Split(content, "\n")
	// 以换行结尾的文件会多出一个空元素，不代表多一行。
	if last := len(lines) - 1; last > 0 && lines[last] == "" {
		lines = lines[:last]
	}
	total := len(lines)
	if total == 0 {
		return Result{Content: "", Data: map[string]any{"path": full, "lines": 0}}
	}
	if offset > total {
		return Result{
			Content: fmt.Sprintf("read failed: offset %d is beyond the end of %s (%d lines)", offset, path, total),
			IsError: true,
		}
	}
	end := offset - 1 + limit
	if end > total {
		end = total
	}
	out := strings.Join(lines[offset-1:end], "\n")

	var notes []string
	if byteTruncated {
		notes = append(notes, "file exceeds 1 MiB, truncated at the byte limit")
	}
	if end < total {
		notes = append(notes, fmt.Sprintf("showing lines %d-%d of %d; use offset=%d to continue", offset, end, total, end+1))
	}
	if len(notes) > 0 {
		out += "\n...[" + strings.Join(notes, "; ") + "]"
	}
	return Result{
		Content:   out,
		Truncated: byteTruncated || end < total,
		Data:      map[string]any{"path": full, "lines": total, "offset": offset, "returned": end - offset + 1},
	}
}

type listTool struct{ scopes *Scopes }

func newListTool(root string) Tool { return &listTool{scopes: mustScopes(root)} }

func newListToolWithScopes(scopes *Scopes) Tool { return &listTool{scopes: scopes} }

func (*listTool) Name() string { return "list" }
func (*listTool) Description() string {
	return "list the direct children of a directory inside the working directory or an accessible software directory, one per line as \"name size mode\"; directories end with /. path defaults to the working directory root."
}
func (*listTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"path":{"type":"string","description":"directory path relative to the working directory, or an absolute path inside an accessible directory; defaults to ."}}}`)
}
func (t *listTool) Execute(_ context.Context, args map[string]any) Result {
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
