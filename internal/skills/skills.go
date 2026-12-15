// Package skills 加载并包装“自学习工具”：一个目录 = tool.json + 入口脚本 + SKILL.md。
//
// 安全边界：参数只通过 stdin JSON 传入，入口走 argv 执行，绝不拼接 shell 字符串。
package skills

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/zouyilin0911/agent-harness/internal/logx"
	"github.com/zouyilin0911/agent-harness/internal/sandbox"
	"github.com/zouyilin0911/agent-harness/internal/tools"
)

const (
	defaultTimeoutSeconds = 20
	maxTimeoutSeconds     = 60
	defaultMaxOutput      = 8 * 1024
)

var (
	namePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{1,40}$`)

	allowedEntryCommands = map[string]bool{
		"python3": true,
		"node":    true,
	}
	forbiddenEntryTokens = map[string]bool{
		"-c":   true,
		"rm":   true,
		"curl": true,
		"wget": true,
	}
)

// Manifest 是 tool.json 的结构。
type Manifest struct {
	Name           string          `json:"name"`
	Version        int             `json:"version"`
	Status         string          `json:"status"`
	Description    string          `json:"description"`
	Parameters     json.RawMessage `json:"parameters"`
	Entry          []string        `json:"entry"`
	TimeoutSeconds int             `json:"timeout_seconds"`
	CreatedBy      string          `json:"created_by"`
}

// Skill 是加载后的 learned tool，实现 tools.Tool。
type Skill struct {
	Dir      string
	Manifest Manifest
	workDir  string
	entry    []string
	runner   sandbox.ArgvRunner
}

// NewSkill 创建 Skill；workDir 是当前 run 的工作目录，runner 为 nil 时使用默认 LocalRunner。
func NewSkill(dir, workDir string, manifest Manifest, runner sandbox.ArgvRunner) *Skill {
	entry, err := resolveEntry(dir, manifest.Entry)
	if err != nil {
		entry = append([]string(nil), manifest.Entry...)
	}
	return &Skill{Dir: dir, Manifest: manifest, workDir: workDir, entry: entry, runner: runner}
}

// Name 实现 tools.Tool。
func (s *Skill) Name() string { return s.Manifest.Name }

// Description 实现 tools.Tool。
func (s *Skill) Description() string { return s.Manifest.Description }

// Parameters 实现 tools.Tool。
func (s *Skill) Parameters() json.RawMessage { return s.Manifest.Parameters }

// Execute 实现 tools.Tool：参数 JSON 经 stdin 传入，入口以 argv 执行。
func (s *Skill) Execute(ctx context.Context, args map[string]any) tools.Result {
	stdin, err := json.Marshal(args)
	if err != nil {
		return tools.Result{Content: fmt.Sprintf("skills: encode arguments failed: %v", err), IsError: true}
	}
	runner := s.runner
	if runner == nil {
		runner = defaultArgvRunner()
	}
	if runner == nil {
		return tools.Result{Content: "skills: no sandbox runner available", IsError: true}
	}
	timeout := skillTimeout(s.Manifest)
	result, err := runner.RunArgv(ctx, s.entry, stdin, s.workDir, timeout)
	if err != nil {
		return tools.Result{
			Content: err.Error(),
			IsError: true,
			Data:    map[string]any{"skill": s.Manifest.Name, "dir": s.Dir},
		}
	}
	if result.ExitCode != 0 {
		content := fmt.Sprintf("exit code %d", result.ExitCode)
		if stdout := strings.TrimSpace(result.Stdout); stdout != "" {
			content += "\nstdout: " + stdout
		}
		if stderr := strings.TrimSpace(result.Stderr); stderr != "" {
			content += "\nstderr: " + stderr
		}
		return tools.Result{
			Content:   content,
			IsError:   true,
			Truncated: result.Truncated,
			Data:      map[string]any{"skill": s.Manifest.Name, "dir": s.Dir, "exit_code": result.ExitCode},
		}
	}
	content := result.Stdout
	if strings.TrimSpace(content) == "" {
		content = "(no output)"
	}
	return tools.Result{
		Content:   content,
		Truncated: result.Truncated,
		Data:      map[string]any{"skill": s.Manifest.Name, "dir": s.Dir, "exit_code": result.ExitCode},
	}
}

// LoadDir 扫描 dir/*/tool.json，只加载 validated / trusted；draft 记日志后跳过。
// workDir 是当前 run 的工作目录，Execute 时会作为子进程 cwd。
func LoadDir(dir string, workDir string) ([]*Skill, error) {
	return LoadDirWithRunner(dir, workDir, nil)
}

// LoadDirWithRunner 同 LoadDir，但允许注入 ArgvRunner（主程序复用同一个沙箱）。
func LoadDirWithRunner(dir string, workDir string, runner sandbox.ArgvRunner) ([]*Skill, error) {
	return loadDir(dir, workDir, runner, true)
}

// loadDir 是加载实现；strict 为 false 时，单个坏技能只记日志跳过，不打断启动
// （用户手动塞进安装目录的技能可能来自任意来源，不该让整个 harness 起不来）。
func loadDir(dir string, workDir string, runner sandbox.ArgvRunner, strict bool) ([]*Skill, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("skills: read directory %q failed: %w", dir, err)
	}

	var loaded []*Skill
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		skillDir := filepath.Join(dir, entry.Name())
		manifestPath := filepath.Join(skillDir, "tool.json")
		data, err := os.ReadFile(manifestPath)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			if strict {
				return nil, fmt.Errorf("skills: read %q failed: %w", manifestPath, err)
			}
			logx.Errorf(context.Background(), "skills: skipping %q: read tool.json failed: %v", skillDir, err)
			continue
		}
		var manifest Manifest
		if err := json.Unmarshal(data, &manifest); err != nil {
			if strict {
				return nil, fmt.Errorf("skills: parse %q failed: %w", manifestPath, err)
			}
			logx.Errorf(context.Background(), "skills: skipping %q: parse tool.json failed: %v", skillDir, err)
			continue
		}
		if err := validateSkill(skillDir, manifest); err != nil {
			if strict {
				return nil, fmt.Errorf("skills: invalid %q: %w", skillDir, err)
			}
			logx.Errorf(context.Background(), "skills: skipping invalid skill %q: %v", skillDir, err)
			continue
		}
		switch manifest.Status {
		case "validated", "trusted":
			entry, err := resolveEntry(skillDir, manifest.Entry)
			if err != nil {
				return nil, fmt.Errorf("skills: resolve entry for %q failed: %w", skillDir, err)
			}
			loaded = append(loaded, &Skill{
				Dir:      skillDir,
				Manifest: manifest,
				workDir:  workDir,
				entry:    entry,
				runner:   runner,
			})
		default:
			logx.Infof(context.Background(), "skills: skipping tool %q with status %q", manifest.Name, manifest.Status)
		}
	}
	return loaded, nil
}

func validateSkill(dir string, manifest Manifest) error {
	if !namePattern.MatchString(manifest.Name) {
		return fmt.Errorf("name %q does not match %s", manifest.Name, namePattern.String())
	}
	switch manifest.Status {
	case "draft", "validated", "trusted", "deprecated":
	default:
		return fmt.Errorf("status %q is not one of draft, validated, trusted, deprecated", manifest.Status)
	}
	if len(manifest.Entry) == 0 {
		return errors.New("entry must not be empty")
	}
	base := filepath.Base(manifest.Entry[0])
	if !allowedEntryCommands[base] {
		return fmt.Errorf("entry command %q is not in whitelist [python3 node]", base)
	}
	for _, token := range manifest.Entry {
		if forbiddenEntryTokens[token] {
			return fmt.Errorf("entry contains forbidden token %q", token)
		}
	}
	if err := validateParameters(manifest.Parameters); err != nil {
		return err
	}
	if len(manifest.Entry) < 2 {
		return errors.New("entry must contain a script path")
	}
	script, err := resolveWithin(dir, manifest.Entry[1])
	if err != nil {
		return err
	}
	info, err := os.Stat(script)
	if err != nil {
		return fmt.Errorf("entry script %q is not accessible: %w", manifest.Entry[1], err)
	}
	if info.IsDir() {
		return fmt.Errorf("entry script %q is a directory", manifest.Entry[1])
	}
	return nil
}

func validateParameters(raw json.RawMessage) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return errors.New("parameters must be a JSON object")
	}
	var value any
	if err := json.Unmarshal(trimmed, &value); err != nil {
		return fmt.Errorf("parameters must be valid JSON: %w", err)
	}
	if _, ok := value.(map[string]any); !ok {
		return errors.New("parameters must be a JSON object")
	}
	return nil
}

func resolveWithin(root, relative string) (string, error) {
	if filepath.IsAbs(relative) {
		return "", fmt.Errorf("entry path %q must be relative to the skill directory", relative)
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("resolve skill directory failed: %w", err)
	}
	target := filepath.Join(rootAbs, filepath.Clean(relative))
	rel, err := filepath.Rel(rootAbs, target)
	if err != nil {
		return "", fmt.Errorf("resolve entry path failed: %w", err)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("entry path %q escapes skill directory", relative)
	}
	return target, nil
}

// resolveEntry 保持 entry[0] 不变，把 entry[1:] 中真实存在于 skill 目录内的文件解析成绝对路径。
func resolveEntry(skillDir string, entry []string) ([]string, error) {
	out := append([]string(nil), entry...)
	for i := 1; i < len(out); i++ {
		if out[i] == "" || strings.HasPrefix(out[i], "-") || filepath.IsAbs(out[i]) {
			continue
		}
		candidate, err := resolveWithin(skillDir, out[i])
		if err != nil {
			continue
		}
		info, err := os.Stat(candidate)
		if err == nil && !info.IsDir() {
			out[i] = candidate
		}
	}
	return out, nil
}

func skillTimeout(manifest Manifest) time.Duration {
	seconds := manifest.TimeoutSeconds
	if seconds <= 0 {
		seconds = defaultTimeoutSeconds
	}
	if seconds > maxTimeoutSeconds {
		seconds = maxTimeoutSeconds
	}
	return time.Duration(seconds) * time.Second
}

func defaultArgvRunner() sandbox.ArgvRunner {
	policy := sandbox.DefaultPolicy()
	policy.WorkDir = "."
	policy.MaxOutputBytes = defaultMaxOutput
	runner, err := sandbox.NewLocalRunner(policy)
	if err != nil {
		return nil
	}
	return runner
}

// createTool 是 create_tool 内置工具的实现。
type createTool struct {
	skillsDir string
	runner    sandbox.ArgvRunner
	createdBy string
}

// NewCreateTool 创建 create_tool；runner 为 nil 时使用默认 LocalRunner。
func NewCreateTool(skillsDir string, runner sandbox.ArgvRunner, createdBy string) tools.Tool {
	return &createTool{skillsDir: skillsDir, runner: runner, createdBy: createdBy}
}

func (*createTool) Name() string { return "create_tool" }
func (*createTool) Description() string {
	return "create a learned tool from a script, run a smoke test, and mark it validated when the smoke test passes."
}
func (*createTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"name":{"type":"string","description":"tool name matching ^[a-z][a-z0-9_]{1,40}$"},"description":{"type":"string","description":"short tool description"},"parameters":{"type":"string","description":"JSON Schema object as a string"},"source":{"type":"string","description":"script source code"},"sample_args":{"type":"string","description":"sample arguments JSON object as a string"},"language":{"type":"string","description":"python3 or node, defaults to python3"}},"required":["name","description","parameters","source","sample_args"]}`)
}

