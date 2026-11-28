// Package sandbox 提供受约束的本地命令执行能力。
//
// v0 仅做“白名单 + 超时 + 输出截断 + 进程组强杀”，不提供容器级隔离。
package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

// Policy 是命令执行策略。
type Policy struct {
	// AllowedCommands 只作用于字符串入口 Run（会经过 sh -c）。
	// 这里刻意不含任何 shell 与解释器：一旦允许 sh，`sh -c "rm -rf x"` 就能绕过元字符检查。
	AllowedCommands []string `json:"allowed_commands"`
	// ArgvAllowedCommands 只作用于 argv 入口 RunArgv（不经 shell），给 learned tool 用。
	// 同样不含 sh：脚本必须是 python3/node 这类解释器，避免把 shell 语义带回来。
	ArgvAllowedCommands []string      `json:"argv_allowed_commands"`
	Timeout             time.Duration `json:"timeout"`
	MaxOutputBytes      int           `json:"max_output_bytes"`
	WorkDir             string        `json:"work_dir"`
}

// shellCommands 是无论白名单怎么配都不允许通过字符串入口执行的 shell。
const shellCommands = "sh bash zsh dash ksh"

// DefaultPolicy 返回默认策略：常用命令、30s 超时、stdout/stderr 各 8KB。
//
// 注意：LocalRunner 只是“减少误操作”的本地进程执行器，不是安全边界。
// go 与 git 仍然能读文件、执行代码；真正的隔离依赖 B 档 microsandbox/Docker。
func DefaultPolicy() Policy {
	return Policy{
		AllowedCommands:     []string{"go", "git", "echo", "pwd", "gofmt"},
		ArgvAllowedCommands: []string{"python3", "node"},
		Timeout:             30 * time.Second,
		MaxOutputBytes:      8 * 1024,
		WorkDir:             ".",
	}
}

// Validate 校验策略。
func (p Policy) Validate() error {
	if len(p.AllowedCommands) == 0 {
		return errors.New("sandbox: command whitelist must not be empty")
	}
	if p.Timeout <= 0 {
		return errors.New("sandbox: timeout must be greater than 0")
	}
	if p.MaxOutputBytes <= 0 {
		return errors.New("sandbox: output limit must be greater than 0")
	}
	return nil
}

// Result 是一次命令执行结果。
type Result struct {
	Command   string        `json:"command"`
	Stdout    string        `json:"stdout"`
	Stderr    string        `json:"stderr"`
	ExitCode  int           `json:"exit_code"`
	Truncated bool          `json:"truncated"`
	Duration  time.Duration `json:"duration"`
}

// Runner 是可替换的命令执行器。
type Runner interface {
	Run(ctx context.Context, command string) (Result, error)
}

// ArgvRunner 是不经 shell 的 argv 执行器，供 learned tool 使用。
// stdin 会被原样写入子进程，参数不参与任何 shell 解析。
type ArgvRunner interface {
	RunArgv(ctx context.Context, argv []string, stdin []byte, workDir string, timeout time.Duration) (Result, error)
}

// LocalRunner 使用 sh -c 在本地执行命令（受白名单与元字符校验约束）。
type LocalRunner struct {
	policy Policy
}

// NewLocalRunner 创建执行器并校验策略。
func NewLocalRunner(p Policy) (*LocalRunner, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	return &LocalRunner{policy: p}, nil
}

// Policy 返回策略副本。
func (r *LocalRunner) Policy() Policy { return r.policy }

// forbiddenShellChars 是 v0 禁止出现在命令里的 shell 元字符。
//
// 为什么需要它：白名单只能校验"第一个词"，而 `bash -c` 会把整串当脚本执行，
// 于是 `ls; rm -rf ~`、`ls && curl evil` 都能绕过白名单。
// v0 的做法是直接禁止元字符（管道/重定向/命令串联/变量展开/子 shell），
// 需要这些能力时由上层工具（write 等）显式完成，而不是放开 shell。
const forbiddenShellChars = ";&|<>$`(){}\\\n\r"

func validateCommand(command string) error {
	if i := strings.IndexAny(command, forbiddenShellChars); i >= 0 {
		return fmt.Errorf("sandbox: command contains forbidden shell metacharacter %q at offset %d; v0 only supports a single simple command", command[i], i)
	}
	return nil
}

// Run 执行命令。非白名单、超时、取消、启动失败返回 error；
// 命令正常执行但退出码非 0 时返回 Result 且 error=nil。
func (r *LocalRunner) Run(ctx context.Context, command string) (Result, error) {
	command = strings.TrimSpace(command)
	result := Result{Command: command}
	if err := checkStringCommand(r.policy, command); err != nil {
		return result, err
	}

	workDir := r.policy.WorkDir
	return runProcess(ctx, r.policy.Timeout, r.policy.MaxOutputBytes, command, func(runCtx context.Context) *exec.Cmd {
		c := exec.CommandContext(runCtx, "sh", "-c", command)
		if workDir != "" {
			c.Dir = workDir
		}
		applyGitEnv(c, workDir)
		return c
	})
}

