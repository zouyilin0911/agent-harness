package sandbox

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestEchoAllowed(t *testing.T) {
	p := DefaultPolicy()
	p.WorkDir = t.TempDir()
	r, err := NewLocalRunner(p)
	if err != nil {
		t.Fatalf("NewLocalRunner: %v", err)
	}
	res, err := r.Run(context.Background(), "echo hello-harness")
	if err != nil {
		t.Fatalf("Run echo: %v", err)
	}
	if res.ExitCode != 0 {
		t.Fatalf("退出码 = %d，期望 0", res.ExitCode)
	}
	if !strings.Contains(res.Stdout, "hello-harness") {
		t.Fatalf("stdout = %q，未包含 hello-harness", res.Stdout)
	}
	if res.Truncated {
		t.Fatal("短输出不应被标记为截断")
	}
}

func TestRejectNonWhitelisted(t *testing.T) {
	p := DefaultPolicy()
	p.WorkDir = t.TempDir()
	r, err := NewLocalRunner(p)
	if err != nil {
		t.Fatalf("NewLocalRunner: %v", err)
	}
	_, err = r.Run(context.Background(), "rm -rf /tmp/not-allowed")
	if err == nil {
		t.Fatal("rm 不在白名单，应返回 error")
	}
	if !strings.Contains(err.Error(), "whitelist") {
		t.Fatalf("错误信息 = %q，应包含 whitelist", err.Error())
	}
}

func TestTimeoutKillsProcessGroup(t *testing.T) {
	p := Policy{
		AllowedCommands: []string{"sleep"},
		Timeout:         1 * time.Second,
		MaxOutputBytes:  8 * 1024,
		WorkDir:         t.TempDir(),
	}
	r, err := NewLocalRunner(p)
	if err != nil {
		t.Fatalf("NewLocalRunner: %v", err)
	}
	start := time.Now()
	_, err = r.Run(context.Background(), "sleep 5")
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("sleep 5 超时 1s，应返回 error")
	}
	if !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("错误信息 = %q，应包含 timed out", err.Error())
	}
	if elapsed > 4*time.Second {
		t.Fatalf("超时耗时 %s，进程组似乎未被强杀", elapsed)
	}
}

func TestCatRemovedFromWhitelist(t *testing.T) {
	p := DefaultPolicy()
	p.WorkDir = t.TempDir()
	r, err := NewLocalRunner(p)
	if err != nil {
		t.Fatalf("NewLocalRunner: %v", err)
	}
	if _, err := r.Run(context.Background(), "cat /etc/passwd"); err == nil || !strings.Contains(err.Error(), "whitelist") {
		t.Fatalf("cat should be rejected by whitelist, err = %v", err)
	}
}

func TestCommandPathRejected(t *testing.T) {
	p := DefaultPolicy()
	p.WorkDir = t.TempDir()
	r, err := NewLocalRunner(p)
	if err != nil {
		t.Fatalf("NewLocalRunner: %v", err)
	}
	for _, command := range []string{"./go version", "/usr/bin/go version"} {
		if _, err := r.Run(context.Background(), command); err == nil || !strings.Contains(err.Error(), "bare command name") {
			t.Fatalf("%q should be rejected as path, err = %v", command, err)
		}
	}
}

func TestOutputTruncated(t *testing.T) {
	p := Policy{
		AllowedCommands: []string{"echo"},
		Timeout:         5 * time.Second,
		MaxOutputBytes:  10,
		WorkDir:         t.TempDir(),
	}
	r, err := NewLocalRunner(p)
	if err != nil {
		t.Fatalf("NewLocalRunner: %v", err)
	}
	res, err := r.Run(context.Background(), "echo 0123456789abcdef")
	if err != nil {
		t.Fatalf("Run echo: %v", err)
	}
	if !res.Truncated {
		t.Fatal("输出超过 10 字节，Truncated 应为 true")
	}
	if !strings.Contains(res.Stdout, "output truncated") {
		t.Fatalf("stdout = %q，应包含截断提示", res.Stdout)
	}
}

// TestRejectShellInjection 是安全回归测试：
// 白名单只校验第一个词，如果不拦 shell 元字符，`ls; rm -rf x` 会绕过白名单。
func TestRejectShellInjection(t *testing.T) {
	p := DefaultPolicy()
	p.WorkDir = t.TempDir()
	r, err := NewLocalRunner(p)
	if err != nil {
		t.Fatalf("NewLocalRunner: %v", err)
	}
	cases := []string{
		"ls; rm -rf /tmp/x",
		"ls && rm -rf /tmp/x",
		"echo $(rm -rf /tmp/x)",
		"echo `whoami`",
		"echo x > /tmp/x",
		"echo x | sh",
		"ls\nrm -rf /tmp/x",
	}
	for _, c := range cases {
		if _, err := r.Run(context.Background(), c); err == nil {
			t.Fatalf("命令 %q 应被拒绝（shell 注入），但执行成功了", c)
		} else if !strings.Contains(err.Error(), "metacharacter") {
			t.Fatalf("命令 %q 的错误信息 = %q，应提示 metacharacter", c, err.Error())
		}
	}

	// 对照：不带元字符的同名命令必须能跑。
	if _, err := r.Run(context.Background(), "echo ok"); err != nil {
		t.Fatalf("普通命令 echo ok 不应被拒: %v", err)
	}
}

