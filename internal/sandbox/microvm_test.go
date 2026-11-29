package sandbox

import (
	"context"
	"strings"
	"testing"
	"time"
)

// fakeImpl 是后端的替身：不启动 VM，只记录调用参数。
type fakeImpl struct {
	execCalls int
	lastShell string
	lastArgv  []string
	lastStdin []byte
	lastLimit time.Duration
	out       microVMExec
	err       error

	closed    bool
	closeCall int
}

func (f *fakeImpl) Exec(_ context.Context, shellCommand string, argv []string, stdin []byte, timeout time.Duration) (microVMExec, error) {
	f.execCalls++
	f.lastShell = shellCommand
	f.lastArgv = argv
	f.lastStdin = stdin
	f.lastLimit = timeout
	return f.out, f.err
}

func (f *fakeImpl) Close() error {
	f.closeCall++
	f.closed = true
	return nil
}

func (f *fakeImpl) Describe() string { return "microvm(fake)" }

// withFakeFactory 临时替换工厂，返回恢复函数。
func withFakeFactory(t *testing.T, impl microVMImpl, factoryErr error) {
	t.Helper()
	prev := microVMFactory
	microVMFactory = func(MicroVMConfig) (microVMImpl, error) {
		if factoryErr != nil {
			return nil, factoryErr
		}
		return impl, nil
	}
	t.Cleanup(func() { microVMFactory = prev })
}

func vmConfig(t *testing.T) MicroVMConfig {
	t.Helper()
	policy := DefaultPolicy()
	policy.WorkDir = t.TempDir()
	policy.MaxOutputBytes = 64
	policy.Timeout = 2 * time.Second
	return MicroVMConfig{Policy: policy, Image: "alpine:3.19"}
}

func TestMicroVMRequiresImage(t *testing.T) {
	cfg := vmConfig(t)
	cfg.Image = "  "
	if _, err := NewMicroVMRunner(context.Background(), cfg); err == nil || !strings.Contains(err.Error(), "sandbox.image") {
		t.Fatalf("err = %v, want a missing-image error", err)
	}
}

// 默认构建（没有 -tags microvm）必须给出明确提示，而不是"悄悄不隔离"。
func TestMicroVMUnsupportedWithoutBuildTag(t *testing.T) {
	prev := microVMFactory
	microVMFactory = nil
	t.Cleanup(func() { microVMFactory = prev })

	if _, err := NewMicroVMRunner(context.Background(), vmConfig(t)); err == nil || !strings.Contains(err.Error(), "not compiled in") {
		t.Fatalf("err = %v, want the not-compiled-in error", err)
	}
	// 探测在有 tag 的构建里会真的去查 kvm/runtime，所以这里只要求"失败"，
	// 只有未编入时才有固定的 not-compiled-in 文案。
	err := ProbeMicroVM(context.Background(), vmConfig(t))
	if err == nil {
		t.Fatal("probe should fail when the backend is unavailable")
	}
	if microVMProbe == nil && !strings.Contains(err.Error(), "not compiled in") {
		t.Fatalf("probe err = %v, want the not-compiled-in message", err)
	}
}

// 白名单、元字符这些规则与 local/jail 完全一致，不能因为换了后端就放宽。
func TestMicroVMKeepsWhitelist(t *testing.T) {
	withFakeFactory(t, &fakeImpl{}, nil)
	runner, err := NewMicroVMRunner(context.Background(), vmConfig(t))
	if err != nil {
		t.Fatalf("NewMicroVMRunner: %v", err)
	}
	defer runner.Close()

	ctx := context.Background()
	if _, err := runner.Run(ctx, "cat /etc/passwd"); err == nil || !strings.Contains(err.Error(), "whitelist") {
		t.Fatalf("err = %v, want whitelist rejection", err)
	}
	if _, err := runner.Run(ctx, "ls; rm -rf /"); err == nil || !strings.Contains(err.Error(), "metacharacter") {
		t.Fatalf("err = %v, want metacharacter rejection", err)
	}
	if _, err := runner.RunArgv(ctx, []string{"sh", "-c", "x"}, nil, "", 0); err == nil || !strings.Contains(err.Error(), "shell") {
		t.Fatalf("err = %v, want shell rejection", err)
	}
}

func TestMicroVMRunTruncatesAndKeepsExitCode(t *testing.T) {
	impl := &fakeImpl{out: microVMExec{Stdout: strings.Repeat("x", 200), Stderr: "warn", ExitCode: 3}}
	withFakeFactory(t, impl, nil)
	runner, err := NewMicroVMRunner(context.Background(), vmConfig(t))
	if err != nil {
		t.Fatalf("NewMicroVMRunner: %v", err)
	}
	defer runner.Close()

	res, err := runner.Run(context.Background(), "echo hi")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if impl.lastShell != "echo hi" {
		t.Fatalf("shell command = %q", impl.lastShell)
	}
	if !res.Truncated || len(res.Stdout) > 64+32 {
		t.Fatalf("output not truncated: len=%d truncated=%v", len(res.Stdout), res.Truncated)
	}
	if res.ExitCode != 3 {
		t.Fatalf("exit code = %d, want 3", res.ExitCode)
	}
}

// argv 入口要把 stdin 与超时原样带进后端。
func TestMicroVMRunArgvPassesStdin(t *testing.T) {
	impl := &fakeImpl{out: microVMExec{Stdout: "ok"}}
	withFakeFactory(t, impl, nil)
	runner, err := NewMicroVMRunner(context.Background(), vmConfig(t))
	if err != nil {
		t.Fatalf("NewMicroVMRunner: %v", err)
	}
	defer runner.Close()

	res, err := runner.RunArgv(context.Background(), []string{"python3", "x.py"}, []byte("input"), "", 5*time.Second)
	if err != nil {
		t.Fatalf("RunArgv: %v", err)
	}
	if res.ExitCode != 0 || res.Stdout != "ok" {
		t.Fatalf("res = %+v", res)
	}
	if string(impl.lastStdin) != "input" || len(impl.lastArgv) != 2 || impl.lastLimit != 5*time.Second {
		t.Fatalf("argv=%v stdin=%q limit=%s", impl.lastArgv, impl.lastStdin, impl.lastLimit)
	}
}

// 后端报超时要映射成与 local/jail 相同的文案。
func TestMicroVMTimeoutMessage(t *testing.T) {
	withFakeFactory(t, &fakeImpl{err: errMicroVMTimeout}, nil)
	runner, err := NewMicroVMRunner(context.Background(), vmConfig(t))
	if err != nil {
		t.Fatalf("NewMicroVMRunner: %v", err)
	}
	defer runner.Close()

	if _, err := runner.Run(context.Background(), "echo hi"); err == nil || !strings.Contains(err.Error(), "timed out after") {
		t.Fatalf("err = %v, want the shared timeout wording", err)
	}
}

// Close 必须幂等；关闭后再执行要明确报错，而不是打到已停的 VM 上。
func TestMicroVMCloseIsIdempotent(t *testing.T) {
	impl := &fakeImpl{}
	withFakeFactory(t, impl, nil)
	runner, err := NewMicroVMRunner(context.Background(), vmConfig(t))
	if err != nil {
		t.Fatalf("NewMicroVMRunner: %v", err)
	}
	if err := runner.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	if err := runner.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if impl.closeCall != 1 {
		t.Fatalf("impl closed %d times, want 1", impl.closeCall)
	}
	if _, err := runner.Run(context.Background(), "echo hi"); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Fatalf("err = %v, want closed error", err)
	}
}
