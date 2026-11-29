package sandbox

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// ErrMicroVMUnsupported 表示当前二进制没有编入 microVM 后端。
//
// microVM 走 microsandbox 的 Go SDK，而 SDK 用 cgo 加载原生 FFI 库，
// 因此单独放在 `-tags microvm` 的构建里：默认构建保持纯 Go、可交叉编译，
// 需要真隔离时显式重编（见 README「命令沙箱」）。
var ErrMicroVMUnsupported = errors.New("sandbox: microvm backend is not compiled in (rebuild with -tags microvm on linux with cgo)")

// errMicroVMTimeout 由后端在 SDK 报超时时返回，外层统一成与 local/jail 一致的文案。
var errMicroVMTimeout = errors.New("sandbox: microvm exec timed out")

// MicroVMConfig 是 microVM 后端的参数。
//
// 与 namespaces 后端的最大差别：命令跑在独立内核里，宿主文件系统只有工作区
// 被挂进去。代价是**镜像里必须有你要跑的命令**——白名单放行 `go` 不等于
// 镜像里装了 go，所以 Image 必须显式给（默认空值直接报错，不做猜测）。
type MicroVMConfig struct {
	Policy Policy
	// Image 是 OCI 镜像，例如 golang:1.23-alpine / alpine:3.19。
	Image string
	// CPUs 与 MemoryMiB 是给 VM 的配额。
	CPUs      uint8
	MemoryMiB uint32
	// GuestWorkDir 是工作区在 VM 内的挂载点，默认 /workspace。
	GuestWorkDir string
	// Network 为 true 时允许出网；默认断网（SDK 的 DefaultEgress 默认就是 deny）。
	Network bool
	// InstallRuntime 允许首次运行时下载 microsandbox runtime（几十 MB，慢）。
	InstallRuntime bool
	// Name 是 sandbox 实例名；为空时自动生成。
	Name string
	// BootTimeout 限制"装 runtime + 拉镜像 + 起 VM"的总时长，默认 10 分钟。
	BootTimeout time.Duration
	// MSBPath / LibkrunfwPath 指向预置好的 runtime 两个文件。
	//
	// 用途：runtime 默认从 GitHub Releases 下载，国内网络常拿不到。
	// 手工下载一次（或从镜像站）后用这两个字段指过去，就不用再联网装 runtime。
	// 对应 SDK 的 MSB_PATH / MSB_LIBKRUNFW_PATH。
	MSBPath       string
	LibkrunfwPath string
}

// microVMExec 是后端返回的单次执行结果（尚未截断）。
type microVMExec struct {
	Stdout   string
	Stderr   string
	ExitCode int
}

// microVMImpl 是 SDK 侧的实现，由 build tag 为 microvm 的文件注册。
//
// 单独抽一层的原因：SDK 依赖 cgo，不能让默认构建被迫引入；同时 Runner 的
// 语义（白名单、超时、截断）必须与 local/jail 一致，所以放在无 tag 的文件里。
type microVMImpl interface {
	// Exec 二选一：shellCommand 非空时按字符串入口执行，否则按 argv 执行。
	Exec(ctx context.Context, shellCommand string, argv []string, stdin []byte, timeout time.Duration) (microVMExec, error)
	Close() error
	Describe() string
}

var (
	microVMFactory func(MicroVMConfig) (microVMImpl, error)
	microVMProbe   func(context.Context, MicroVMConfig) error
)

// MicroVMRunner 把命令送进 microVM 执行，实现 Runner / ArgvRunner / io.Closer。
type MicroVMRunner struct {
	policy Policy
	impl   microVMImpl

	mu     sync.Mutex
	closed bool
}