// TestShellNeverAllowed 是 4 次安全回归：
// 把 sh 放进任何白名单都会让 `sh -c "..."` 绕过元字符检查，所以两个入口都硬禁 shell。
func TestShellNeverAllowed(t *testing.T) {
	p := DefaultPolicy()
	p.WorkDir = t.TempDir()
	// 即使调用方手滑把 sh 配进白名单，也必须被拒。
	p.AllowedCommands = append(p.AllowedCommands, "sh", "bash")
	p.ArgvAllowedCommands = append(p.ArgvAllowedCommands, "sh", "bash")
	r, err := NewLocalRunner(p)
	if err != nil {
		t.Fatalf("NewLocalRunner: %v", err)
	}

	if _, err := r.Run(context.Background(), `sh -c "echo pwned"`); err == nil {
		t.Fatal("string entrypoint must reject sh")
	}
	if _, err := r.RunArgv(context.Background(), []string{"sh", "-c", "echo pwned"}, nil, t.TempDir(), time.Second); err == nil {
		t.Fatal("argv entrypoint must reject sh")
	}
	if _, err := r.RunArgv(context.Background(), []string{"python3", "-c", "print(1)"}, nil, t.TempDir(), 5*time.Second); err == nil {
		t.Fatal("argv entrypoint must reject -c flag")
	}
}

func TestGitCeilingPreventsParentRepoDiscovery(t *testing.T) {
	parent := t.TempDir()
	sub := filepath.Join(parent, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatalf("mkdir sub: %v", err)
	}
	if output, err := exec.Command("git", "init", parent).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v (%s)", err, output)
	}

	// sanity check：不设置 ceiling 时，子目录能发现父仓库。
	sanity := exec.Command("git", "rev-parse", "--is-inside-work-tree")
	sanity.Dir = sub
	out, err := sanity.Output()
	if err != nil || strings.TrimSpace(string(out)) != "true" {
		t.Fatalf("sanity rev-parse = %q, err = %v; want true", string(out), err)
	}

	p := DefaultPolicy()
	p.WorkDir = sub
	p.ArgvAllowedCommands = append(p.ArgvAllowedCommands, "git")
	r, err := NewLocalRunner(p)
	if err != nil {
		t.Fatalf("NewLocalRunner: %v", err)
	}

	res, err := r.Run(context.Background(), "git rev-parse --is-inside-work-tree")
	if err != nil {
		t.Fatalf("Run git: %v", err)
	}
	if res.ExitCode == 0 && strings.TrimSpace(res.Stdout) == "true" {
		t.Fatalf("String entrypoint discovered parent repo: %q", res.Stdout)
	}

	res, err = r.RunArgv(context.Background(), []string{"git", "rev-parse", "--is-inside-work-tree"}, nil, sub, 5*time.Second)
	if err != nil {
		t.Fatalf("RunArgv git: %v", err)
	}
	if res.ExitCode == 0 && strings.TrimSpace(res.Stdout) == "true" {
		t.Fatalf("Argv entrypoint discovered parent repo: %q", res.Stdout)
	}
}

// TestRunArgvPython 验证非 shell 的 argv 执行路径可用（learned tool 走这条）。
func TestRunArgvPython(t *testing.T) {
	p := DefaultPolicy()
	r, err := NewLocalRunner(p)
	if err != nil {
		t.Fatalf("NewLocalRunner: %v", err)
	}
	dir := t.TempDir()
	script := "import sys,json\nprint('words=' + str(len(json.load(sys.stdin)['text'].split())))\n"
	if err := os.WriteFile(filepath.Join(dir, "main.py"), []byte(script), 0o644); err != nil {
		t.Fatalf("写脚本: %v", err)
	}
	res, err := r.RunArgv(context.Background(), []string{"python3", "main.py"},
		[]byte(`{"text":"a b c"}`), dir, 10*time.Second)
	if err != nil {
		t.Fatalf("RunArgv: %v", err)
	}
	if res.ExitCode != 0 || !strings.Contains(res.Stdout, "words=3") {
		t.Fatalf("exit=%d stdout=%q, want words=3", res.ExitCode, res.Stdout)
	}
}