// RunArgv 直接执行 argv（不经 sh -c），stdin 原样传给子进程。
// 与 Run 相同：白名单、超时、进程组强杀、stdout/stderr 截断。
func (r *LocalRunner) RunArgv(ctx context.Context, argv []string, stdin []byte, workDir string, timeout time.Duration) (Result, error) {
	if len(argv) == 0 || strings.TrimSpace(argv[0]) == "" {
		return Result{}, errors.New("sandbox: argv must not be empty")
	}
	command := strings.Join(argv, " ")
	result := Result{Command: command}
	if err := checkArgvCommand(r.policy, argv); err != nil {
		return result, err
	}
	if timeout <= 0 {
		timeout = r.policy.Timeout
	}

	effectiveWorkDir := workDir
	if effectiveWorkDir == "" {
		effectiveWorkDir = r.policy.WorkDir
	}
	return runProcess(ctx, timeout, r.policy.MaxOutputBytes, command, func(runCtx context.Context) *exec.Cmd {
		c := exec.CommandContext(runCtx, argv[0], argv[1:]...)
		if effectiveWorkDir != "" {
			c.Dir = effectiveWorkDir
		}
		applyGitEnv(c, effectiveWorkDir)
		if stdin != nil {
			c.Stdin = bytes.NewReader(stdin)
		}
		return c
	})
}

// applyGitEnv 阻止 git 向上发现仓库，并禁止交互式凭据提示。
func applyGitEnv(cmd *exec.Cmd, workDir string) {
	if cmd.Env == nil {
		cmd.Env = os.Environ()
	}
	if workDir == "" {
		workDir = "."
	}
	if abs, err := filepath.Abs(workDir); err == nil {
		cmd.Env = append(cmd.Env, "GIT_CEILING_DIRECTORIES="+filepath.Dir(abs))
	}
	cmd.Env = append(cmd.Env, "GIT_TERMINAL_PROMPT=0")
}

// checkStringCommand 是字符串入口的统一校验，local 与 jail 两个后端共用。
//
// 顺序有讲究：先拒元字符，再拒带路径的命令名，再拒 shell，最后查白名单——
// 这样报错总是说"最具体的那条违规"，而不是笼统的 not in whitelist。
func checkStringCommand(p Policy, command string) error {
	if command == "" {
		return errors.New("sandbox: command must not be empty")
	}
	if err := validateCommand(command); err != nil {
		return err
	}
	first := strings.Fields(command)[0]
	// 首词必须是裸命令名：禁止 ./go、/usr/bin/go 之类通过 base 匹配绕过白名单。
	if strings.ContainsAny(first, `/\`) || first != filepath.Base(first) {
		return fmt.Errorf("sandbox: command path %q is not allowed; use a bare command name", first)
	}
	base := filepath.Base(first)
	// 字符串入口永不接受 shell：否则 `sh -c "rm -rf x"` 不含元字符，能直接绕过白名单。
	if isShell(base) {
		return fmt.Errorf("sandbox: shell %q is not allowed on the string entrypoint, write a script and use an argv tool instead", base)
	}
	if !allowedCommandName(p, base) {
		return fmt.Errorf("sandbox: command %q is not in whitelist %v", base, p.AllowedCommands)
	}
	return nil
}

// checkArgvCommand 是 argv 入口的统一校验，local 与 jail 两个后端共用。
func checkArgvCommand(p Policy, argv []string) error {
	if len(argv) == 0 || strings.TrimSpace(argv[0]) == "" {
		return errors.New("sandbox: argv must not be empty")
	}
	base := filepath.Base(argv[0])
	if isShell(base) {
		return fmt.Errorf("sandbox: shell %q is not allowed on the argv entrypoint, ship a script instead", base)
	}
	for _, a := range argv[1:] {
		// 解释器的 -c/-e 等价于"执行一段代码"，绕过了 entry 的白名单语义。
		if a == "-c" || a == "-e" {
			return fmt.Errorf("sandbox: flag %q is not allowed in argv entrypoint", a)
		}
	}
	if !allowedArgvName(p, base) {
		return fmt.Errorf("sandbox: command %q is not in argv whitelist %v", base, p.ArgvAllowedCommands)
	}
	return nil
}

func allowedCommandName(p Policy, name string) bool {
	for _, allowed := range p.AllowedCommands {
		if name == allowed {
			return true
		}
	}
	return false
}

func allowedArgvName(p Policy, name string) bool {
	list := p.ArgvAllowedCommands
	if len(list) == 0 {
		list = p.AllowedCommands
	}
	for _, allowed := range list {
		if name == allowed {
			return true
		}
	}
	return false
}

// isShell 判断是否 shell 解释器。
func isShell(base string) bool {
	for _, s := range strings.Fields(shellCommands) {
		if base == s {
			return true
		}
	}
	return false
}

// truncateUTF8 按字节上限截断，保证不切断 UTF-8 字符。
func truncateUTF8(s string, max int) (string, bool) {
	if max <= 0 || len(s) <= max {
		return s, false
	}
	cut := max
	for cut > 0 && !utf8.ValidString(s[:cut]) {
		cut--
	}
	return s[:cut] + "\n...[output truncated]", true
}
