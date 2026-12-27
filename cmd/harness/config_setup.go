package main

import (
	"github.com/zouyilin0911/agent-harness/internal/config"
	"github.com/zouyilin0911/agent-harness/internal/loop"
)

// loadConfig 合并三层配置：config.json → 环境变量 → 显式 flag。
// 只有显式给的 flag 才覆盖（0 值也要能覆盖，所以用 explicit 判断而不是判零）。
func loadConfig(o options, explicit map[string]bool) (config.Config, error) {
	loaded, err := config.Load(o.configPath)
	if err != nil {
		return config.Config{}, err
	}
	cfg := config.ApplyEnv(*loaded)

	override := config.Config{}
	if explicit["model"] {
		override.LLM.Model = o.modelOverride
	}
	if explicit["max-steps"] {
		override.Harness.MaxSteps = o.maxSteps
	}
	if explicit["max-tokens"] {
		override.Harness.MaxTokens = o.maxTokens
	}
	if explicit["context-limit"] {
		override.Harness.ContextLimit = o.contextLimit
	}
	if explicit["compact-tokens"] {
		override.Harness.CompactAtTokens = o.compactTokens
	}
	if explicit["tool-result-chars"] {
		override.Harness.ToolResultChars = o.toolResultLen
	}
	if explicit["web-search"] {
		override.LLM.WebSearch = o.webSearch
	}
	if explicit["data-dir"] {
		override.Harness.DataDir = o.dataDir
	}
	if explicit["memory-dir"] {
		override.Harness.MemoryDir = o.memoryDir
	}
	if explicit["memory-budget"] {
		override.Harness.MemoryBudgetChars = o.memoryBudget
	}
	if explicit["skills-dir"] {
		override.Harness.SkillsDir = o.skillsDir
	}
	if explicit["skills-home"] {
		override.Harness.SkillsHome = o.skillsHome
	}
	if explicit["mcp-dir"] {
		override.Harness.MCPDir = o.mcpDir
	}
	if explicit["mcp-home"] {
		override.Harness.MCPHome = o.mcpHome
	}
	if explicit["sandbox"] {
		override.Sandbox.Backend = o.sandboxBackend
	}
	if explicit["sandbox-image"] {
		override.Sandbox.Image = o.sandboxImage
	}
	if explicit["sandbox-cpus"] {
		if o.sandboxCPUs > 0 {
			override.Sandbox.CPUs = uint8(o.sandboxCPUs)
		}
	}
	if explicit["sandbox-memory"] {
		if o.sandboxMemory > 0 {
			override.Sandbox.MemoryMiB = uint32(o.sandboxMemory)
		}
	}
	if explicit["sandbox-msb"] {
		override.Sandbox.RuntimeMSBPath = o.sandboxMSB
	}
	if explicit["sandbox-libkrunfw"] {
		override.Sandbox.RuntimeLibkrunfwPath = o.sandboxKrunfw
	}
	// sandbox-network 不放进 override：Merge 只在 true 时覆盖，
	// 显式 `-sandbox-network=false` 会被配置文件里的 true 吃掉，所以合并后直接写回。

	merged := config.Merge(cfg, override)
	if explicit["sandbox-network"] {
		merged.Sandbox.Network = o.sandboxNetwork
	}
	if explicit["langfuse"] {
		merged.Telemetry.Enabled = o.langfuse
	}
	if explicit["langfuse-endpoint"] {
		merged.Telemetry.Endpoint = o.langfuseEndpoint
	}

	// 只改窗口时，压缩水位按同一比例（默认 80%）跟随：
	// 否则 `-context-limit 800000` 会沿用配置里的 96K 水位，压得过勤、每次都在重写历史。
	if explicit["context-limit"] && !explicit["compact-tokens"] && merged.Harness.ContextLimit > 0 {
		merged.Harness.CompactAtTokens = int(float64(merged.Harness.ContextLimit) * loop.DefaultCompactThreshold)
	}
	return merged, nil
}

// settings 是配置里与本次运行相关的标量；flag 没显式给时以它为准。
type settings struct {
	maxSteps      int
	maxTokens     int
	contextLimit  int
	compactTokens int
	toolResultLen int
	memoryBudget  int

	dataDir    string
	memoryDir  string
	skillsDir  string
	skillsHome string
	mcpDir     string
	mcpHome    string
}

func settingsFrom(cfg config.Config) settings {
	return settings{
		maxSteps:      cfg.Harness.MaxSteps,
		maxTokens:     cfg.Harness.MaxTokens,
		contextLimit:  cfg.Harness.ContextLimit,
		compactTokens: cfg.Harness.CompactAtTokens,
		toolResultLen: cfg.Harness.ToolResultChars,
		memoryBudget:  cfg.Harness.MemoryBudgetChars,
		dataDir:       cfg.Harness.DataDir,
		memoryDir:     cfg.Harness.MemoryDir,
		skillsDir:     cfg.Harness.SkillsDir,
		skillsHome:    cfg.Harness.SkillsHome,
		mcpDir:        cfg.Harness.MCPDir,
		mcpHome:       cfg.Harness.MCPHome,
	}
}
