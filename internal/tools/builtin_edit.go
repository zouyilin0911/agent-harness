package tools

// 编辑类内置工具：edit。
//
// 为什么要有它：write 需要整篇重写，长文件既费 token 又把"只改一行"变成"重抄全文"，
// 抄错一处就整段坏掉。edit 只提交「要被替换的原文 + 新文」，模型只要保证 old_string
// 唯一且准确，改动范围天然受限——这也是 Claude Code 的 Edit 好用得像编辑器的原因。
//
// 风险判定与 write 一致：都是覆盖写（CategoryOverwrite），工作区直接放行，
// 软件运行目录（skills / memory）需要人工确认。

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/zouyilin0911/agent-harness/internal/policy"
)

type editTool struct {
	scopes *Scopes
	state  *turnState
}

func newEditToolWithScopes(scopes *Scopes, state *turnState) Tool {
	return &editTool{scopes: scopes, state: state}
}

func (*editTool) Name() string { return "edit" }

func (*editTool) Description() string {
	return "replace an exact string in an existing text file. old_string must occur exactly once unless replace_all is true; read the file first when unsure. editing a file in a software directory may require human confirmation."
}

func (*editTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"path":{"type":"string","description":"file path relative to the working directory, or an absolute path inside an accessible directory"},"old_string":{"type":"string","description":"exact text to replace; include enough surrounding context to make it unique"},"new_string":{"type":"string","description":"replacement text; use an empty string to delete the matched text"},"replace_all":{"type":"boolean","description":"replace every occurrence instead of requiring a unique match (default false)"}},"required":["path","old_string","new_string"]}`)
}

func (t *editTool) Execute(ctx context.Context, args map[string]any) Result {
	path, err := stringArg(args, "path")
	if err != nil {
		return Result{Content: err.Error(), IsError: true}
	}
	oldString, err := stringArg(args, "old_string")
	if err != nil {
		return Result{Content: fmt.Sprintf("argument old_string: %v", err), IsError: true}
	}
	rawNew, ok := args["new_string"]
	if !ok {
		return Result{Content: "missing argument new_string", IsError: true}
	}
	newString, ok := rawNew.(string)
	if !ok {
		return Result{Content: "argument new_string must be a string", IsError: true}
	}
	replaceAll := false
	if raw, ok := args["replace_all"]; ok {
		value, ok := raw.(bool)
		if !ok {
			return Result{Content: "argument replace_all must be a boolean", IsError: true}
		}
		replaceAll = value
	}
	if oldString == newString {
		return Result{Content: "old_string and new_string are identical: nothing to change", IsError: true}
	}

	full, scope, err := t.scopes.Resolve(path)
	if err != nil {
		return Result{Content: err.Error(), IsError: true}
	}
	if !scope.Writable {
		return Result{Content: fmt.Sprintf("edit rejected: %s directory %s is read-only", scope.Label, scope.Dir), IsError: true}
	}

	info, err := os.Lstat(full)
	if os.IsNotExist(err) {
		return Result{Content: fmt.Sprintf("edit failed: %s does not exist (use write to create it)", path), IsError: true}
	}
	if err != nil {
		return Result{Content: fmt.Sprintf("edit failed: stat %q: %v", path, err), IsError: true}
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return Result{Content: fmt.Sprintf("refusing to edit through symlink %q", path), IsError: true}
	}
	if !info.Mode().IsRegular() {
		return Result{Content: fmt.Sprintf("edit failed: %s is not a regular file", path), IsError: true}
	}
	if info.Size() > maxReadBytes {
		return Result{
			Content: fmt.Sprintf("edit failed: %s is %d bytes, larger than the %d byte edit limit; rewrite it with write, or narrow the change with exec", path, info.Size(), maxReadBytes),
			IsError: true,
		}
	}

	data, err := os.ReadFile(full)
	if err != nil {
		return Result{Content: fmt.Sprintf("edit failed: read %q: %v", path, err), IsError: true}
	}
	if !utf8.Valid(data) {
		return Result{Content: fmt.Sprintf("edit failed: %s is not valid UTF-8 text; use exec for binary edits", path), IsError: true}
	}
	content := string(data)

	// 先确认能唯一命中，再谈授权：不要让用户为一个注定失败的替换点确认。
	occurrences := strings.Count(content, oldString)
	if occurrences == 0 {
		return Result{
			Content: fmt.Sprintf("edit failed: old_string not found in %s. Read the file again and copy the exact text, including indentation.", path),
			IsError: true,
		}
	}
	if occurrences > 1 && !replaceAll {
		return Result{
			Content: fmt.Sprintf("edit failed: old_string occurs %d times in %s; add more surrounding context to make it unique, or set replace_all=true", occurrences, path),
			IsError: true,
		}
	}

	if scope.Sensitive {
		// 软件目录里的既有文件：改了会影响 agent 下次启动的行为，一律问人。
		assessment := policy.AssessFile("edit", scope.Target(), policy.CategoryOverwrite,
			[]string{full}, true, fmt.Sprintf("edit existing file %s in %s?", path, scope.Label))
		decision := Authorize(ctx, policy.NewRequest(assessment, assessment.Risk.Summary,
			"scope: "+scope.Dir, fmt.Sprintf("replace %d occurrence(s)", occurrences)))
		if !decision.Allow {
			return Result{
				Content: fmt.Sprintf("edit canceled: modifying %s in %s requires human confirmation (%s). The file was NOT modified.", path, scope.Label, decision.Reason),
				IsError: true,
				Data:    map[string]any{"declined": true, "scope": scope.Label, "path": full, "decided_by": decision.DecidedBy},
			}
		}
	}

	limit := 1
	if replaceAll {
		limit = -1
	}
	updated := strings.Replace(content, oldString, newString, limit)
	if err := os.WriteFile(full, []byte(updated), info.Mode().Perm()); err != nil {
		return Result{Content: fmt.Sprintf("edit failed: write %q: %v", path, err), IsError: true}
	}

	if t.state != nil && sameDir(scope.Dir, t.scopes.Primary().Dir) {
		if rel, err := filepath.Rel(t.scopes.Primary().Dir, full); err == nil {
			t.state.markWritten(rel)
		}
	}

	replaced := 1
	if replaceAll {
		replaced = occurrences
	}
	return Result{
		Content: fmt.Sprintf("edited %s: replaced %d occurrence(s), file is now %d bytes", path, replaced, len(updated)),
		Data:    map[string]any{"path": full, "replaced": replaced, "bytes": len(updated)},
	}
}
