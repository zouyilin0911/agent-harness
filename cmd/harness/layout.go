package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// layout 是解析后的绝对路径布局。
type layout struct {
	workDir       string
	dataDir       string
	memoryDir     string
	skillsDir     string
	skillsHome    string
	mcpDir        string
	mcpHome       string
	approvalsPath string
	policyPath    string
}

// resolveLayout 把配置值和 flag 解析成绝对路径，并校验"记忆 / 数据目录互不嵌套"。
func resolveLayout(o options, s settings, explicit map[string]bool) (layout, error) {
	var lay layout

	dataDir, err := resolveDataDir(s.dataDir)
	if err != nil {
		return lay, fmt.Errorf("invalid data-dir: %w", err)
	}
	memoryDir, err := resolveMemoryDir(s.memoryDir, dataDir)
	if err != nil {
		return lay, fmt.Errorf("invalid memory-dir: %w", err)
	}
	workDir, err := filepath.Abs(o.workDir)
	if err != nil {
		return lay, fmt.Errorf("invalid dir: %w", err)
	}
	skillsDir, err := filepath.Abs(s.skillsDir)
	if err != nil {
		return lay, fmt.Errorf("invalid skills-dir: %w", err)
	}
	skillsHome, err := resolveSkillsHome(s.skillsHome, explicit["skills-home"])
	if err != nil {
		return lay, fmt.Errorf("invalid skills-home: %w", err)
	}
	mcpDir, err := filepath.Abs(s.mcpDir)
	if err != nil {
		return lay, fmt.Errorf("invalid mcp-dir: %w", err)
	}
	mcpHome, err := resolveMCPHome(s.mcpHome, explicit["mcp-home"])
	if err != nil {
		return lay, fmt.Errorf("invalid mcp-home: %w", err)
	}
	approvalsPath, err := resolveApprovalsPath()
	if err != nil {
		return lay, fmt.Errorf("invalid approvals path: %w", err)
	}
	policyPath, err := resolvePolicyPath(o.policyPath)
	if err != nil {
		return lay, fmt.Errorf("invalid policy path: %w", err)
	}

	lay = layout{
		workDir:       workDir,
		dataDir:       dataDir,
		memoryDir:     memoryDir,
		skillsDir:     skillsDir,
		skillsHome:    skillsHome,
		mcpDir:        mcpDir,
		mcpHome:       mcpHome,
		approvalsPath: approvalsPath,
		policyPath:    policyPath,
	}
	return lay, nil
}

// resolvePolicyPath 返回策略文件路径：显式 -policy 优先，
// 其次 $AI_AGENT_HOME/policy.json，最后 ~/.ai_agent/policy.json。
func resolvePolicyPath(raw string) (string, error) {
	if trimmed := strings.TrimSpace(raw); trimmed != "" {
		abs, err := filepath.Abs(trimmed)
		if err != nil {
			return "", err
		}
		return abs, nil
	}
	if home := strings.TrimSpace(os.Getenv("AI_AGENT_HOME")); home != "" {
		abs, err := filepath.Abs(home)
		if err != nil {
			return "", err
		}
		return filepath.Join(abs, "policy.json"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".ai_agent", "policy.json"), nil
}
