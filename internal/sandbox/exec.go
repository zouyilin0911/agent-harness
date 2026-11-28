package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"syscall"
	"time"
)

// runProcess 是 local 与 jail 两个后端共用的执行骨架：
// 超时、取消、进程组强杀、stdout/stderr 截断，语义只在这里定义一次。
//
// build 负责按需构造 exec.Cmd（工作目录、环境变量、stdin、是否包在
// unshare 里都在闭包里决定）；本函数统一接管 Timeout 与进程组。
func runProcess(ctx context.Context, timeout time.Duration, maxOutput int, command string, build func(context.Context) *exec.Cmd) (Result, error) {
	start := time.Now()
	result := Result{Command: command}
	if timeout <= 0 {
		return result, errors.New("sandbox: timeout must be greater than 0")
	}

	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := build(runCtx)
	if cmd == nil {
		return result, errors.New("sandbox: command builder returned nil")
	}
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
		result.Duration = time.Since(start)
		result.Stdout, _ = truncateUTF8(stdout.String(), maxOutput)
		result.Stderr, _ = truncateUTF8(stderr.String(), maxOutput)
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			return result, fmt.Errorf("sandbox: command %q timed out after %s", command, timeout)
		}
		return result, fmt.Errorf("sandbox: command %q was canceled: %w", command, runCtx.Err())
	}

	result.Duration = time.Since(start)
	var stdoutTrunc, stderrTrunc bool
	result.Stdout, stdoutTrunc = truncateUTF8(stdout.String(), maxOutput)
	result.Stderr, stderrTrunc = truncateUTF8(stderr.String(), maxOutput)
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
