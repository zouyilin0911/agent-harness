package main

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/zouyilin0911/agent-harness/internal/termio"
)

// options 是一次运行的全部命令行输入。
// run() 只负责解析 → 装配 → 执行，具体阶段在 config_setup / layout / commands / session 里。
type options struct {
	// 任务与模式
	task        string
	fake        bool
	interactive bool
	dag         bool
	dagDemo     bool
	learn       bool

	// 路径
	workDir   string
	dataDir   string
	memoryDir string
	skillsDir string
	mcpDir    string

	// 软件运行目录（空 = 默认 ~/.ai_agent/...）
	skillsHome string
	mcpHome    string

	// 预算与上下文
	memoryBudget  int
	maxSteps      int
	maxTokens     int
	contextLimit  int
	compactTokens int
	toolResultLen int
	maxParallel   int

	// 本地命令（执行完即退出）
	reindex         bool
	recall          string
	skillsInstall   string
	skillsRemove    string
	skillsStatus    string
	skillsSmoke     string
	skillsList      bool
	skillsForce     bool
	mcpInstall      string
	mcpAdd          string
	mcpRemove       string
	mcpList         bool
	mcpTest         bool
	mcpForce        bool
	approvalsList   bool
	approvalsRevoke string

	// 授权与 provider
	autoApprove      bool
	configPath       string
	policyPath       string
	sandboxBackend   string
	sandboxNetwork   bool
	sandboxImage     string
	sandboxCPUs      int
	sandboxMemory    int
	sandboxMSB       string
	sandboxKrunfw    string
	record           bool
	evalDir          string
	evalUpdate       bool
	envFile          string
	modelOverride    string
	webSearch        string
	langfuse         bool
	langfuseEndpoint string

	// 只读观测命令（对齐网页端数据页 / 设置页，不启动 LLM）
	insightUsage      bool
	insightMonitor    bool
	insightAudit      bool
	insightConfigShow bool
	insightRange      string
	insightAuditKind  string
	insightAuditLimit int
	insightJSON       bool

	// 输出
	colorMode string
	verbose   bool
	quiet     bool
}