// NewMicroVMRunner 创建后端。构造即启动 VM（装 runtime、拉镜像、boot），
// 这样"配置错了"在启动阶段就暴露，而不是第一次 exec 时超时才发现。
func NewMicroVMRunner(ctx context.Context, cfg MicroVMConfig) (*MicroVMRunner, error) {
	if err := cfg.Policy.Validate(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(cfg.Image) == "" {
		return nil, errors.New("sandbox: microvm backend requires sandbox.image (the VM image must contain the commands you allow)")
	}
	// 两个 runtime 文件必须成对给：SDK 只认"同时具备 msb 与 libkrunfw"，
	// 给一个会被判成 "source did not provide both runtime files"，报错更难懂。
	if (strings.TrimSpace(cfg.MSBPath) == "") != (strings.TrimSpace(cfg.LibkrunfwPath) == "") {
		return nil, errors.New("sandbox: microvm runtime paths must be given together (msb + libkrunfw)")
	}
	if microVMFactory == nil {
		return nil, ErrMicroVMUnsupported
	}
	if cfg.CPUs == 0 {
		cfg.CPUs = 1
	}
	if cfg.MemoryMiB == 0 {
		cfg.MemoryMiB = 512
	}
	if strings.TrimSpace(cfg.GuestWorkDir) == "" {
		cfg.GuestWorkDir = "/workspace"
	}
	if cfg.BootTimeout <= 0 {
		cfg.BootTimeout = 10 * time.Minute
	}

	impl, err := microVMFactory(cfg)
	if err != nil {
		return nil, fmt.Errorf("sandbox: start microvm failed: %w", err)
	}
	return &MicroVMRunner{policy: cfg.Policy, impl: impl}, nil
}

// ProbeMicroVM 检查这台机器能不能跑 microVM（kvm 权限、runtime 是否就绪）。
func ProbeMicroVM(ctx context.Context, cfg MicroVMConfig) error {
	if microVMProbe == nil {
		return ErrMicroVMUnsupported
	}
	return microVMProbe(ctx, cfg)
}

// Policy 返回策略副本。
func (r *MicroVMRunner) Policy() Policy { return r.policy }

// Describe 供启动日志说明隔离级别。
func (r *MicroVMRunner) Describe() string {
	if r.impl == nil {
		return "microvm (not started)"
	}
	return r.impl.Describe()
}

// Close 停止并移除 sandbox；重复调用安全。
func (r *MicroVMRunner) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil
	}
	r.closed = true
	if r.impl == nil {
		return nil
	}
	return r.impl.Close()
}

// Run 在 VM 内执行单条命令（白名单与元字符规则同 local/jail）。
func (r *MicroVMRunner) Run(ctx context.Context, command string) (Result, error) {
	command = strings.TrimSpace(command)
	result := Result{Command: command}
	if err := checkStringCommand(r.policy, command); err != nil {
		return result, err
	}
	return r.execute(ctx, command, nil, nil, r.policy.Timeout)
}

// RunArgv 在 VM 内执行 argv；stdin 通过 exec stream 写入。
func (r *MicroVMRunner) RunArgv(ctx context.Context, argv []string, stdin []byte, _ string, timeout time.Duration) (Result, error) {
	command := strings.Join(argv, " ")
	result := Result{Command: command}
	if err := checkArgvCommand(r.policy, argv); err != nil {
		return result, err
	}
	if timeout <= 0 {
		timeout = r.policy.Timeout
	}
	return r.execute(ctx, "", argv, stdin, timeout)
}

// execute 统一处理超时文案与输出截断，保持与 local/jail 一致。
func (r *MicroVMRunner) execute(ctx context.Context, shellCommand string, argv []string, stdin []byte, timeout time.Duration) (Result, error) {
	result := Result{Command: strings.Join(argv, " ")}
	if shellCommand != "" {
		result.Command = shellCommand
	}
	impl, err := r.implOrErr()
	if err != nil {
		return result, err
	}

	start := time.Now()
	out, err := impl.Exec(ctx, shellCommand, argv, stdin, timeout)
	result.Duration = time.Since(start)
	if err != nil {
		if errors.Is(err, errMicroVMTimeout) || errors.Is(err, context.DeadlineExceeded) {
			if errors.Is(ctx.Err(), context.Canceled) {
				return result, fmt.Errorf("sandbox: command %q was canceled: %w", result.Command, ctx.Err())
			}
			return result, fmt.Errorf("sandbox: command %q timed out after %s", result.Command, timeout)
		}
		return result, fmt.Errorf("sandbox: command %q failed: %w", result.Command, err)
	}

	var stdoutTrunc, stderrTrunc bool
	result.Stdout, stdoutTrunc = truncateUTF8(out.Stdout, r.policy.MaxOutputBytes)
	result.Stderr, stderrTrunc = truncateUTF8(out.Stderr, r.policy.MaxOutputBytes)
	result.ExitCode = out.ExitCode
	result.Truncated = stdoutTrunc || stderrTrunc
	return result, nil
}

func (r *MicroVMRunner) implOrErr() (microVMImpl, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil, errors.New("sandbox: microvm runner is closed")
	}
	if r.impl == nil {
		return nil, ErrMicroVMUnsupported
	}
	return r.impl, nil
}
