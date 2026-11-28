package sandbox

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func newJail(t *testing.T, mask []string) *JailRunner {
	t.Helper()
	policy := DefaultPolicy()
	policy.WorkDir = t.TempDir()
	runner, err := NewJailRunner(JailConfig{Policy: policy, MaskPaths: mask})
	if err != nil {
		t.Fatalf("NewJailRunner: %v", err)
	}
	return runner
}

// 隔离参数必须覆盖 user/mount/pid/net 四类命名空间，且默认断网。
func TestJailUnshareArgs(t *testing.T) {
	runner := newJail(t, nil)
	args := strings.Join(runner.unshareArgs(), " ")
	for _, want := range []string{"--user", "--map-root-user", "--mount", "--pid", "--fork", "--mount-proc", "--kill-child", "--net"} {
		if !strings.Contains(args, want) {
			t.Fatalf("args %q missing %q", args, want)
		}
	}
	if !strings.HasSuffix(args, "-- sh -c "+jailScript+" sandbox") {
		t.Fatalf("payload invocation changed: %q", args[len(args)-60:])
	}

	// 显式允许联网时不加 --net（保留宿主网络命名空间）。
	policy := DefaultPolicy()
	netRunner, err := NewJailRunner(JailConfig{Policy: policy, Network: true})
	if err != nil {
		t.Fatalf("NewJailRunner: %v", err)
	}
	if strings.Contains(strings.Join(netRunner.unshareArgs(), " "), "--net") {
		t.Fatal("network=true must not add --net")
	}
}

// 默认遮罩要覆盖凭据目录、Windows 盘挂载点和 docker socket，
// 但不能整片遮掉 /home（否则工作区与 go 缓存一起没了）。
func TestJailDefaultMaskPaths(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	runner := newJail(t, nil)
	mask := strings.Join(runner.MaskPaths(), ",")
	for _, want := range []string{filepath.Join(home, ".ssh"), filepath.Join(home, ".aws"), "/root", "/mnt", "/var/run/docker.sock"} {
		if !strings.Contains(mask, want) {
			t.Fatalf("default mask %q missing %q", mask, want)
		}
	}
	for _, p := range runner.MaskPaths() {
		if p == "/home" {
			t.Fatal("masking all of /home takes the workspace and go cache with it")
		}
	}
	if desc := runner.Describe(); !strings.Contains(desc, "net=none") || !strings.Contains(desc, "masked=") {
		t.Fatalf("Describe = %q", desc)
	}

	// 显式空切片表示不遮罩（测试与特殊场景用）。
	empty := newJail(t, []string{})
	if len(empty.MaskPaths()) != 0 {
		t.Fatalf("explicit empty mask = %v, want none", empty.MaskPaths())
	}
}

func TestJailRejectsVetosSameAsLocal(t *testing.T) {
	runner := newJail(t, nil)
	ctx := context.Background()
	cases := map[string]string{
		"cat /etc/passwd":   "whitelist",
		"sh -c ls":          "shell",
		"ls; rm -rf /tmp":   "metacharacter",
		"/usr/bin/go build": "bare command name",
	}
	for command, want := range cases {
		if _, err := runner.Run(ctx, command); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("Run(%q) err = %v, want %q", command, err, want)
		}
	}
}

// 真正跑一次：命令成功、工作区可写、遮罩目录在沙箱内看不到内容、无网络出口。
func TestJailIsolatesFilesystemAndNetwork(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("namespace isolation is linux-only")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := ProbeJail(ctx, ""); err != nil {
		t.Skipf("user namespaces unavailable: %v", err)
	}

	workDir := t.TempDir()
	secretDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(secretDir, "key.txt"), []byte("TOPSECRET"), 0o600); err != nil {
		t.Fatalf("write secret: %v", err)
	}

	script := `import os, socket
masked = os.environ["PROBE_MASKED"]
print("masked=", len(os.listdir(masked)))
s = socket.socket(); s.settimeout(1)
try:
    s.connect(("1.1.1.1", 443))
    print("net=up")
except Exception:
    print("net=down")
open("jail-written.txt", "w").write("ok")
print("write=ok")
`
	if err := os.WriteFile(filepath.Join(workDir, "probe.py"), []byte(script), 0o644); err != nil {
		t.Fatalf("write probe: %v", err)
	}

	policy := DefaultPolicy()
	policy.WorkDir = workDir
	policy.Timeout = 15 * time.Second
	runner, err := NewJailRunner(JailConfig{Policy: policy, MaskPaths: []string{secretDir}})
	if err != nil {
		t.Fatalf("NewJailRunner: %v", err)
	}
	t.Setenv("PROBE_MASKED", secretDir)

	res, err := runner.RunArgv(ctx, []string{"python3", "probe.py"}, nil, workDir, 15*time.Second)
	if err != nil {
		t.Fatalf("RunArgv: %v (stderr=%s)", err, res.Stderr)
	}
	out := res.Stdout
	if !strings.Contains(out, "masked= 0") {
		t.Fatalf("masked dir leaked into jail:/n%s", out)
	}
	if !strings.Contains(out, "net=down") {
		t.Fatalf("network still reachable inside jail:/n%s", out)
	}
	if !strings.Contains(out, "write=ok") {
		t.Fatalf("workspace not writable inside jail:/n%s", out)
	}
	if _, err := os.Stat(filepath.Join(workDir, "jail-written.txt")); err != nil {
		t.Fatalf("write from jail did not reach the workspace: %v", err)
	}
	// 宿主侧原文件仍然在（遮罩只作用于子命名空间）。
	if data, err := os.ReadFile(filepath.Join(secretDir, "key.txt")); err != nil || string(data) != "TOPSECRET" {
		t.Fatalf("host file changed: %q err=%v", data, err)
	}
}

// 工作区正好在被遮罩路径下面时，遮罩必须让路，否则命令连 cwd 都进不去。
func TestJailSkipsMaskThatCoversWorkdir(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("namespace isolation is linux-only")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := ProbeJail(ctx, ""); err != nil {
		t.Skipf("user namespaces unavailable: %v", err)
	}

	parent := t.TempDir()
	workDir := filepath.Join(parent, "workspace")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	policy := DefaultPolicy()
	policy.WorkDir = workDir
	policy.Timeout = 15 * time.Second
	// parent 是 workDir 的祖先：必须被跳过。
	runner, err := NewJailRunner(JailConfig{Policy: policy, MaskPaths: []string{parent, "/root"}})
	if err != nil {
		t.Fatalf("NewJailRunner: %v", err)
	}
	if mask := runner.effectiveMask(workDir); len(mask) != 1 || mask[0] != "/root" {
		t.Fatalf("effectiveMask = %v, want only /root", mask)
	}

	res, err := runner.Run(ctx, "pwd")
	if err != nil {
		t.Fatalf("Run pwd: %v (stderr=%s)", err, res.Stderr)
	}
	if strings.TrimSpace(res.Stdout) == "" {
		t.Fatalf("pwd returned nothing: %+v", res)
	}
}
