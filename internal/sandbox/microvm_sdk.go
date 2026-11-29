//go:build linux && cgo && microvm

// 这个文件只在 `go build -tags microvm` 时参与编译。
//
// 原因：microsandbox 的 Go SDK 通过 cgo 加载原生 FFI 库（dlopen），
// 默认构建保持纯 Go，避免让所有人都背上 cgo 与平台限制。
// 需要 microVM 隔离时：CGO_ENABLED=1 go build -tags microvm ./cmd/harness
package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	microsandbox "github.com/superradcompany/microsandbox/sdk/go"
)

func init() {
	microVMFactory = newSDKImpl
	microVMProbe = probeSDK
}

// sdkImpl 把 microsandbox 的生命周期收在一个对象里：
// 一个 process 一个 sandbox，多次 exec 复用同一个 VM（起 VM 是秒级，不能每次重建）。
type sdkImpl struct {
	cfg     MicroVMConfig
	sandbox *microsandbox.Sandbox
	name    string

	mu     sync.Mutex
	closed bool
}

func newSDKImpl(cfg MicroVMConfig) (microVMImpl, error) {
	bootCtx, cancel := context.WithTimeout(context.Background(), cfg.BootTimeout)
	defer cancel()

	applyRuntimePaths(cfg)
	if err := ensureRuntime(bootCtx, cfg); err != nil {
		return nil, err
	}

	name := strings.TrimSpace(cfg.Name)
	if name == "" {
		name = fmt.Sprintf("ai-agent-%d-%d", os.Getpid(), time.Now().UnixNano())
	}

	// 挂载点必须是绝对路径：bind 的是宿主目录，相对路径会随 cwd 漂移。
	hostDir := cfg.Policy.WorkDir
	if hostDir == "" {
		hostDir = "."
	}
	abs, err := filepath.Abs(hostDir)
	if err != nil {
		return nil, fmt.Errorf("resolve workdir %q failed: %w", hostDir, err)
	}
	hostDir = abs

	network := &microsandbox.NetworkConfig{}
	if cfg.Network {
		network.DefaultEgress = microsandbox.PolicyActionAllow
		network.DefaultIngress = microsandbox.PolicyActionDeny
	}

	sb, err := microsandbox.CreateSandbox(bootCtx, name,
		microsandbox.WithImage(cfg.Image),
		microsandbox.WithCPUs(cfg.CPUs),
		microsandbox.WithMemory(cfg.MemoryMiB),
		microsandbox.WithWorkdir(cfg.GuestWorkDir),
		microsandbox.WithMounts(map[string]microsandbox.MountConfig{
			cfg.GuestWorkDir: {Bind: hostDir},
		}),
		microsandbox.WithNetwork(network),
	)
	if err != nil {
		return nil, fmt.Errorf("create sandbox %q (image %s): %w", name, cfg.Image, err)
	}

	return &sdkImpl{cfg: cfg, sandbox: sb, name: name}, nil
}

// applyRuntimePaths 把预置的 runtime 路径交给 SDK（它认 MSB_PATH / MSB_LIBKRUNFW_PATH）。
//
// 两个都要给：只给一个会被 SDK 判成 "source did not provide both runtime files"。
func applyRuntimePaths(cfg MicroVMConfig) {
	if cfg.MSBPath != "" {
		os.Setenv("MSB_PATH", cfg.MSBPath)
	}
	if cfg.LibkrunfwPath != "" {
		os.Setenv("MSB_LIBKRUNFW_PATH", cfg.LibkrunfwPath)
	}
}

func ensureRuntime(ctx context.Context, cfg MicroVMConfig) error {
	if microsandbox.IsRuntimeInstalled(microsandbox.RuntimeConfig{}) {
		return nil
	}
	if !cfg.InstallRuntime {
		return errors.New("microsandbox runtime is not installed; set sandbox.install_runtime=true (or run once by hand) to download it")
	}
	if _, err := microsandbox.EnsureRuntime(ctx, microsandbox.RuntimeConfig{}, microsandbox.InstallOptions{}); err != nil {
		return fmt.Errorf("install microsandbox runtime: %w", err)
	}
	return nil
}

