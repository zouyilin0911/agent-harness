package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/zouyilin0911/agent-harness/internal/mcp"
)

// mcpCommand 是一次 MCP 管理动作（install / add / remove / list / test）。
type mcpCommand struct {
	Install string
	Add     string
	Remove  string
	List    bool
	Test    bool
	Force   bool
	// Home 是安装根目录（其下的 servers/ 存配置）。
	Home string
	// Project 是项目级配置目录。
	Project string
	// WorkDir 是 -mcp-test 时子进程的工作目录。
	WorkDir string
}

// runMCPCommand 执行 MCP 管理动作并返回退出码。
func runMCPCommand(cmd mcpCommand) int {
	switch {
	case cmd.Install != "":
		return runMCPInstall(cmd)
	case cmd.Add != "":
		return runMCPAdd(cmd)
	case cmd.Remove != "":
		return runMCPRemove(cmd)
	case cmd.Test:
		return runMCPTest(cmd)
	default:
		return runMCPList(cmd)
	}
}

func runMCPInstall(cmd mcpCommand) int {
	results, err := mcp.Install(cmd.Home, cmd.Install, cmd.Force)
	if err != nil {
		fmt.Fprintf(os.Stderr, "mcp install failed: %v\n", err)
		return 1
	}
	if len(results) == 1 && results[0].Err == nil {
		printMCPInstallDetail(results[0])
		return 0
	}

	fmt.Printf("importing %d servers from %s\n", len(results), cmd.Install)
	failures := 0
	for _, result := range results {
		if result.Err != nil {
			failures++
			fmt.Fprintf(os.Stderr, "  FAILED  %-20s %v\n", filepath.Base(result.Dir), result.Err)
			continue
		}
		fmt.Printf("  %-9s %-20s %s\n", mcpStatusWord(result.Replaced), result.Name, strings.Join(append([]string{result.Command}, result.Args...), " "))
		if !result.CommandFound {
			fmt.Fprintf(os.Stderr, "           warning: command %q is not in PATH\n", result.Command)
		}
	}
	fmt.Printf("done: %d installed, %d failed\n", len(results)-failures, failures)
	if failures > 0 {
		return 1
	}
	return 0
}

func runMCPAdd(cmd mcpCommand) int {
	result, err := mcp.Add(cmd.Home, cmd.Add, cmd.Force)
	if err != nil {
		fmt.Fprintf(os.Stderr, "mcp add failed: %v\n", err)
		return 1
	}
	printMCPInstallDetail(result)
	return 0
}

func runMCPRemove(cmd mcpCommand) int {
	path, err := mcp.Remove(cmd.Home, cmd.Remove)
	if err != nil {
		fmt.Fprintf(os.Stderr, "mcp remove failed: %v\n", err)
		return 1
	}
	fmt.Printf("removed %s\n", path)
	return 0
}

func runMCPList(cmd mcpCommand) int {
	total := 0
	for _, root := range mcpRoots(cmd.Project, cmd.Home) {
		entries, err := mcp.Entries(root.Dir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "read %s failed: %v\n", root.Dir, err)
			return 1
		}
		if len(entries) == 0 {
			continue
		}
		sort.Slice(entries, func(i, j int) bool {
			return entries[i].Server.Name < entries[j].Server.Name
		})
		fmt.Printf("%s  %s\n", root.Label, root.Dir)
		for _, entry := range entries {
			if entry.Err != nil {
				fmt.Printf("  %-20s broken: %v\n", filepath.Base(entry.Dir), entry.Err)
				continue
			}
			state := "enabled"
			if !entry.Server.IsEnabled() {
				state = "disabled"
			}
			command := strings.Join(append([]string{entry.Server.Command}, entry.Server.Args...), " ")
			fmt.Printf("  %-20s %-9s %-11s %s\n", entry.Server.Name, state, entry.Server.Timeout(), command)
			total++
		}
	}
	if total == 0 {
		fmt.Println("no mcp servers configured; add one with -mcp-add '<json>' or -mcp-install <dir>")
		return 0
	}
	fmt.Println("hint: -mcp-test 会真的拉起服务器并列出工具（验证能不能用）")
	return 0
}

