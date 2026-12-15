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

	"github.com/zouyilin0911/agent-harness/internal/skills"
)

// skillsCommand 描述一次技能管理动作（install / remove / list）。
type skillsCommand struct {
	Install string
	Remove  string
	List    bool
	Force   bool
	Status  string
	Smoke   string
	// Home 是安装目录，空值由 skills.DefaultHome() 决定（~/.ai_agent/skills）。
	Home string
	// Project 是项目级技能目录，仅用于 list 展示与加载顺序。
	Project string
}

// runSkillsCommand 执行技能管理动作并返回进程退出码。
func runSkillsCommand(cmd skillsCommand) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	switch {
	case cmd.Install != "":
		return runSkillsInstall(ctx, cmd)
	case cmd.Remove != "":
		return runSkillsRemove(cmd)
	default:
		return runSkillsList(cmd)
	}
}

// defaultImportStatus 是 tool.json 未声明 status 时的安装状态。
// 人工安装本身就是一次批准：不兜底成 validated 的话，装完是 draft，模型看不见。
const defaultImportStatus = "validated"

// runSkillsInstall 安装单个技能或整个文件夹里的所有技能。
func runSkillsInstall(ctx context.Context, cmd skillsCommand) int {
	items, err := skills.ImportDir(ctx, cmd.Install, skills.InstallOptions{
		Root:          cmd.Home,
		Force:         cmd.Force,
		Status:        cmd.Status,
		DefaultStatus: defaultImportStatus,
		SmokeArgs:     cmd.Smoke,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "install failed: %v\n", err)
		return 1
	}
	if len(items) == 0 {
		fmt.Fprintln(os.Stderr, "install failed: no skill found")
		return 1
	}

	// 单个技能保持详细输出；整目录导入输出逐行结果 + 汇总。
	if len(items) == 1 {
		item := items[0]
		if item.Err != nil {
			fmt.Fprintf(os.Stderr, "install failed: %v\n", item.Err)
			return 1
		}
		printInstallDetail(item.Result, cmd.Home)
		return 0
	}

	fmt.Printf("importing %d skills from %s\n", len(items), cmd.Install)
	failures := 0
	for _, item := range items {
		if item.Err != nil {
			failures++
			fmt.Fprintf(os.Stderr, "  FAILED  %-20s %v\n", filepath.Base(item.Source), item.Err)
			continue
		}
		result := item.Result
		note := "readable"
		if !result.Readable {
			note = "no SKILL.md"
		}
		if result.Status == "draft" || result.Status == "deprecated" {
			note = "hidden (" + result.Status + ")"
		}
		fmt.Printf("  %-8s %-20s v%-3d %-10s %s\n", statusWord(result.Replaced), result.Name, result.Version, result.Status, note)
	}
	fmt.Printf("done: %d installed, %d failed\n", len(items)-failures, failures)
	if failures > 0 {
		return 1
	}
	return 0
}

func statusWord(replaced bool) string {
	if replaced {
		return "updated"
	}
	return "installed"
}

func printInstallDetail(result skills.InstallResult, home string) {
	fmt.Printf("%s %s v%d (status=%s)\n", statusWord(result.Replaced), result.Name, result.Version, result.Status)
	fmt.Printf("  dir:    %s\n", result.Dir)
	if result.Source != result.Dir {
		fmt.Printf("  source: %s\n", result.Source)
	}
	if len(result.Files) > 0 {
		fmt.Printf("  files:  %s\n", strings.Join(result.Files, ", "))
	}
	if result.SmokeOutput != "" {
		fmt.Printf("  smoke:  %s\n", firstLine(result.SmokeOutput))
	}
	if result.StatusInferred {
		fmt.Printf("  note:   tool.json 未声明 status，按 -skills-status 默认置为 %s\n", result.Status)
	}

	switch {
	case result.Status == "draft" || result.Status == "deprecated":
		fmt.Fprintf(os.Stderr, "warning: status %q keeps the skill out of the model's tool list; reinstall with -skills-status validated (or -skills-smoke '<json>') to enable it\n", result.Status)
	case result.Readable:
		fmt.Printf("  doc:    SKILL.md readable via read_skill (%d bytes)\n", result.DocBytes)
	default:
		fmt.Fprintf(os.Stderr, "warning: no SKILL.md in %s; the model can still call %s but has no usage notes\n", result.Name, result.Name)
	}

	if result.Status == "validated" || result.Status == "trusted" {
		fmt.Printf("hint: start the agent and it will load %s from %s (check with -skills-list)\n", result.Name, home)
	}
}

