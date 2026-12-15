package main

import (
	"context"
	"strings"
	"testing"

	"github.com/zouyilin0911/agent-harness/internal/config"
	"github.com/zouyilin0911/agent-harness/internal/sandbox"
)

func testPolicy(t *testing.T) sandbox.Policy {
	t.Helper()
	policy := sandbox.DefaultPolicy()
	policy.WorkDir = t.TempDir()
	return policy
}

// 默认（空 Backend）必须等同于 local，保持既有行为不变。
func TestBuildRunnerDefaultsToLocal(t *testing.T) {
	runner, describe, err := buildRunner(context.Background(), config.SandboxConfig{}, testPolicy(t))
	if err != nil {
		t.Fatalf("buildRunner: %v", err)
	}
	if runner == nil {
		t.Fatal("runner is nil")
	}
	if !strings.Contains(describe, "local") || !strings.Contains(describe, "no isolation") {
		t.Fatalf("describe = %q, want an explicit no-isolation label", describe)
	}
}

func TestBuildRunnerRejectsUnknownBackend(t *testing.T) {
	_, _, err := buildRunner(context.Background(), config.SandboxConfig{Backend: "firecracker"}, testPolicy(t))
	if err == nil || !strings.Contains(err.Error(), "unknown backend") {
		t.Fatalf("err = %v, want unknown-backend error", err)
	}
}

// 命名空间不可用且允许回退时：回退到 local，但描述里必须写明是 fallback，
// 否则"以为开了隔离其实没开"是最危险的静默失败。
func TestBuildRunnerFallsBackWhenNamespacesUnavailable(t *testing.T) {
	t.Setenv("PATH", "/nonexistent-path-for-test")
	runner, describe, err := buildRunner(context.Background(), config.SandboxConfig{Backend: "namespaces"}, testPolicy(t))
	if err != nil {
		t.Fatalf("fallback should not fail: %v", err)
	}
	if runner == nil {
		t.Fatal("runner is nil")
	}
	if !strings.Contains(describe, "fallback") || !strings.Contains(describe, "unavailable") {
		t.Fatalf("describe = %q, want an explicit fallback label", describe)
	}
}

// 显式关掉回退时，命名空间不可用必须报错而不是悄悄降级。
func TestBuildRunnerRefusesSilentFallback(t *testing.T) {
	t.Setenv("PATH", "/nonexistent-path-for-test")
	no := false
	_, _, err := buildRunner(context.Background(),
		config.SandboxConfig{Backend: "namespaces", FallbackLocal: &no}, testPolicy(t))
	if err == nil || !strings.Contains(err.Error(), "unavailable") {
		t.Fatalf("err = %v, want hard failure", err)
	}
}

// 配置里写 "mask_paths": [] 必须落回默认遮罩，而不是"什么都不遮"。
func TestBuildRunnerTreatsEmptyMaskAsDefault(t *testing.T) {
	if testing.Short() {
		t.Skip("needs user namespaces")
	}
	ctx := context.Background()
	if err := sandbox.ProbeJail(ctx, ""); err != nil {
		t.Skipf("user namespaces unavailable: %v", err)
	}
	cfg := config.SandboxConfig{Backend: "namespaces", MaskPaths: []string{}}
	runner, describe, err := buildRunner(ctx, cfg, testPolicy(t))
	if err != nil {
		t.Fatalf("buildRunner: %v", err)
	}
	jail, ok := runner.(*sandbox.JailRunner)
	if !ok {
		t.Fatalf("runner type = %T, want *sandbox.JailRunner", runner)
	}
	if len(jail.MaskPaths()) == 0 {
		t.Fatalf("empty mask_paths disabled masking entirely (describe=%q)", describe)
	}
}

// 没给镜像属于配置错误，必须硬失败——即使 fallback_local 为 true。
func TestBuildRunnerMicroVMRequiresImage(t *testing.T) {
	_, _, err := buildRunner(context.Background(),
		config.SandboxConfig{Backend: "microsandbox"}, testPolicy(t))
	if err == nil || !strings.Contains(err.Error(), "sandbox.image") {
		t.Fatalf("err = %v, want a missing-image error", err)
	}
}

// 环境不支持（这里用"没编入 microvm"模拟）才允许回退，并且描述里要写清楚。
func TestBuildRunnerMicroVMFallsBackWithReason(t *testing.T) {
	_, describe, err := buildRunner(context.Background(),
		config.SandboxConfig{Backend: "microsandbox", Image: "alpine:3.19"}, testPolicy(t))
	if err != nil {
		t.Fatalf("fallback should not fail: %v", err)
	}
	if !strings.Contains(describe, "fallback") {
		t.Fatalf("describe = %q, want fallback label", describe)
	}
}
