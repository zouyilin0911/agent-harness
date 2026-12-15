package tools

// 大型工具结果的回读入口：read_blob。
//
// 工具输出超过阈值时，loop 会把原文落到 blobs/<sha256>.txt，上下文里只留头尾
// 和一行指针（`read_blob id=...`）。模型需要细节时再按 id 回读，必要时按行分页。
//
// 这个工具必须在会话开始就注册：中途往工具列表里加东西会改掉整段 prompt 前缀，
// 让之后每一步都缓存失效。

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/zouyilin0911/agent-harness/internal/blob"
)

type readBlobTool struct{ store *blob.Store }

// NewReadBlobTool 创建 read_blob；store 为 nil 时工具仍注册但始终报错（保持前缀稳定）。
func NewReadBlobTool(store *blob.Store) Tool { return &readBlobTool{store: store} }

func (*readBlobTool) Name() string { return "read_blob" }

func (*readBlobTool) Description() string {
	return "read a tool result that was too large and got spilled to disk. The transcript shows `read_blob id=<sha256>` in place of the omitted bytes; pass that id here. Works line by line, so a big log can be paged."
}

func (*readBlobTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","description":"blob id shown in the spilled-output marker (64 hex characters)"},"offset":{"type":"integer","description":"first line to return, 1-based (default 1)"},"limit":{"type":"integer","description":"maximum number of lines to return (default 2000)"}},"required":["id"]}`)
}

func (t *readBlobTool) Execute(_ context.Context, args map[string]any) Result {
	id, err := stringArg(args, "id")
	if err != nil {
		return Result{Content: err.Error(), IsError: true}
	}
	if !blob.ValidID(id) {
		return Result{Content: fmt.Sprintf("read_blob failed: %q is not a blob id (want 64 hex characters)", id), IsError: true}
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

	data, err := t.store.Get(id)
	if err != nil {
		return Result{Content: fmt.Sprintf("read_blob failed: %v", err), IsError: true}
	}
	content := strings.ToValidUTF8(string(data), "�")
	lines := strings.Split(content, "\n")
	if last := len(lines) - 1; last > 0 && lines[last] == "" {
		lines = lines[:last]
	}
	total := len(lines)
	if total == 0 {
		return Result{Content: "", Data: map[string]any{"id": id, "lines": 0}}
	}
	if offset > total {
		return Result{
			Content: fmt.Sprintf("read_blob failed: offset %d is beyond the end of blob %s (%d lines)", offset, id, total),
			IsError: true,
		}
	}
	end := offset - 1 + limit
	if end > total {
		end = total
	}
	out := strings.Join(lines[offset-1:end], "\n")
	truncated := end < total
	if truncated {
		out += fmt.Sprintf("\n...[showing lines %d-%d of %d; use offset=%d to continue]", offset, end, total, end+1)
	}
	return Result{
		Content:   out,
		Truncated: truncated,
		Data:      map[string]any{"id": id, "lines": total, "offset": offset, "returned": end - offset + 1},
	}
}