// parseFlags 注册并解析全部命令行参数。
func parseFlags() options {
	var o options

	flag.StringVar(&o.task, "task", "", "required task description")
	flag.BoolVar(&o.fake, "fake", false, "use the offline fake provider")
	flag.StringVar(&o.workDir, "dir", "var/sandboxes/demo", "agent working directory")
	flag.StringVar(&o.dataDir, "data-dir", "var", "runtime data directory (events, logs, derived index)")
	flag.StringVar(&o.memoryDir, "memory-dir", "memory", "Markdown memory root (user/, project/, session/)")
	flag.IntVar(&o.memoryBudget, "memory-budget", 0, "char budget for injected long-term memory (0 = config/default)")
	flag.BoolVar(&o.reindex, "reindex", false, "rebuild the derived memory index and exit")
	flag.StringVar(&o.recall, "recall", "", "search long-term memory and exit")
	flag.StringVar(&o.skillsDir, "skills-dir", "skills", "project skills directory (highest precedence)")
	flag.StringVar(&o.skillsHome, "skills-home", "", "installed skills directory (default ~/.ai_agent/skills)")
	flag.StringVar(&o.skillsInstall, "skills-install", "", "install a skill from a directory, .zip/.tar.gz, http(s) URL or git repo, then exit")
	flag.StringVar(&o.skillsRemove, "skills-remove", "", "remove an installed skill by name, then exit")
	flag.StringVar(&o.skillsStatus, "skills-status", "", "override installed status: draft|validated|trusted")
	flag.StringVar(&o.skillsSmoke, "skills-smoke", "", "JSON arguments for a smoke test after install (draft becomes validated)")
	flag.BoolVar(&o.skillsList, "skills-list", false, "list skills in the project and installed directories, then exit")
	flag.BoolVar(&o.skillsForce, "skills-force", false, "overwrite an existing skill when installing")
	flag.StringVar(&o.mcpDir, "mcp-dir", ".mcp", "project mcp servers directory (highest precedence)")
	flag.StringVar(&o.mcpHome, "mcp-home", "", "installed mcp directory (default ~/.ai_agent/mcp)")
	flag.StringVar(&o.mcpInstall, "mcp-install", "", "install mcp server(s) from a directory or .json config, then exit")
	flag.StringVar(&o.mcpAdd, "mcp-add", "", "register an mcp server from inline JSON, then exit")
	flag.StringVar(&o.mcpRemove, "mcp-remove", "", "remove an installed mcp server by name, then exit")
	flag.BoolVar(&o.mcpList, "mcp-list", false, "list configured mcp servers, then exit")
	flag.BoolVar(&o.mcpTest, "mcp-test", false, "connect to every mcp server and print its tools, then exit")
	flag.BoolVar(&o.mcpForce, "mcp-force", false, "overwrite an existing mcp server when installing")
	flag.BoolVar(&o.autoApprove, "auto", false, "auto-approve low-risk reversible actions (workspace writes); deletes/exec/software-dir writes still ask")
	flag.BoolVar(&o.approvalsList, "approvals-list", false, "list granted approvals (session + persisted), then exit")
	flag.StringVar(&o.approvalsRevoke, "approvals-revoke", "", "revoke approvals by key, tool name or target path, then exit")
	flag.StringVar(&o.configPath, "config", "", "path to config.json")
	flag.StringVar(&o.policyPath, "policy", "", "path to policy.json (allow/deny/ask rules; default ~/.ai_agent/policy.json)")
	flag.StringVar(&o.sandboxBackend, "sandbox", "", "command sandbox backend: local (default) or namespaces (linux user/mount/pid/net isolation)")
	flag.BoolVar(&o.sandboxNetwork, "sandbox-network", false, "with -sandbox namespaces: keep host networking instead of the default empty netns")
	flag.StringVar(&o.sandboxImage, "sandbox-image", "", "with -sandbox microsandbox: OCI image for the VM (must contain the commands you allow)")
	flag.IntVar(&o.sandboxCPUs, "sandbox-cpus", 0, "with -sandbox microsandbox: vCPUs (default 1)")
	flag.IntVar(&o.sandboxMemory, "sandbox-memory", 0, "with -sandbox microsandbox: memory in MiB (default 512)")
	flag.StringVar(&o.sandboxMSB, "sandbox-msb", "", "with -sandbox microsandbox: path to a pre-installed msb binary (skips the GitHub runtime download)")
	flag.StringVar(&o.sandboxKrunfw, "sandbox-libkrunfw", "", "with -sandbox microsandbox: path to a pre-installed libkrunfw.so (must be given together with -sandbox-msb)")

	// 评测：录像与重放。
	flag.BoolVar(&o.record, "record", false, "record full assistant messages in llm.response so the run can be replayed later (bigger event log)")
	flag.StringVar(&o.evalDir, "eval", "", "run replay-based eval cases from this directory and exit non-zero on regression")
	flag.BoolVar(&o.evalUpdate, "eval-update", false, "with -eval: rewrite golden.json from the current replay result")
	flag.StringVar(&o.envFile, "env-file", "", "extra dotenv file to read the API key from")
	flag.StringVar(&o.modelOverride, "model", "", "override the configured model")
	flag.BoolVar(&o.learn, "learn", false, "enable the create_tool builtin")
	flag.BoolVar(&o.dagDemo, "dag-demo", false, "run the DAG scheduler demo")
	flag.BoolVar(&o.dag, "dag", false, "run the planner + scheduler + sub-agent pipeline")
	flag.BoolVar(&o.interactive, "interactive", false, "enter an interactive chat loop")
	flag.BoolVar(&o.interactive, "i", false, "alias for -interactive")
	flag.IntVar(&o.maxParallel, "max-parallel", 4, "maximum parallel DAG tasks")
	flag.IntVar(&o.maxSteps, "max-steps", 0, "maximum agent steps (0 = config/default)")
	flag.IntVar(&o.maxTokens, "max-tokens", 0, "cumulative token budget for the whole run, 0 = unlimited")
	flag.IntVar(&o.contextLimit, "context-limit", 0, "per-request context token limit (0 = config/default)")
	flag.IntVar(&o.compactTokens, "compact-tokens", 0, "compact history once a request would exceed this many tokens (0 = config/default)")
	flag.IntVar(&o.toolResultLen, "tool-result-chars", 0, "clip a single tool result before storing it (0 = config/default)")
	flag.StringVar(&o.webSearch, "web-search", "", "server-side web search: deepseek|off (default from config)")
	flag.BoolVar(&o.langfuse, "langfuse", false, "enable Langfuse OTLP/HTTP trace export (default off)")
	flag.StringVar(&o.langfuseEndpoint, "langfuse-endpoint", "", "override Langfuse OTLP/HTTP endpoint")
	// 只读观测：网页端用量 / 监控 / 审计 / 设置页的 CLI 对等实现。
	flag.BoolVar(&o.insightUsage, "usage", false, "show token usage summary from calls.jsonl, then exit (like web usage page)")
	flag.BoolVar(&o.insightMonitor, "monitor", false, "show monitor snapshot from call logs, then exit (like web monitor page)")
	flag.BoolVar(&o.insightAudit, "audit", false, "show audit timeline from call logs, then exit (like web audit page)")
	flag.BoolVar(&o.insightConfigShow, "config-show", false, "show redacted config view, then exit (like web settings page; never prints api_key)")
	flag.StringVar(&o.insightRange, "usage-range", "all", "usage time window for -usage: 24h|7d|all")
	flag.StringVar(&o.insightAuditKind, "audit-kind", "", "filter -audit by kind: approval.decision|tool.call")
	flag.IntVar(&o.insightAuditLimit, "audit-limit", 50, "max entries for -audit (0 = unlimited)")
	flag.BoolVar(&o.insightJSON, "insight-json", false, "output -usage/-monitor/-audit/-config-show as JSON")

	flag.StringVar(&o.colorMode, "color", "auto", "terminal colors: auto|always|never (auto respects TTY and NO_COLOR)")
	flag.BoolVar(&o.verbose, "verbose", false, "print raw event lines to stderr (debug)")
	flag.BoolVar(&o.quiet, "quiet", false, "suppress the per-step trace on stderr (tool calls and llm calls)")
	flag.Parse()

	return o
}

