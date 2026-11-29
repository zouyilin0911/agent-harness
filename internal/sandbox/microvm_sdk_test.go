//go:build linux && cgo && microvm

package sandbox

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

// 真机 e2e：需要 kvm、已装/预置的 runtime，以及一个能拉到的镜像。
//
//	AI_AGENT_MICROVM_E2E=1 \
//	AI_AGENT_MICROVM_IMAGE=docker.m.daocloud.io/library/alpine:3.19 \
//	MSB_PATH=/path/msb MSB_LIBKRUNFW_PATH=/path/libkrunfw.so \
//	go test -tags microvm ./internal/sandbox -run TestMicroVMRealVM -v
//
// 默认跳过：它会起一台真 VM、拉镜像，属于慢测试。
func TestMicroVMRealVM(t *testing.T) {
	if os.Getenv("AI_AGENT_MICROVM_E2E") != "1" {
		t.Skip("set AI_AGENT_MICROVM_E2E=1 to run the real VM test")
	}
	image := os.Getenv("AI_AGENT_MICROVM_IMAGE")
	if image == "" {
		t.Skip("set AI_AGENT_MICROVM_IMAGE to an image the host can pull")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	if err := ProbeMicroVM(ctx, MicroVMConfig{Policy: DefaultPolicy(), Image: image}); err != nil {
		t.Skipf("microvm unavailable: %v", err)
	}

	policy := DefaultPolicy()
	// 测试要看内核与文件内容，把 uname/cat 临时加进白名单（生产默认不变）。
	policy.AllowedCommands = append(policy.AllowedCommands, "uname", "cat", "touch")
	policy.WorkDir = t.TempDir()
	policy.Timeout = 60 * time.Second
	if err := os.WriteFile(policy.WorkDir+"/hello.txt", []byte("from-host"), 0o644); err != nil {
		t.Fatal(err)
	}

	runner, err := NewMicroVMRunner(ctx, MicroVMConfig{
		Policy:        policy,
		Image:         image,
		MSBPath:       os.Getenv("MSB_PATH"),
		LibkrunfwPath: os.Getenv("MSB_LIBKRUNFW_PATH"),
	})
	if err != nil {
		t.Fatalf("NewMicroVMRunner: %v", err)
	}
	defer runner.Close()

	// 命令在 VM 里跑：uname 是 VM 内核，不是宿主内核。
	res, err := runner.Run(ctx, "uname -a")
	if err != nil {
		t.Fatalf("Run uname: %v (stderr=%s)", err, res.Stderr)
	}
	if !strings.Contains(res.Stdout, "Linux") {
		t.Fatalf("uname output = %q", res.Stdout)
	}

	// 工作区挂载：能看到宿主写进去的文件，写回去的文件宿主也能看到。
	res, err = runner.Run(ctx, "cat hello.txt")
	if err != nil || !strings.Contains(res.Stdout, "from-host") {
		t.Fatalf("mounted file not visible in VM: %q err=%v", res.Stdout, err)
	}
	// 元字符被禁止，所以用 touch 验证"VM 里的写能落到宿主"。
	if _, err := runner.Run(ctx, "touch from-vm.txt"); err != nil {
		t.Fatalf("write from VM: %v", err)
	}
	if _, err := os.Stat(policy.WorkDir + "/from-vm.txt"); err != nil {
		t.Fatalf("write did not reach the host: %v", err)
	}

	// 宿主文件系统不在 VM 里（只挂了工作区）：VM 里 /etc/hostname
	// 与宿主内容不同，且看不到宿主的 /etc/passwd 用户表。
	hostHostname, _ := os.ReadFile("/etc/hostname")
	res, _ = runner.Run(ctx, "cat /etc/hostname")
	if strings.TrimSpace(res.Stdout) != "" && strings.TrimSpace(res.Stdout) == strings.TrimSpace(string(hostHostname)) {
		t.Fatalf("host /etc/hostname leaked into the VM: %q", res.Stdout)
	}
	res, err = runner.Run(ctx, "cat /etc/passwd")
	if err != nil {
		t.Fatalf("cat passwd in VM: %v", err)
	}
	if strings.Contains(res.Stdout, "zouyilin") {
		t.Fatalf("host /etc/passwd leaked into the VM: %q", res.Stdout)
	}
}
