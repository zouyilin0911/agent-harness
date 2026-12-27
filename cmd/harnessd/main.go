// Command harnessd 是 harness 的常驻服务壳：一个进程持有 N 个会话状态机，
// Web / CLI attach / 桌面壳作为薄客户端连入。骨架阶段实现握手、能力协商、
// 租约与空闲退出；业务方法按 M2–M5 逐步填充（见 docs/harnessd-architecture.md）。
package main

import (
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/zouyilin0911/agent-harness/internal/config"
	"github.com/zouyilin0911/agent-harness/internal/daemon"
	"github.com/zouyilin0911/agent-harness/internal/engine"
	"github.com/zouyilin0911/agent-harness/internal/insight"
	"github.com/zouyilin0911/agent-harness/internal/llm"
	"github.com/zouyilin0911/agent-harness/internal/protocol"
	"github.com/zouyilin0911/agent-harness/internal/skills"
)

const version = "0.1.0"

type options struct {
	addr        string
	dataDir     string
	workDir     string
	configPath  string
	fake        bool
	fakeApprove bool
	idleTimeout time.Duration
	leaseTTL    time.Duration
	pin         string
}

func parseFlags() options {
	var o options
	flag.StringVar(&o.addr, "addr", "127.0.0.1:19380", "listen address (local only in v1)")
	flag.StringVar(&o.dataDir, "data-dir", "var", "runtime data directory")
	flag.StringVar(&o.workDir, "dir", ".", "agent working directory for tools")
	flag.StringVar(&o.configPath, "config", "", "path to config.json")
	flag.BoolVar(&o.fake, "fake", false, "use the offline fake provider (no api_key needed)")
	flag.BoolVar(&o.fakeApprove, "fake-approve", false, "offline demo script that triggers a remote approval (for M3 smoke)")
	flag.DurationVar(&o.idleTimeout, "idle-timeout", 30*time.Minute, "idle exit wait when no leases/turns; 0 = never exit")
	flag.DurationVar(&o.leaseTTL, "lease-ttl", 2*time.Minute, "client lease TTL; heartbeat renews")
	flag.StringVar(&o.pin, "pin", "", "comma-separated system pins that keep daemon alive (e.g. automations,channel:feishu)")
	flag.Parse()
	return o
}

func main() {
	os.Exit(run())
}

