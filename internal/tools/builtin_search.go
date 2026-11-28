package tools

// 查询类内置工具：search。
//
// 为什么不用 exec 里的 grep：沙箱只放行白名单命令，而且 grep 的输出格式不稳定、
// 退出码在无匹配时是 1（容易被当成失败）。search 直接以 Go 实现：
// 结果固定 `path:line: text` 一行一条、有上限、跳过二进制与 .git。

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	maxSearchResults = 200
	maxSearchBytes   = 32 << 10 // 32 KiB：结果整体上限
	maxSearchLine    = 240      // 单行展示上限
)

type searchTool struct{ scopes *Scopes }

func newSearchToolWithScopes(scopes *Scopes) Tool { return &searchTool{scopes: scopes} }

func (*searchTool) Name() string { return "search" }

func (*searchTool) Description() string {
	return "search file contents with a Go regular expression inside the working directory or an accessible software directory, returning matches as \"path:line: text\". Skips .git, binary files and files over 1 MiB; results are capped. Use it to locate code before reading or editing."
}

func (*searchTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"pattern":{"type":"string","description":"Go regular expression to match against each line"},"path":{"type":"string","description":"file or directory to search, relative to the working directory (default .)"},"glob":{"type":"string","description":"only search files whose base name matches this glob, e.g. *.go"},"ignore_case":{"type":"boolean","description":"case-insensitive match (default false)"},"max_results":{"type":"integer","description":"maximum matches to return (default 100, cap 200)"}},"required":["pattern"]}`)
}

func (t *searchTool) Execute(_ context.Context, args map[string]any) Result {
	pattern, err := stringArg(args, "pattern")
	if err != nil {
		return Result{Content: err.Error(), IsError: true}
	}
	target := "."
	if raw, ok := args["path"]; ok {
		value, ok := raw.(string)
		if !ok {
			return Result{Content: "argument path must be a string", IsError: true}
		}
		if strings.TrimSpace(value) != "" {
			target = value
		}
	}
	glob := ""
	if raw, ok := args["glob"]; ok {
		value, ok := raw.(string)
		if !ok {
			return Result{Content: "argument glob must be a string", IsError: true}
		}
		glob = strings.TrimSpace(value)
		if glob != "" {
			if _, err := filepath.Match(glob, "x"); err != nil {
				return Result{Content: fmt.Sprintf("invalid glob %q: %v", glob, err), IsError: true}
			}
		}
	}
	ignoreCase := false
	if raw, ok := args["ignore_case"]; ok {
		value, ok := raw.(bool)
		if !ok {
			return Result{Content: "argument ignore_case must be a boolean", IsError: true}
		}
		ignoreCase = value
	}
	maxResults, err := intArgDefault(args, "max_results", 100)
	if err != nil {
		return Result{Content: err.Error(), IsError: true}
	}
	if maxResults < 1 {
		return Result{Content: "max_results must be >= 1", IsError: true}
	}
	if maxResults > maxSearchResults {
		maxResults = maxSearchResults
	}

	expr := pattern
	if ignoreCase {
		expr = "(?i)" + expr
	}
	re, err := regexp.Compile(expr)
	if err != nil {
		return Result{Content: fmt.Sprintf("invalid pattern: %v", err), IsError: true}
	}

	full, _, err := t.scopes.Resolve(target)
	if err != nil {
		return Result{Content: err.Error(), IsError: true}
	}
	info, err := os.Stat(full)
	if err != nil {
		return Result{Content: fmt.Sprintf("search failed: %v", err), IsError: true}
	}

	var (
		matches []string
		scanned int
		skipped int
		stopped bool
		tooBig  bool
	)
	visit := func(path string) error {
		if len(matches) >= maxResults {
			stopped = true
			return fs.SkipAll
		}
		name := filepath.Base(path)
		if glob != "" {
			if ok, _ := filepath.Match(glob, name); !ok {
				return nil
			}
		}
		fileInfo, err := os.Stat(path)
		if err != nil || !fileInfo.Mode().IsRegular() {
			return nil
		}
		if fileInfo.Size() > maxReadBytes {
			skipped++
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			skipped++
			return nil
		}
		if looksBinary(data) {
			skipped++
			return nil
		}
		scanned++
		rel, err := filepath.Rel(full, path)
		if err != nil {
			rel = path
		}
		for i, line := range strings.Split(string(data), "\n") {
			if !re.MatchString(line) {
				continue
			}
			text := strings.TrimSpace(line)
			if len(text) > maxSearchLine {
				text = text[:maxSearchLine] + "…"
			}
			matches = append(matches, fmt.Sprintf("%s:%d: %s", rel, i+1, text))
			if len(matches) >= maxResults {
				stopped = true
				return fs.SkipAll
			}
		}
		return nil
	}

	if info.IsDir() {
		err = filepath.WalkDir(full, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if entry.IsDir() {
				if entry.Name() == ".git" || entry.Name() == "node_modules" || entry.Name() == "vendor" {
					return fs.SkipDir
				}
				return nil
			}
			return visit(path)
		})
	} else {
		err = visit(full)
	}
	if err != nil && err != fs.SkipAll {
		return Result{Content: fmt.Sprintf("search failed: %v", err), IsError: true}
	}

	if len(matches) == 0 {
		msg := fmt.Sprintf("no matches for %q under %s", pattern, target)
		if skipped > 0 {
			msg += fmt.Sprintf(" (%d file(s) skipped: too large or binary)", skipped)
		}
		return Result{Content: msg, Data: map[string]any{"matches": 0, "files_scanned": scanned}}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "%d match(es) in %d file(s):\n", len(matches), scanned)
	bytesWritten := b.Len()
	for _, match := range matches {
		if bytesWritten+len(match)+1 > maxSearchBytes {
			tooBig = true
			break
		}
		b.WriteString(match)
		b.WriteString("\n")
		bytesWritten += len(match) + 1
	}
	if stopped {
		fmt.Fprintf(&b, "...[stopped at %d matches; narrow the pattern or path]\n", maxResults)
	}
	if tooBig {
		b.WriteString("...[output truncated at 32 KiB]\n")
	}

	return Result{
		Content: b.String(),
		Data: map[string]any{
			"matches":       len(matches),
			"files_scanned": scanned,
			"skipped":       skipped,
			"truncated":     stopped || tooBig,
		},
	}
}

// looksBinary 用前 512 字节是否含 NUL 判断二进制（与 git 的启发式一致）。
func looksBinary(data []byte) bool {
	limit := len(data)
	if limit > 512 {
		limit = 512
	}
	for _, b := range data[:limit] {
		if b == 0 {
			return true
		}
	}
	return false
}