func (t *createTool) Execute(ctx context.Context, args map[string]any) tools.Result {
	name, err := requiredString(args, "name")
	if err != nil {
		return failed(err.Error())
	}
	description, err := requiredString(args, "description")
	if err != nil {
		return failed(err.Error())
	}
	parameters, err := requiredString(args, "parameters")
	if err != nil {
		return failed(err.Error())
	}
	source, err := requiredString(args, "source")
	if err != nil {
		return failed(err.Error())
	}
	sampleArgs, err := requiredString(args, "sample_args")
	if err != nil {
		return failed(err.Error())
	}
	language := "python3"
	if raw, ok := args["language"]; ok {
		s, ok := raw.(string)
		if !ok {
			return failed("argument language must be a string")
		}
		if strings.TrimSpace(s) != "" {
			language = s
		}
	}

	if !namePattern.MatchString(name) {
		return failed(fmt.Sprintf("name %q does not match %s", name, namePattern.String()))
	}
	var parametersValue any
	if err := json.Unmarshal([]byte(parameters), &parametersValue); err != nil {
		return failed(fmt.Sprintf("parameters must be valid JSON: %v", err))
	}
	if _, ok := parametersValue.(map[string]any); !ok {
		return failed("parameters must be a JSON object")
	}
	var sampleValue any
	if err := json.Unmarshal([]byte(sampleArgs), &sampleValue); err != nil {
		return failed(fmt.Sprintf("sample_args must be valid JSON: %v", err))
	}
	if _, ok := sampleValue.(map[string]any); !ok {
		return failed("sample_args must be a JSON object")
	}

	var scriptName string
	switch language {
	case "python3":
		scriptName = "main.py"
	case "node":
		scriptName = "main.js"
	default:
		return failed(fmt.Sprintf("language %q is not supported; use python3 or node", language))
	}

	skillsRoot, err := filepath.Abs(t.skillsDir)
	if err != nil {
		return failed(fmt.Sprintf("resolve skills directory failed: %v", err))
	}
	targetDir := filepath.Join(skillsRoot, name)
	if _, err := os.Stat(filepath.Join(targetDir, "tool.json")); err == nil {
		return failed(fmt.Sprintf("tool %q already exists", name))
	} else if !errors.Is(err, os.ErrNotExist) {
		return failed(fmt.Sprintf("stat tool directory failed: %v", err))
	}
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		return failed(fmt.Sprintf("create tool directory failed: %v", err))
	}

	manifest := Manifest{
		Name:           name,
		Version:        1,
		Status:         "draft",
		Description:    description,
		Parameters:     json.RawMessage(parameters),
		Entry:          []string{language, scriptName},
		TimeoutSeconds: defaultTimeoutSeconds,
		CreatedBy:      t.createdBy,
	}
	files := []string{"tool.json", scriptName, "SKILL.md"}
	if err := writeManifest(targetDir, manifest); err != nil {
		return failed(err.Error())
	}
	if err := os.WriteFile(filepath.Join(targetDir, scriptName), []byte(source), 0o644); err != nil {
		return failed(fmt.Sprintf("write script failed: %v", err))
	}
	if err := os.WriteFile(filepath.Join(targetDir, "SKILL.md"), []byte(skillDoc(manifest, sampleArgs)), 0o644); err != nil {
		return failed(fmt.Sprintf("write SKILL.md failed: %v", err))
	}

	if err := validateSkill(targetDir, manifest); err != nil {
		return tools.Result{
			Content: fmt.Sprintf("created as draft; static check failed: %v\nfiles: %s\nstatus: draft", err, strings.Join(files, ", ")),
			IsError: true,
			Data:    map[string]any{"name": name, "status": "draft", "files": files},
		}
	}

	runner := t.runner
	if runner == nil {
		runner = defaultArgvRunner()
	}
	if runner == nil {
		return failed("no sandbox runner available")
	}
	smoke, err := runner.RunArgv(ctx, manifest.Entry, []byte(sampleArgs), targetDir, skillTimeout(manifest))
	if err != nil {
		return tools.Result{
			Content: fmt.Sprintf("created as draft; smoke test failed: %v\nfiles: %s\nstatus: draft", err, strings.Join(files, ", ")),
			IsError: true,
			Data:    map[string]any{"name": name, "status": "draft", "files": files},
		}
	}
	if smoke.ExitCode != 0 || strings.TrimSpace(smoke.Stdout) == "" {
		detail := fmt.Sprintf("exit code %d", smoke.ExitCode)
		if stderr := strings.TrimSpace(smoke.Stderr); stderr != "" {
			detail += ", stderr: " + stderr
		}
		return tools.Result{
			Content: fmt.Sprintf("created as draft; smoke test failed: %s\nfiles: %s\nsmoke output: %s\nstatus: draft", detail, strings.Join(files, ", "), strings.TrimSpace(smoke.Stdout)),
			IsError: true,
			Data:    map[string]any{"name": name, "status": "draft", "files": files},
		}
	}

	manifest.Status = "validated"
	if err := writeManifest(targetDir, manifest); err != nil {
		return failed(err.Error())
	}
	smokeSummary := strings.TrimSpace(smoke.Stdout)
	return tools.Result{
		Content: fmt.Sprintf("created as validated; will be available as %s after reload/next run\nfiles: %s\nsmoke output: %s\nstatus: validated", name, strings.Join(files, ", "), smokeSummary),
		Data: map[string]any{
			"name":    name,
			"status":  "validated",
			"files":   files,
			"smoke":   smokeSummary,
			"dir":     targetDir,
			"version": manifest.Version,
		},
	}
}

func writeManifest(dir string, manifest Manifest) error {
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return fmt.Errorf("encode tool.json failed: %w", err)
	}
	data = append(data, '\n')
	if err := os.WriteFile(filepath.Join(dir, "tool.json"), data, 0o644); err != nil {
		return fmt.Errorf("write tool.json failed: %w", err)
	}
	return nil
}

func skillDoc(manifest Manifest, sampleArgs string) string {
	return fmt.Sprintf("# %s\n\n%s\n\n## parameters\n\n```json\n%s\n```\n\n## example\n\n```json\n{\"name\":%q,\"arguments\":%s}\n```\n",
		manifest.Name, manifest.Description, manifest.Parameters, manifest.Name, sampleArgs)
}

func requiredString(args map[string]any, key string) (string, error) {
	raw, ok := args[key]
	if !ok {
		return "", fmt.Errorf("missing argument %s", key)
	}
	value, ok := raw.(string)
	if !ok {
		return "", fmt.Errorf("argument %s must be a string", key)
	}
	if strings.TrimSpace(value) == "" {
		return "", fmt.Errorf("argument %s must not be empty", key)
	}
	return value, nil
}

func failed(message string) tools.Result {
	return tools.Result{Content: message, IsError: true}
}