func run() int {
	o := parseFlags()

	dataDir, err := filepath.Abs(o.dataDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "resolve data-dir failed: %v\n", err)
		return 1
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "create data-dir failed: %v\n", err)
		return 1
	}

	// 单实例锁：拿不到锁说明已有 daemon 在跑，打印其 pid 后退出。
	lock, err := acquireLock(filepath.Join(dataDir, "harnessd.pid"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer lock.release()

	// 能力集：会话闭环 + 远程审批 + 数据页 + 工作区/文件查看与操作已实现；
	// background 尚无真实后台任务系统，保持 false（协议层返回空列表兼容旧客户端）。
	caps := protocol.CapabilitySet{
		Threads: true, Turns: true, Events: true, Config: true, Approval: true,
		Usage: true, Monitor: true, Audit: true, Workspaces: true, Files: true,
	}
	workDir, err := filepath.Abs(o.workDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "resolve work-dir failed: %v\n", err)
		return 1
	}
	var server *daemon.Server
	shutdownCh := make(chan struct{}, 1)
	server = daemon.NewServer(daemon.Config{
		IdleTimeout: o.idleTimeout,
		LeaseTTL:    o.leaseTTL,
		ServerName:  "harnessd",
		Version:     version,
		WorkDir:     workDir,
	}, caps, func() {
		select {
		case shutdownCh <- struct{}{}:
		default:
		}
	})
	// 加载配置 → 解析凭据 → 构建 provider → 注入真实执行内核。
	// 凭据只在 daemon 侧解析，永不通过协议回传（D8）。
	loaded, err := config.Load(o.configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "load config failed: %v\n", err)
		return 1
	}
	cfg := config.ApplyEnv(*loaded)
	// M4：把真实配置视图与事实源注入 daemon，供 config.get / usage.summary / monitor.snapshot 使用。
	cfgView := insight.ConfigSnapshot(cfg)
	server.SetInsightSource(dataDir, cfg.Sandbox.Backend, &cfgView)
	skillsDir := strings.TrimSpace(cfg.Harness.SkillsHome)
	if skillsDir == "" {
		if home, herr := skills.DefaultHome(); herr == nil {
			skillsDir = home
		}
	}
	server.SetSkillsDir(skillsDir)
	// 与 RealRunner（assembly.go）一致，同时暴露项目级技能目录。
	if projectSkills := strings.TrimSpace(cfg.Harness.SkillsDir); projectSkills != "" {
		server.SetProjectSkillsDir(filepath.Join(workDir, projectSkills))
	}
	apiKey, _ := cfg.ResolveAPIKeyWithFiles(config.DefaultEnvFiles()...)
	provider, model, err := engine.BuildProvider(o.fake, cfg, apiKey)
	if err != nil {
		fmt.Fprintf(os.Stderr, "build provider failed: %v\n", err)
		return 1
	}
	if o.fakeApprove {
		// M3 演示：预置目标文件 + 用 delete 脚本触发审批（仅离线冒烟用）。
		target := filepath.Join(workDir, "approve-demo.txt")
		if err := os.MkdirAll(workDir, 0o755); err != nil {
			fmt.Fprintf(os.Stderr, "create work-dir failed: %v\n", err)
			return 1
		}
		if err := os.WriteFile(target, []byte("demo\n"), 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "create approval demo file failed: %v\n", err)
			return 1
		}
		provider = llm.NewFakeProvider(engine.ApprovalDemoScript("approve-demo.txt")...)
		model = "fake"
	}
	realRunner, err := engine.NewRealRunner(engine.RealConfig{
		Cfg: cfg, Provider: provider, DataDir: dataDir, WorkDir: workDir, Model: model,
		Authorizer: server.ApprovalAuthorizer(),
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "init real runner failed: %v\n", err)
		return 1
	}
	defer realRunner.Close()
	server.SetRunner(realRunner)

	ln, err := net.Listen("tcp", o.addr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "listen %s failed: %v\n", o.addr, err)
		return 1
	}
	defer ln.Close()

	// 系统级常驻理由（定时任务 / 消息通道后续会自行 Pin/Unpin）。
	for _, reason := range strings.Split(o.pin, ",") {
		server.Pin(reason)
	}

	// 空闲监视器初始进入"无连接"观察；首个连接或系统 pin 会取消倒计时。
	server.ObserveIdle()

	fmt.Printf("harnessd %s listening on %s (ws path /ws, data-dir=%s idle=%s lease-ttl=%s pins=%v)\n",
		version, ln.Addr(), dataDir, o.idleTimeout, o.leaseTTL, server.Pinned())

	// 信号：SIGINT/SIGTERM 优雅关闭。
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		_ = daemon.ServeWS(ln, "/ws", func(connID string, c daemon.Conn) {
			_ = server.HandleConn(connID, c)
		})
	}()

	select {
	case <-sigCh:
		fmt.Fprintln(os.Stderr, "harnessd: signal received, shutting down")
	case <-shutdownCh:
		fmt.Fprintln(os.Stderr, "harnessd: idle timeout, shutting down")
	}

	ln.Close()
	return 0
}

// pidLock 是基于 O_EXCL 的单实例锁 + pid 文件。
type pidLock struct {
	path string
	f    *os.File
}

func acquireLock(path string) (*pidLock, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		if os.IsExist(err) {
			pid, readErr := os.ReadFile(path)
			if readErr == nil && pidAlive(strings.TrimSpace(string(pid))) {
				return nil, fmt.Errorf("harnessd already running (pid %s); remove %s if stale", strings.TrimSpace(string(pid)), path)
			}
			// 陈旧 pid 文件：清理后重试一次。
			_ = os.Remove(path)
			f, err = os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		}
		if err != nil {
			return nil, fmt.Errorf("acquire lock failed: %w", err)
		}
	}
	_, _ = fmt.Fprintln(f, strconv.Itoa(os.Getpid()))
	return &pidLock{path: path, f: f}, nil
}

func (l *pidLock) release() {
	if l.f != nil {
		_ = l.f.Close()
	}
	_ = os.Remove(l.path)
}

func pidAlive(raw string) bool {
	pid, err := strconv.Atoi(raw)
	if err != nil || pid <= 0 {
		return false
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	// signal 0 只探测存活，不真正发送信号。
	return proc.Signal(syscall.Signal(0)) == nil
}
