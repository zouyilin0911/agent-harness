package sandbox

import (
	"context"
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