// explicitFlags 记录哪些参数是用户显式给的（0 值也要能覆盖配置）。
func explicitFlags() map[string]bool {
	explicit := make(map[string]bool)
	flag.Visit(func(f *flag.Flag) { explicit[f.Name] = true })
	return explicit
}

// applyColorMode 处理 -color；auto 时由 termio 按 TTY / NO_COLOR 自行判断。
func applyColorMode(mode string) error {
	switch strings.ToLower(mode) {
	case "auto":
		return nil
	case "always":
		termio.SetEnabled(true)
		return nil
	case "never":
		termio.SetEnabled(false)
		return nil
	default:
		return fmt.Errorf("invalid -color %q: use auto, always or never", mode)
	}
}

// wantsLocalCommand 报告这次运行是否只是管理命令（不启动 LLM）。
func wantsLocalCommand(o options) bool {
	return o.reindex || o.recall != "" ||
		o.skillsList || o.skillsInstall != "" || o.skillsRemove != "" ||
		o.mcpList || o.mcpTest || o.mcpInstall != "" || o.mcpAdd != "" || o.mcpRemove != "" ||
		o.approvalsList || o.approvalsRevoke != "" ||
		o.evalDir != ""
}

// wantsInsightCommand 报告是否是只读观测命令（不启动 LLM，但需要配置与布局）。
func wantsInsightCommand(o options) bool {
	return o.insightUsage || o.insightMonitor || o.insightAudit || o.insightConfigShow
}

// hasWork 报告是否真的有任务要跑（否则打印用法并退出）。
func hasWork(o options) bool {
	return strings.TrimSpace(o.task) != "" || o.interactive || o.dagDemo || wantsLocalCommand(o) || wantsInsightCommand(o)
}

func printUsageHint() {
	fmt.Fprintln(os.Stderr, "task is required (or use -interactive / -i; insight: -usage/-monitor/-audit/-config-show; skill: -skills-list; mcp: -mcp-list; eval: -eval DIR)")
}
