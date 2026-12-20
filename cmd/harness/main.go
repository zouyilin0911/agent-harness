// Command harness 是最小 AI Agent Harness 的命令行入口。
//
// 组合根只做四件事：解析 flag → 合并配置 → 解析路径 → 分发（本地命令 / 跑任务）。
// 具体装配在各自的文件里：
//   - flags.go / config_setup.go / layout.go：输入与路径
//   - wiring.go：日志、事件总线、授权链、工具集、引擎
//   - prompt.go：system prompt（按缓存友好顺序拼接）
//   - modes.go：交互与单任务
//   - commands.go / skills_cmds.go / mcp_cmds.go / approvals_cmds.go：管理命令
package main

import (
	"fmt"
	"os"

	"github.com/zouyilin0911/agent-harness/internal/logx"
)

func main() {
	os.Exit(run())
}

func run() int {
	o := parseFlags()
	if err := applyColorMode(o.colorMode); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	explicit := explicitFlags()

	cfg, err := loadConfig(o, explicit)
	if err != nil {
		fmt.Fprintf(os.Stderr, "load config failed: %v\n", err)
		return 1
	}
	if !hasWork(o) {
		printUsageHint()
		return 1
	}

	s := settingsFrom(cfg)
	lay, err := resolveLayout(o, s, explicit)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}
	// 只读观测命令（对齐网页端数据页）：需要配置与布局，但不加载 provider / 事件总线。
	if code, handled := dispatchInsight(o, lay, cfg); handled {
		return code
	}
	if code, handled := dispatchLocal(o, lay); handled {
		return code
	}

	if err := os.MkdirAll(lay.workDir, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "create work directory failed: %v\n", err)
		return 1
	}

	mem, err := openMemory(lay, o.reindex)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}
	if o.reindex {
		printReindex(mem)
		return 0
	}
	if o.recall != "" {
		return recallMemory(mem, o.recall)
	}

	rt, err := openRuntime(o, cfg, lay)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}
	defer rt.close()

	if o.dagDemo {
		if err := runDAGDemo(rt.ctx, rt.bus, rt.runID, o.maxParallel); err != nil {
			logx.Errorf(rt.logCtx, "dag demo failed: %v", err)
			fmt.Fprintf(os.Stderr, "dag demo failed: %v\n", err)
			return 1
		}
		return 0
	}

	ts, err := buildToolset(rt.ctx, o, cfg, lay, rt)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}
	defer ts.close(rt.logCtx)

	env, err := buildAgent(o, s, cfg, lay, rt, mem, ts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}

	if o.dag {
		summary, err := runDAGMode(rt.ctx, rt.bus, rt.runID, o.task, env.model, lay.workDir,
			env.provider, ts.registry, s.maxSteps, s.maxTokens, o.fake, rt.logCtx, ts.promptExtras)
		if err != nil {
			logx.Errorf(rt.logCtx, "dag run failed: %v", err)
			fmt.Fprintf(os.Stderr, "dag run failed: %v\n", err)
			return 1
		}
		fmt.Println(summary)
		return 0
	}

	if o.interactive {
		return runChat(rt, ts, env, lay)
	}
	return runTask(rt, ts, env, lay, o.task)
}
