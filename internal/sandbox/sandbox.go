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
	"syscall"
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
// 需要这些能力时由上层工具（write_file 等）显式完成，而不是放开 shell。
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
	if command == "" {
		return result, errors.New("sandbox: command must not be empty")
	}
	if err := validateCommand(command); err != nil {
		return result, err
	}
	first := strings.Fields(command)[0]
	// 首词必须是裸命令名：禁止 ./go、/usr/bin/go 之类通过 base 匹配绕过白名单。
	if strings.ContainsAny(first, `/\`) || first != filepath.Base(first) {
		return result, fmt.Errorf("sandbox: command path %q is not allowed; use a bare command name", first)
	}
	base := filepath.Base(first)
	// 字符串入口永不接受 shell：否则 `sh -c "rm -rf x"` 不含元字符，能直接绕过白名单。
	if isShell(base) {
		return result, fmt.Errorf("sandbox: shell %q is not allowed on the string entrypoint, write a script and use an argv tool instead", base)
	}
	if !r.allowedString(base) {
		return result, fmt.Errorf("sandbox: command %q is not in whitelist %v", base, r.policy.AllowedCommands)
	}

	start := time.Now()
	runCtx, cancel := context.WithTimeout(ctx, r.policy.Timeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, "sh", "-c", command)
	if r.policy.WorkDir != "" {
		cmd.Dir = r.policy.WorkDir
	}
	applyGitEnv(cmd, r.policy.WorkDir)
	// Setpgid 让命令及其子进程进入独立进程组，超时时可整组杀掉。
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Start(); err != nil {
		return result, fmt.Errorf("sandbox: failed to start command: %w", err)
	}

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	var waitErr error
	select {
	case waitErr = <-done:
	case <-runCtx.Done():
		// 先杀整个进程组，再等待回收，避免留下 sleep 之类的子进程。
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		waitErr = <-done
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			result.Duration = time.Since(start)
			result.Stdout, _ = truncateUTF8(stdout.String(), r.policy.MaxOutputBytes)
			result.Stderr, _ = truncateUTF8(stderr.String(), r.policy.MaxOutputBytes)
			return result, fmt.Errorf("sandbox: command %q timed out after %s", command, r.policy.Timeout)
		}
		result.Duration = time.Since(start)
		result.Stdout, _ = truncateUTF8(stdout.String(), r.policy.MaxOutputBytes)
		result.Stderr, _ = truncateUTF8(stderr.String(), r.policy.MaxOutputBytes)
		return result, fmt.Errorf("sandbox: command %q was canceled: %w", command, runCtx.Err())
	}

	result.Duration = time.Since(start)
	var stdoutTrunc, stderrTrunc bool
	result.Stdout, stdoutTrunc = truncateUTF8(stdout.String(), r.policy.MaxOutputBytes)
	result.Stderr, stderrTrunc = truncateUTF8(stderr.String(), r.policy.MaxOutputBytes)
	result.Truncated = stdoutTrunc || stderrTrunc

	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			result.ExitCode = exitErr.ExitCode()
			if runCtx.Err() != nil {
				return result, fmt.Errorf("sandbox: command %q timed out or was canceled: %w", command, runCtx.Err())
			}
			return result, nil
		}
		return result, fmt.Errorf("sandbox: command %q failed: %w", command, waitErr)
	}
	return result, nil
}

// RunArgv 直接执行 argv（不经 sh -c），stdin 原样传给子进程。
// 与 Run 相同：白名单、超时、进程组强杀、stdout/stderr 截断。
func (r *LocalRunner) RunArgv(ctx context.Context, argv []string, stdin []byte, workDir string, timeout time.Duration) (Result, error) {
	if len(argv) == 0 || strings.TrimSpace(argv[0]) == "" {
		return Result{}, errors.New("sandbox: argv must not be empty")
	}
	command := strings.Join(argv, " ")
	result := Result{Command: command}
	base := filepath.Base(argv[0])
	if isShell(base) {
		return result, fmt.Errorf("sandbox: shell %q is not allowed on the argv entrypoint, ship a script instead", base)
	}
	for _, a := range argv[1:] {
		// 解释器的 -c/-e 等价于"执行一段代码"，绕过了 entry 的白名单语义。
		if a == "-c" || a == "-e" {
			return result, fmt.Errorf("sandbox: flag %q is not allowed in argv entrypoint", a)
		}
	}
	if !r.allowedArgv(base) {
		return result, fmt.Errorf("sandbox: command %q is not in argv whitelist %v", base, r.policy.ArgvAllowedCommands)
	}
	if timeout <= 0 {
		timeout = r.policy.Timeout
	}

	start := time.Now()
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, argv[0], argv[1:]...)
	if workDir != "" {
		cmd.Dir = workDir
	} else if r.policy.WorkDir != "" {
		cmd.Dir = r.policy.WorkDir
	}
	effectiveWorkDir := workDir
	if effectiveWorkDir == "" {
		effectiveWorkDir = r.policy.WorkDir
	}
	applyGitEnv(cmd, effectiveWorkDir)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Start(); err != nil {
		return result, fmt.Errorf("sandbox: failed to start command: %w", err)
	}

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	var waitErr error
	select {
	case waitErr = <-done:
	case <-runCtx.Done():
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		waitErr = <-done
		result.Duration = time.Since(start)
		result.Stdout, _ = truncateUTF8(stdout.String(), r.policy.MaxOutputBytes)
		result.Stderr, _ = truncateUTF8(stderr.String(), r.policy.MaxOutputBytes)
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			return result, fmt.Errorf("sandbox: command %q timed out after %s", command, timeout)
		}
		return result, fmt.Errorf("sandbox: command %q was canceled: %w", command, runCtx.Err())
	}

	result.Duration = time.Since(start)
	var stdoutTrunc, stderrTrunc bool
	result.Stdout, stdoutTrunc = truncateUTF8(stdout.String(), r.policy.MaxOutputBytes)
	result.Stderr, stderrTrunc = truncateUTF8(stderr.String(), r.policy.MaxOutputBytes)
	result.Truncated = stdoutTrunc || stderrTrunc

	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			result.ExitCode = exitErr.ExitCode()
			if runCtx.Err() != nil {
				return result, fmt.Errorf("sandbox: command %q timed out or was canceled: %w", command, runCtx.Err())
			}
			return result, nil
		}
		return result, fmt.Errorf("sandbox: command %q failed: %w", command, waitErr)
	}
	return result, nil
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

func (r *LocalRunner) allowedString(command string) bool {
	for _, allowed := range r.policy.AllowedCommands {
		if command == allowed {
			return true
		}
	}
	return false
}

func (r *LocalRunner) allowedArgv(command string) bool {
	list := r.policy.ArgvAllowedCommands
	if len(list) == 0 {
		list = r.policy.AllowedCommands
	}
	for _, allowed := range list {
		if command == allowed {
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
