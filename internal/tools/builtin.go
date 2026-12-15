package tools

// Package tools 定义工具接口、注册表与内置工具。
//
// 分层：本包只放「契约 + 内置工具 + 路径作用域」；风险与授权在 internal/policy，
// 记忆工具在 internal/memory（实现 Tool 接口），能力提供方（skills / mcp）在各自包。
import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/zouyilin0911/agent-harness/internal/sandbox"
)

const (
	maxReadBytes = 1 << 20 // 1 MiB：单次 read / edit 的字节上限
	maxReadLines = 2000    // read 默认返回的最大行数：按行分页，避免一次灌满窗口
)

// turnState 是本轮对话的共享状态，串起 write 与 exec：
// agent 本轮写出的文件，在执行引用到它的命令前必须人工确认。
// 每轮由 REPL 通过 Resettable.Reset 清空，不跨轮累积。
type turnState struct {
	mu           sync.Mutex
	written      map[string]struct{} // 相对工作区的 POSIX 路径
	declinedExec map[string]struct{}
}

func newTurnState() *turnState {
	return &turnState{
		written:      make(map[string]struct{}),
		declinedExec: make(map[string]struct{}),
	}
}

func (s *turnState) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.written = make(map[string]struct{})
	s.declinedExec = make(map[string]struct{})
}

func (s *turnState) markWritten(rel string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.written[filepath.ToSlash(filepath.Clean(rel))] = struct{}{}
}

// mentionsWritten 返回命令引用到的、本轮由 agent 写出的文件路径。
func (s *turnState) mentionsWritten(command string) []string {
	norm := filepath.ToSlash(command)
	s.mu.Lock()
	defer s.mu.Unlock()
	var hits []string
	for rel := range s.written {
		candidates := []string{rel, path.Base(rel)}
		// 目录形式（go run ./wxcheck）也要覆盖；太短的目录名容易误报，跳过。
		if dir := path.Dir(rel); dir != "." && len(dir) >= 4 {
			candidates = append(candidates, dir)
		}
		for _, c := range candidates {
			if strings.Contains(norm, c) {
				hits = append(hits, rel)
				break
			}
		}
	}
	sort.Strings(hits)
	return hits
}

func (s *turnState) isDeclinedExec(command string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.declinedExec[command]
	return ok
}

func (s *turnState) markDeclinedExec(command string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.declinedExec[command] = struct{}{}
}

// NewBuiltinSet 返回内置工具：read / write / list / move /
// delete / exec / finish。
// 文件类工具被限制在工作区内；delete 与"执行本轮写出的程序"都要求人工确认
// （见 tools.Approver）；exec 通过 runner 执行。
func NewBuiltinSet(root string, runner sandbox.Runner) []Tool {
	return NewBuiltinSetWithScopes(root, nil, runner)
}

// NewBuiltinSetWithScopes 同 NewBuiltinSet，但额外放行软件自己的运行目录
// （技能目录 / 记忆目录 / 数据目录）：
//   - 这些目录里的**读**不受工作区限制，写要按 Scope.Writable 判断；
//   - Sensitive 的目录覆盖已有文件 / 移动 / 删除都要人工确认，非交互模式 fail closed。
func NewBuiltinSetWithScopes(workDir string, extra []Scope, runner sandbox.Runner) []Tool {
	scopes, err := NewScopes(workDir, extra...)
	if err != nil {
		scopes = mustScopes(workDir)
	}
	state := newTurnState()
	return []Tool{
		newReadToolWithScopes(scopes),
		newWriteToolWithScopes(scopes, state),
		newEditToolWithScopes(scopes, state),
		newListToolWithScopes(scopes),
		newSearchToolWithScopes(scopes),
		newMoveToolWithScopes(scopes),
		newDeleteToolWithScopes(scopes),
		newExecToolWithScope(runner, state, scopes.Primary().Label),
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

// intArgDefault 取一个可选整数参数；缺省时返回 def。
func intArgDefault(args map[string]any, key string, def int) (int, error) {
	raw, ok := args[key]
	if !ok || raw == nil {
		return def, nil
	}
	switch value := raw.(type) {
	case float64:
		return int(value), nil
	case int:
		return value, nil
	case json.Number:
		parsed, err := value.Int64()
		if err != nil {
			return 0, fmt.Errorf("argument %s must be an integer", key)
		}
		return int(parsed), nil
	default:
		return 0, fmt.Errorf("argument %s must be an integer", key)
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
