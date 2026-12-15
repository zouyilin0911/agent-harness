package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/zouyilin0911/agent-harness/internal/config"
	"github.com/zouyilin0911/agent-harness/internal/logx"
	"github.com/zouyilin0911/agent-harness/internal/sandbox"
)

// execRunner 同时具备字符串入口与 argv 入口，内置工具与技能共用同一个后端。
//
// 这样"沙箱隔离"不是某个工具的特权：exec、learned tool、create_tool 校验
// 全部落在同一个命名空间里，否则隔离等于没做。
type execRunner interface {
	sandbox.Runner
	sandbox.ArgvRunner
}

// buildRunner 按配置选择执行后端，返回 runner 与一句人类可读的隔离描述。
//
// 默认 local：行为与之前完全一致（白名单 + 超时 + 进程组强杀，无隔离）。
// namespaces：Linux 用户/挂载/PID/网络命名空间 + tmpfs 遮罩。
func buildRunner(ctx context.Context, cfg config.SandboxConfig, policy sandbox.Policy) (execRunner, string, error) {
	backend := strings.ToLower(strings.TrimSpace(cfg.Backend))
	if backend == "" {
		backend = "local"
	}

	switch backend {
	case "local":
		runner, err := sandbox.NewLocalRunner(policy)
		if err != nil {
			return nil, "", err
		}
		return runner, "local (whitelist + timeout, no isolation)", nil

	case "namespaces":
		if err := sandbox.ProbeJail(ctx, ""); err != nil {
			if fallbackLocal(cfg) {
				// 回退必须显式说出来：用户以为开了隔离，实际跑在裸进程上是最坏的静默失败。
				logx.Warnf(ctx, "sandbox: namespace isolation unavailable, falling back to local backend: %v", err)
				runner, lerr := sandbox.NewLocalRunner(policy)
				if lerr != nil {
					return nil, "", lerr
				}
				return runner, "local (fallback: user namespaces unavailable)", nil
			}
			return nil, "", fmt.Errorf("sandbox: namespace isolation requested but unavailable: %w", err)
		}
		// 空数组按"用默认遮罩"处理：JSON 里写 "mask_paths": [] 的人想要的是默认，
		// 真把遮罩全关掉属于静默削弱隔离，不值得支持。
		var mask []string
		if len(cfg.MaskPaths) > 0 {
			mask = cfg.MaskPaths
		}
		runner, err := sandbox.NewJailRunner(sandbox.JailConfig{
			Policy:    policy,
			MaskPaths: mask,
			Network:   cfg.Network,
		})
		if err != nil {
			return nil, "", err
		}
		return runner, runner.Describe(), nil

	case "microsandbox", "microvm":
		// 配置错误（没给镜像）不做回退：回退只会让"以为在跑 VM"变成静默事实。
		if strings.TrimSpace(cfg.Image) == "" {
			return nil, "", errors.New("sandbox: microvm backend requires sandbox.image (-sandbox-image); the VM image must contain the commands you allow")
		}
		vmCfg := microVMConfig(cfg, policy)
		if err := sandbox.ProbeMicroVM(ctx, vmCfg); err != nil {
			if fallbackLocal(cfg) {
				logx.Warnf(ctx, "sandbox: microvm unavailable, falling back to local backend: %v", err)
				runner, lerr := sandbox.NewLocalRunner(policy)
				if lerr != nil {
					return nil, "", lerr
				}
				return runner, "local (fallback: microvm unavailable)", nil
			}
			return nil, "", fmt.Errorf("sandbox: microvm requested but unavailable: %w", err)
		}
		runner, err := sandbox.NewMicroVMRunner(ctx, vmCfg)
		if err != nil {
			return nil, "", err
		}
		return runner, runner.Describe(), nil

	default:
		return nil, "", fmt.Errorf("sandbox: unknown backend %q (want local, namespaces or microsandbox)", cfg.Backend)
	}
}

// microVMConfig 把配置翻译成后端参数。
func microVMConfig(cfg config.SandboxConfig, policy sandbox.Policy) sandbox.MicroVMConfig {
	return sandbox.MicroVMConfig{
		Policy:         policy,
		Image:          cfg.Image,
		CPUs:           cfg.CPUs,
		MemoryMiB:      cfg.MemoryMiB,
		GuestWorkDir:   cfg.GuestWorkDir,
		Network:        cfg.Network,
		InstallRuntime: cfg.InstallRuntime,
		MSBPath:        cfg.RuntimeMSBPath,
		LibkrunfwPath:  cfg.RuntimeLibkrunfwPath,
	}
}

// fallbackLocal 读取"命名空间不可用时是否回退"的开关，未配置时默认为 true。
//
// 默认回退而不是默认失败：这台机器换了内核参数 / 换了 CI 容器就起不来，
// 会让整个 harness 变成不可用；但回退会打 Warn，并且启动日志里能看到实际后端。
func fallbackLocal(cfg config.SandboxConfig) bool {
	if cfg.FallbackLocal == nil {
		return true
	}
	return *cfg.FallbackLocal
}
