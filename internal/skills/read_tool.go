package skills

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/zouyilin0911/agent-harness/internal/tools"
)

// maxSkillDocBytes 是单次 read_skill 的输出上限；超出部分截断并标注。
const maxSkillDocBytes = 256 * 1024

// readSkillTool 让模型读取已安装技能的文档（默认 SKILL.md）。
//
// 文件类内置工具被限制在工作目录内，而技能装在 ~/.ai_agent/skills，
// 所以必须有这么一个只读入口，否则"装了但读不到"。
type readSkillTool struct {
	catalog *Catalog
}

// NewReadSkillTool 创建 read_skill 工具。
func NewReadSkillTool(catalog *Catalog) tools.Tool { return &readSkillTool{catalog: catalog} }

func (*readSkillTool) Name() string { return "read_skill" }

func (*readSkillTool) Description() string {
	return "read an installed skill's documentation (SKILL.md by default) before using that skill; pass file to read other files inside the skill directory."
}

func (*readSkillTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{` +
		`"name":{"type":"string","description":"installed skill name, as listed in the installed skills section"},` +
		`"file":{"type":"string","description":"file path relative to the skill directory, defaults to SKILL.md"}},` +
		`"required":["name"]}`)
}

func (t *readSkillTool) Execute(_ context.Context, args map[string]any) tools.Result {
	name, err := requiredString(args, "name")
	if err != nil {
		return tools.Result{Content: "read_skill: " + err.Error(), IsError: true}
	}
	file := "SKILL.md"
	if raw, ok := args["file"]; ok {
		value, ok := raw.(string)
		if !ok {
			return tools.Result{Content: "read_skill: argument file must be a string", IsError: true}
		}
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			file = trimmed
		}
	}

	skill, ok := t.catalog.Lookup(name)
	if !ok {
		return tools.Result{
			Content: fmt.Sprintf("read_skill: skill %q is not installed or not loaded; available: %s", name, availableNames(t.catalog)),
			IsError: true,
		}
	}

	path, err := resolveWithin(skill.Dir, filepath.FromSlash(file))
	if err != nil {
		return tools.Result{Content: "read_skill: " + err.Error(), IsError: true}
	}
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return tools.Result{
				Content: fmt.Sprintf("read_skill: %q has no %s; files: %s", name, file, listSkillFiles(skill.Dir)),
				IsError: true,
			}
		}
		return tools.Result{Content: fmt.Sprintf("read_skill: stat %q failed: %v", file, err), IsError: true}
	}
	if info.IsDir() {
		return tools.Result{Content: fmt.Sprintf("read_skill: %q is a directory, pass a file path", file), IsError: true}
	}
	if info.Size() > maxSkillDocBytes {
		return t.readTruncated(path, name, file, info.Size())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return tools.Result{Content: fmt.Sprintf("read_skill: read %q failed: %v", file, err), IsError: true}
	}
	return fileResult(data, name, file)
}

func (t *readSkillTool) readTruncated(path, name, file string, size int64) tools.Result {
	handle, err := os.Open(path)
	if err != nil {
		return tools.Result{Content: fmt.Sprintf("read_skill: open %q failed: %v", file, err), IsError: true}
	}
	defer handle.Close()
	buf := make([]byte, maxSkillDocBytes)
	n, err := handle.Read(buf)
	if err != nil && n == 0 {
		return tools.Result{Content: fmt.Sprintf("read_skill: read %q failed: %v", file, err), IsError: true}
	}
	result := fileResult(buf[:n], name, file)
	result.Truncated = true
	result.Content += fmt.Sprintf("\n\n[truncated: showing first %d of %d bytes]", n, size)
	return result
}

func fileResult(data []byte, name, file string) tools.Result {
	// 技能目录里可能混着二进制（比如示例图片），明确拒绝而不是让模型读乱码。
	if !utf8.Valid(data) {
		return tools.Result{
			Content: fmt.Sprintf("read_skill: %s in %q is not valid UTF-8 text", file, name),
			IsError: true,
		}
	}
	content := string(data)
	if strings.TrimSpace(content) == "" {
		content = "(empty file)"
	}
	return tools.Result{
		Content: content,
		Data:    map[string]any{"skill": name, "file": file, "bytes": len(data)},
	}
}

func availableNames(catalog *Catalog) string {
	names := catalog.Names()
	if len(names) == 0 {
		return "(none)"
	}
	return strings.Join(names, ", ")
}

func listSkillFiles(dir string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "(unreadable)"
	}
	var names []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	if len(names) == 0 {
		return "(none)"
	}
	return strings.Join(names, ", ")
}
