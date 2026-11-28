package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// jailScript 在隔离出来的命名空间里先把敏感路径用空 tmpfs 盖住，再执行真正的命令。
//
// 遮罩列表走环境变量而不是位置参数：路径里可能有空格，env 不会被 shell 拆分；
// 真正的命令走 "$@"，也不经过任何拼接，所以 agent 的命令字符串无法影响这段脚本。
const jailScript = `set -e
if [ -n "${SANDBOX_MASK:-}" ]; then
	old_ifs=$IFS
	IFS='
'
	for p in $SANDBOX_MASK; do
		[ -n "$p" ] || continue
		[ -e "$p" ] || continue
		mkdir -p "$p" 2>/dev/null || continue
		mount -t tmpfs -o size=1m,mode=000 none "$p" 2>/dev/null || echo "sandbox: mask $p failed" >&2
	done
	IFS=$old_ifs
	unset SANDBOX_MASK
fi
exec "$@"`

// DefaultMaskPaths 是命名空间隔离默认遮罩的路径。
//
// 只遮**具体敏感项**，不遮整个 /home：工作区经常就在 /home 下，遮掉家目录
// 会把 cwd 一起藏掉（exec 直接 chdir 失败），同时 go/npm 的缓存也没了。
//
// 为什么要遮罩而不是"只挂载白名单"：非特权用户命名空间里 bind mount 宿主的
// /usr、/etc 会因 mount 被上层命名空间锁定而失败（本机实测 EPERM），
// 所以这里走反向做法——保留宿主根，把不该被 agent 看到的地方用空 tmpfs 盖掉。
// 隔离强度弱于 bwrap/chroot，但换来的是在 WSL 这类受限环境里确实能跑起来。
func DefaultMaskPaths() []string {
	paths := []string{
		"/root",                // root 家目录（工作区在 /root 下时由 effectiveMask 跳过）
		"/mnt",                 // WSL 挂进来的 Windows 盘
		"/media",               // 可移动介质
		"/var/run/docker.sock", // 容器逃逸入口
		"/run/docker.sock",
		"/dev/kvm", // 阻止在沙箱里再开 microVM
	}
	// 凭据目录：只遮这些，家目录其余部分（含 go module cache）保持可用。
	if home := strings.TrimSpace(os.Getenv("HOME")); home != "" && home != "/" {
		for _, name := range []string{".ssh", ".aws", ".gnupg", ".docker", ".kube", ".netrc", ".npmrc"} {
			paths = append(paths, filepath.Join(home, name))
		}
	}
	return paths
}

// JailConfig 是命名空间隔离后端的参数。
type JailConfig struct {
	Policy Policy
	// MaskPaths 覆盖默认遮罩列表；为空时用 DefaultMaskPaths。
	// 设为非 nil 的空切片表示"不遮罩任何路径"（仅用于测试）。
	MaskPaths []string
	// Network 为 true 时保留宿主网络命名空间；默认 false（新 netns，只有 lo 且 down）。
	Network bool
	// UnsharePath 可指定 unshare 可执行文件；为空时从 PATH 查找。
	UnsharePath string
}

// JailRunner 用 Linux 命名空间执行命令：独立 mount/pid/net/user 命名空间，
// 敏感路径用 tmpfs 遮罩。
//
// 与 LocalRunner 的分工：白名单、元字符、超时、进程组强杀、输出截断完全一致
// （共用 checkStringCommand / checkArgvCommand / runProcess），差别只在
// "命令跑在哪个命名空间里"。所以两者可以互换，由配置选择。
type JailRunner struct {
	policy      Policy
	maskPaths   []string
	network     bool
	unsharePath string
}

// NewJailRunner 创建命名空间隔离执行器。不会执行探测，探测由 ProbeJail 负责——
// 组合根可以先探测再决定是否回退，而不是在这里直接失败。
func NewJailRunner(cfg JailConfig) (*JailRunner, error) {
	if err := cfg.Policy.Validate(); err != nil {
		return nil, err
	}
	unshare, err := resolveUnshare(cfg.UnsharePath)
	if err != nil {
		return nil, err
	}
	mask := cfg.MaskPaths
	if mask == nil {
		mask = DefaultMaskPaths()
	}
	return &JailRunner{
		policy:      cfg.Policy,
		maskPaths:   append([]string(nil), mask...),
		network:     cfg.Network,
		unsharePath: unshare,
	}, nil
}

// Policy 返回策略副本。
func (r *JailRunner) Policy() Policy { return r.policy }

// MaskPaths 返回实际生效的遮罩路径。
func (r *JailRunner) MaskPaths() []string { return append([]string(nil), r.maskPaths...) }

// Describe 供启动日志说明当前隔离级别。
func (r *JailRunner) Describe() string {
	net := "none"
	if r.network {
		net = "host"
	}
	return fmt.Sprintf("namespaces(user/mount/pid/net=%s), masked=%d paths", net, len(r.maskPaths))
}