func probeSDK(ctx context.Context, cfg MicroVMConfig) error {
	applyRuntimePaths(cfg)
	if err := kvmUsable(); err != nil {
		return err
	}
	// 预置路径存在性在探测阶段就查：否则要等拉完镜像才发现文件名写错。
	for name, path := range map[string]string{"msb": cfg.MSBPath, "libkrunfw": cfg.LibkrunfwPath} {
		if path == "" {
			continue
		}
		info, err := os.Stat(path)
		if err != nil {
			return fmt.Errorf("sandbox: microvm runtime %s path %q is not readable: %w", name, path, err)
		}
		if info.IsDir() {
			return fmt.Errorf("sandbox: microvm runtime %s path %q is a directory, want a file", name, path)
		}
	}
	if microsandbox.IsRuntimeInstalled(microsandbox.RuntimeConfig{}) {
		return nil
	}
	if !cfg.InstallRuntime {
		return errors.New("microsandbox runtime is not installed and sandbox.install_runtime is false (runtime binaries come from GitHub releases; images come from the registry)")
	}
	// 探测要快失败：网络不通时干等几分钟只会让人以为卡死。
	probeCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	if _, err := microsandbox.EnsureRuntime(probeCtx, microsandbox.RuntimeConfig{}, microsandbox.InstallOptions{}); err != nil {
		return fmt.Errorf("install microsandbox runtime: %w", err)
	}
	return nil
}

// kvmUsable 检查 /dev/kvm 是否可读写：microVM 必须有它，否则 boot 会失败，
// 早报比在 CreateSandbox 里看到一堆 FFI 错误好读。
func kvmUsable() error {
	f, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("microvm requires /dev/kvm read-write (add your user to the kvm group): %w", err)
	}
	return f.Close()
}

func (s *sdkImpl) Describe() string {
	net := "none"
	if s.cfg.Network {
		net = "allow"
	}
	return fmt.Sprintf("microvm(image=%s, cpus=%d, mem=%dMiB, net=%s, workdir=%s, name=%s)",
		s.cfg.Image, s.cfg.CPUs, s.cfg.MemoryMiB, net, s.cfg.GuestWorkDir, s.name)
}

func (s *sdkImpl) Exec(ctx context.Context, shellCommand string, argv []string, stdin []byte, timeout time.Duration) (microVMExec, error) {
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return microVMExec{}, errors.New("microvm sandbox is closed")
	}

	execCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	opts := []microsandbox.ExecOption{
		microsandbox.WithExecCwd(s.cfg.GuestWorkDir),
		microsandbox.WithExecTimeout(timeout),
	}

	if shellCommand != "" {
		out, err := s.sandbox.Shell(execCtx, shellCommand, opts...)
		return convertExec(out, err, execCtx)
	}

	if len(argv) == 0 {
		return microVMExec{}, errors.New("empty argv")
	}
	if stdin == nil {
		out, err := s.sandbox.Exec(execCtx, argv[0], argv[1:], opts...)
		return convertExec(out, err, execCtx)
	}

	// 有 stdin：必须走 stream + stdin pipe，collected 版没有写入口。
	handle, err := s.sandbox.ExecStream(execCtx, argv[0], argv[1:],
		append(opts, microsandbox.WithExecStdinPipe())...)
	if err != nil {
		return microVMExec{}, err
	}
	defer handle.Close()
	if sink := handle.TakeStdin(); sink != nil {
		if _, werr := sink.Write(stdin); werr != nil {
			return microVMExec{}, fmt.Errorf("write stdin: %w", werr)
		}
		if cerr := sink.Close(); cerr != nil {
			return microVMExec{}, fmt.Errorf("close stdin: %w", cerr)
		}
	}
	out, err := handle.Collect(execCtx)
	return convertExec(out, err, execCtx)
}

func convertExec(out *microsandbox.ExecOutput, err error, ctx context.Context) (microVMExec, error) {
	if err != nil {
		if microsandbox.IsKind(err, microsandbox.ErrExecTimeout) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return microVMExec{}, errMicroVMTimeout
		}
		if errors.Is(ctx.Err(), context.Canceled) {
			return microVMExec{}, ctx.Err()
		}
		return microVMExec{}, err
	}
	if out == nil {
		return microVMExec{}, errors.New("microvm returned no output")
	}
	return microVMExec{Stdout: out.Stdout(), Stderr: out.Stderr(), ExitCode: out.ExitCode()}, nil
}

func (s *sdkImpl) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	sb := s.sandbox
	name := s.name
	s.mu.Unlock()

	var firstErr error
	stopCtx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if sb != nil {
		if err := sb.Stop(stopCtx); err != nil && firstErr == nil {
			firstErr = fmt.Errorf("stop sandbox: %w", err)
		}
		if err := sb.Close(); err != nil && firstErr == nil {
			firstErr = fmt.Errorf("close sandbox: %w", err)
		}
	}
	if err := microsandbox.RemoveSandbox(context.Background(), name); err != nil && firstErr == nil {
		firstErr = fmt.Errorf("remove sandbox: %w", err)
	}
	return firstErr
}