func runMCPTest(cmd mcpCommand) int {
	servers, err := mcp.LoadServers(mcpRoots(cmd.Project, cmd.Home))
	if err != nil {
		fmt.Fprintf(os.Stderr, "load mcp servers failed: %v\n", err)
		return 1
	}
	if len(servers) == 0 {
		fmt.Println("no mcp servers configured")
		return 0
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// 测试路径下工作目录可能还没建（默认 var/sandboxes/demo）：不存在就让服务器继承当前目录，
	// 否则 chdir 失败会被误报成"服务器起不来"。
	workDir := strings.TrimSpace(cmd.WorkDir)
	if workDir != "" {
		if info, err := os.Stat(workDir); err != nil || !info.IsDir() {
			workDir = ""
		}
	}

	fmt.Printf("testing %d servers\n", len(servers))
	connected, failures := mcp.Connect(ctx, servers, workDir)
	defer mcp.CloseAll(connected)

	for _, failure := range failures {
		fmt.Fprintf(os.Stderr, "  FAIL  %-20s %v\n", failure.Server.Name, failure.Err)
	}
	for _, entry := range connected {
		fmt.Printf("  ok    %-20s %s %s, %d tools\n", entry.Server.Name,
			entry.Info.ServerInfo.Name, entry.Info.ServerInfo.Version, len(entry.Tools))
		for _, name := range entry.ToolNames {
			fmt.Printf("          - %s\n", name)
		}
	}
	if len(failures) > 0 {
		return 1
	}
	return 0
}

func mcpStatusWord(replaced bool) string {
	if replaced {
		return "updated"
	}
	return "installed"
}

func printMCPInstallDetail(result mcp.InstallResult) {
	state := "enabled"
	if !result.Enabled {
		state = "disabled"
	}
	fmt.Printf("%s %s (%s)\n", mcpStatusWord(result.Replaced), result.Name, state)
	fmt.Printf("  dir:     %s\n", result.Dir)
	fmt.Printf("  command: %s\n", strings.Join(append([]string{result.Command}, result.Args...), " "))
	if result.Description != "" {
		fmt.Printf("  about:   %s\n", result.Description)
	}
	if len(result.Files) > 1 {
		fmt.Printf("  files:   %s\n", strings.Join(result.Files, ", "))
	}
	if !result.CommandFound {
		fmt.Fprintf(os.Stderr, "warning: command %q was not found in PATH; the server will fail to start until it is installed\n", result.Command)
	}
	fmt.Println("hint: -mcp-test 会真的拉起服务器并列出工具；启动 agent 时它们会注册成 mcp_<server>_<tool>")
}

// mcpRoots 返回 MCP 配置加载顺序：项目目录优先，其次已安装目录。
func mcpRoots(projectDir, home string) []mcp.Root {
	roots := make([]mcp.Root, 0, 2)
	seen := make(map[string]bool)
	add := func(dir, label string) {
		if strings.TrimSpace(dir) == "" {
			return
		}
		abs, err := filepath.Abs(dir)
		if err != nil || seen[abs] {
			return
		}
		seen[abs] = true
		roots = append(roots, mcp.Root{Dir: abs, Label: label})
	}
	add(projectDir, "project")
	if strings.TrimSpace(home) != "" {
		add(mcp.ServersDir(home), "installed")
	}
	return roots
}

// resolveMCPHome 解析 MCP 安装根目录，优先级：
// 显式 -mcp-home > AI_AGENT_HOME 环境变量 > 配置里的 mcp_home > ~/.ai_agent/mcp。
func resolveMCPHome(raw string, explicit bool) (string, error) {
	raw = strings.TrimSpace(raw)
	if !explicit && strings.TrimSpace(os.Getenv("AI_AGENT_HOME")) != "" {
		return mcp.DefaultHome()
	}
	if raw == "" {
		return mcp.DefaultHome()
	}
	if raw == "~" || strings.HasPrefix(raw, "~/") || strings.HasPrefix(raw, `~\`) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve user home failed: %w", err)
		}
		if raw == "~" {
			raw = home
		} else {
			raw = filepath.Join(home, raw[2:])
		}
	}
	return filepath.Abs(raw)
}