func runSkillsRemove(cmd skillsCommand) int {
	path, err := skills.Remove(cmd.Home, cmd.Remove)
	if err != nil {
		fmt.Fprintf(os.Stderr, "remove failed: %v\n", err)
		return 1
	}
	fmt.Printf("removed %s\n", path)
	return 0
}

func runSkillsList(cmd skillsCommand) int {
	total := 0
	for _, root := range skillRoots(cmd.Project, cmd.Home) {
		entries, err := skills.LoadEntries(root.Dir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "read %s failed: %v\n", root.Dir, err)
			return 1
		}
		if len(entries) == 0 {
			continue
		}
		sort.Slice(entries, func(i, j int) bool {
			return entries[i].Manifest.Name < entries[j].Manifest.Name
		})
		fmt.Printf("%s  %s\n", root.Label, root.Dir)
		for _, entry := range entries {
			if entry.Err != nil {
				fmt.Printf("  %-20s broken: %v\n", filepath.Base(entry.Dir), entry.Err)
				continue
			}
			visibility := "hidden"
			switch entry.Manifest.Status {
			case "validated", "trusted":
				visibility = "loaded"
			}
			doc := "-"
			if _, statErr := os.Stat(filepath.Join(entry.Dir, "SKILL.md")); statErr == nil {
				doc = "doc"
			}
			fmt.Printf("  %-20s v%-3d %-10s %-7s %-4s %s\n",
				entry.Manifest.Name, entry.Manifest.Version, entry.Manifest.Status, visibility, doc, entry.Manifest.Description)
			total++
		}
	}
	if total == 0 {
		fmt.Println("no skills found; install one with -skills-install <dir|archive|url|git>")
	}
	return 0
}

// skillRoots 返回技能加载顺序：项目目录优先，其次软件安装目录。
func skillRoots(projectDir, home string) []skills.Root {
	roots := make([]skills.Root, 0, 2)
	seen := make(map[string]bool)
	for _, item := range []skills.Root{
		{Dir: projectDir, Label: "project"},
		{Dir: home, Label: "installed"},
	} {
		if strings.TrimSpace(item.Dir) == "" {
			continue
		}
		abs, err := filepath.Abs(item.Dir)
		if err != nil {
			continue
		}
		if seen[abs] {
			continue
		}
		seen[abs] = true
		roots = append(roots, skills.Root{Dir: abs, Label: item.Label})
	}
	return roots
}

// resolveSkillsHome 解析安装目录，优先级：
// 显式 -skills-home > AI_AGENT_HOME 环境变量 > 配置里的 skills_home > ~/.ai_agent/skills。
// 环境变量优先于配置文件，否则「改环境变量隔离测试/多环境」这件事在配置了 skills_home 后会失效。
func resolveSkillsHome(raw string, explicit bool) (string, error) {
	raw = strings.TrimSpace(raw)
	if !explicit && strings.TrimSpace(os.Getenv("AI_AGENT_HOME")) != "" {
		return skills.DefaultHome()
	}
	if raw == "" {
		return skills.DefaultHome()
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

func firstLine(text string) string {
	if i := strings.IndexByte(text, '\n'); i >= 0 {
		return text[:i]
	}
	return text
}