// ProbeJail 探测当前内核/权限是否允许创建用户命名空间。
//
// 结果决定组合根的选择：探测失败说明这台机器（或 CI 容器）禁用了 user ns，
// 此时要么报错退出，要么按配置回退到 LocalRunner。
func ProbeJail(ctx context.Context, unsharePath string) error {
	unshare, err := resolveUnshare(unsharePath)
	if err != nil {
		return err
	}
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	// 探测参数与真实执行保持一致（包含 mount/pid/proc/kill-child），
	// 否则会出现"探测通过、真正跑起来才失败"的假阳性。
	cmd := exec.CommandContext(probeCtx, unshare,
		"--user", "--map-root-user", "--mount", "--pid", "--fork", "--mount-proc", "--kill-child",
		"--", "true")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("sandbox: user namespaces unavailable (%v): %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// unshareArgs 构造隔离前缀（不含实际命令）。
func (r *JailRunner) unshareArgs() []string {
	args := []string{
		"--user", "--map-root-user",
		"--mount",
		"--pid", "--fork", "--mount-proc",
		"--propagation", "private",
		"--kill-child",
	}
	if !r.network {
		args = append(args, "--net")
	}
	return append(args, "--", "sh", "-c", jailScript, "sandbox")
}

// effectiveMask 过滤掉"会连工作区一起藏掉"的遮罩项。
//
// 判据只看祖先关系：workDir 等于某个遮罩路径、或位于其下时跳过该项，
// 否则 chdir 进去就是空 tmpfs。遮罩在 workDir 内部仍然允许（比如 workDir/.secrets）。
func (r *JailRunner) effectiveMask(workDir string) []string {
	if workDir == "" {
		workDir = r.policy.WorkDir
	}
	absWork, err := filepath.Abs(workDir)
	if err != nil {
		return r.maskPaths
	}
	out := make([]string, 0, len(r.maskPaths))
	for _, p := range r.maskPaths {
		if p == "" {
			continue
		}
		absMask, merr := filepath.Abs(p)
		if merr == nil && coversPath(absMask, absWork) {
			continue
		}
		out = append(out, p)
	}
	return out
}

// coversPath 判断 dir 是否等于 path 或包含 path。
func coversPath(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	if err != nil {
		return false
	}
	return rel == "." || (!strings.HasPrefix(rel, "..") && rel != "")
}

// jailEnv 返回透传给子进程的环境：宿主环境 + 遮罩列表 + git 加固变量。
func (r *JailRunner) jailEnv(workDir string) []string {
	env := append([]string(nil), os.Environ()...)
	if mask := r.effectiveMask(workDir); len(mask) > 0 {
		env = append(env, "SANDBOX_MASK="+strings.Join(mask, "\n"))
	}
	if workDir == "" {
		workDir = "."
	}
	if abs, err := filepath.Abs(workDir); err == nil {
		env = append(env, "GIT_CEILING_DIRECTORIES="+filepath.Dir(abs))
	}
	return append(env, "GIT_TERMINAL_PROMPT=0")
}

// Run 在命名空间里执行单条命令（白名单与元字符规则同 LocalRunner）。
func (r *JailRunner) Run(ctx context.Context, command string) (Result, error) {
	command = strings.TrimSpace(command)
	result := Result{Command: command}
	if err := checkStringCommand(r.policy, command); err != nil {
		return result, err
	}

	workDir := r.policy.WorkDir
	args := append(r.unshareArgs(), "sh", "-c", command)
	return runProcess(ctx, r.policy.Timeout, r.policy.MaxOutputBytes, command, func(runCtx context.Context) *exec.Cmd {
		c := exec.CommandContext(runCtx, r.unsharePath, args...)
		if workDir != "" {
			c.Dir = workDir
		}
		c.Env = r.jailEnv(workDir)
		return c
	})
}

// RunArgv 在命名空间里执行 argv（不经 sh -c），stdin 原样传入。
func (r *JailRunner) RunArgv(ctx context.Context, argv []string, stdin []byte, workDir string, timeout time.Duration) (Result, error) {
	command := strings.Join(argv, " ")
	result := Result{Command: command}
	if err := checkArgvCommand(r.policy, argv); err != nil {
		return result, err
	}
	if timeout <= 0 {
		timeout = r.policy.Timeout
	}

	effectiveWorkDir := workDir
	if effectiveWorkDir == "" {
		effectiveWorkDir = r.policy.WorkDir
	}
	args := append(r.unshareArgs(), argv...)
	return runProcess(ctx, timeout, r.policy.MaxOutputBytes, command, func(runCtx context.Context) *exec.Cmd {
		c := exec.CommandContext(runCtx, r.unsharePath, args...)
		if effectiveWorkDir != "" {
			c.Dir = effectiveWorkDir
		}
		c.Env = r.jailEnv(effectiveWorkDir)
		if stdin != nil {
			c.Stdin = bytes.NewReader(stdin)
		}
		return c
	})
}

func resolveUnshare(explicit string) (string, error) {
	if strings.TrimSpace(explicit) != "" {
		return explicit, nil
	}
	path, err := exec.LookPath("unshare")
	if err != nil {
		return "", errors.New("sandbox: unshare not found in PATH (util-linux is required for namespace isolation)")
	}
	return path, nil
}
