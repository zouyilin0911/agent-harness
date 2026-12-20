package engine

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/zouyilin0911/agent-harness/internal/capability"
	"github.com/zouyilin0911/agent-harness/internal/config"
	"github.com/zouyilin0911/agent-harness/internal/event"
	"github.com/zouyilin0911/agent-harness/internal/logx"
	"github.com/zouyilin0911/agent-harness/internal/mcp"
	"github.com/zouyilin0911/agent-harness/internal/memory"
	"github.com/zouyilin0911/agent-harness/internal/sandbox"
	"github.com/zouyilin0911/agent-harness/internal/skills"
	"github.com/zouyilin0911/agent-harness/internal/tools"
)

// assembly.go 承载 M4 后半的可重入装配：把 CLI wiring.go 里**与 CLI 类型无关**的
// 三块能力搬到 daemon 侧复用——长期记忆（FactStore + Index + note/recall）、
// 可插拔能力（skills + MCP，走 capability.Provider）、调用日志事实源（calls.jsonl）。
//
// 刻意不搬的部分（高风险，留后续切片）：spawn_agent、microVM/jail 后端、
// policy rules/grants（daemon 的授权走 M3 远程审批桥）、web_search server tools。
// 这些在 CLI 里深度绑定 options/layout，强搬会把 daemon 拖进 CLI 类型系统。
//
// 失败封顶：记忆与能力提供方装配失败只降级（记 warning 到 ctx，不阻塞 turn），
// 因为它们是增强项；calls.jsonl sink 失败则直接报错，因为数据页依赖它作事实源。

// assembly 是 RealRunner 持有的持久装配（跨 turn 复用，构造时一次建立）。
type assembly struct {
	memory       *memoryEnv
	providers    []capability.Provider
	promptExtras string
	builtins     []tools.Tool // 内置工具的模板（每 turn 需重置状态，见 resetTurnTools）
}

// memoryEnv 与 CLI 的同名结构等价（不导入 cmd/harness，避免 package main 依赖）。
type memoryEnv struct {
	factStore *memory.FactStore
	index     *memory.Index
}

// newAssembly 建立持久装配。所有增强项失败都降级跳过，返回可用（可能较小）的 assembly。
// dataDir 由调用方保证已存在；workDir 是本轮工具的工作根。
func newAssembly(ctx context.Context, cfg config.Config, dataDir, workDir string, runner sandbox.ArgvRunner) *assembly {
	a := &assembly{providers: []capability.Provider{}}

	// 1) 长期记忆：真源 + 派生索引。失败降级（无记忆也能跑基础任务）。
	memoryDir := cfg.Harness.MemoryDir
	if strings.TrimSpace(memoryDir) == "" {
		memoryDir = "memory"
	}
	if abs, err := filepath.Abs(memoryDir); err == nil {
		memoryDir = abs
	}
	if !isNested(dataDir, memoryDir) && !isNested(memoryDir, dataDir) {
		if fs, err := memory.NewFactStore(memoryDir); err != nil {
			logWarn(ctx, "daemon memory store skipped: %v", err)
		} else if idx, err := memory.NewIndex(dataDir, memoryDir); err != nil {
			logWarn(ctx, "daemon memory index skipped: %v", err)
		} else if _, err := idx.Rebuild(ctx, false); err != nil {
			logWarn(ctx, "daemon memory index rebuild skipped: %v", err)
		} else {
			a.memory = &memoryEnv{factStore: fs, index: idx}
		}
	} else {
		logWarn(ctx, "daemon memory skipped: memory-dir and data-dir must not nest")
	}

	// 2) 可插拔能力：skills + MCP。单个加载失败只跳过该提供方。
	skillsHome, err := resolveHome(cfg.Harness.SkillsHome, "skills")
	if err != nil {
		logWarn(ctx, "skills home skipped: %v", err)
	} else {
		roots := []skills.Root{}
		if d := strings.TrimSpace(cfg.Harness.SkillsDir); d != "" {
			roots = append(roots, skills.Root{Dir: filepath.Join(workDir, d), Label: "project"})
		}
		roots = append(roots, skills.Root{Dir: skillsHome, Label: "installed"})
		if sp, err := skills.NewProvider(ctx, roots, workDir, runner); err != nil {
			logWarn(ctx, "skills provider skipped: %v", err)
		} else {
			a.providers = append(a.providers, sp)
		}
	}

	mcpHome, err := resolveHome(cfg.Harness.MCPHome, "mcp")
	if err != nil {
		logWarn(ctx, "mcp home skipped: %v", err)
	} else {
		roots := []mcp.Root{}
		if d := strings.TrimSpace(cfg.Harness.MCPDir); d != "" {
			roots = append(roots, mcp.Root{Dir: filepath.Join(workDir, d), Label: "project"})
		}
		roots = append(roots, mcp.Root{Dir: mcpHome, Label: "installed"})
		if servers, err := mcp.LoadServers(roots); err != nil {
			logWarn(ctx, "mcp servers skipped: %v", err)
		} else {
			a.providers = append(a.providers, mcp.NewProvider(ctx, servers, workDir))
		}
	}

	a.promptExtras = joinPromptSections(a.providers)
	return a
}

// buildPrompt 用记忆快照 + 能力 prompt 段拼出 system prompt。
// 与 CLI buildSystemPrompt 同口径（同一 systemPromptBase），只是 serverTools 恒为空
// （daemon 未接 web_search，见债登记），故 networkGuidance 走"No web search"分支。
func (a *assembly) buildPrompt(ctx context.Context, budget int) string {
	prompt := engineSystemPromptBase
	prompt += " No web search or URL fetch tool is available in this run; do not attempt network access through exec or temporary programs."
	if a != nil && a.memory != nil && a.memory.factStore != nil {
		if snapshot, err := a.memory.factStore.Snapshot(ctx, budget); err == nil && strings.TrimSpace(snapshot) != "" {
			prompt += "\n\n" + snapshot
		}
	}
	if a != nil && strings.TrimSpace(a.promptExtras) != "" {
		prompt += "\n\n" + strings.TrimSpace(a.promptExtras)
	}
	return prompt
}

// registerExtras 把记忆工具（note/recall）+ 能力提供方的工具注册进 registry。
// 每 turn 返回注册数量（仅用于日志/测试）。
func (a *assembly) registerExtras(ctx context.Context, registry *tools.Registry, runID string) int {
	if a == nil {
		return 0
	}
	n := 0
	if a.memory != nil {
		if err := registry.Register(memory.NewNoteTool(a.memory.factStore, runID)); err == nil {
			n++
		} else {
			logWarn(ctx, "register memory_note skipped: %v", err)
		}
		if err := registry.Register(memory.NewRecallTool(a.memory.index)); err == nil {
			n++
		} else {
			logWarn(ctx, "register memory_recall skipped: %v", err)
		}
	}
	n += capability.Register(ctx, registry, a.providers)
	return n
}

// Close 逆序释放能力提供方；记忆是磁盘真源，无需 close。
func (a *assembly) Close(ctx context.Context) {
	if a == nil {
		return
	}
	capability.CloseAll(ctx, a.providers)
}

// joinPromptSections 收集非空 prompt 段（与 CLI joinPromptExtras 同语义）。
func joinPromptSections(providers []capability.Provider) string {
	parts := capability.PromptSections(providers)
	kept := make([]string, 0, len(parts))
	for _, p := range parts {
		if s := strings.TrimSpace(p); s != "" {
			kept = append(kept, s)
		}
	}
	return strings.Join(kept, "\n\n")
}

// resolveHome 解析 skills/mcp 的 home：显式值优先，否则用各自的 DefaultHome。
func resolveHome(raw, kind string) (string, error) {
	if s := strings.TrimSpace(raw); s != "" {
		return filepath.Abs(s)
	}
	if kind == "skills" {
		return skills.DefaultHome()
	}
	return mcp.DefaultHome()
}

// isNested 判断 a 是否在 b 之内（含自身）。
func isNested(a, b string) bool {
	if a == b {
		return true
	}
	return strings.HasPrefix(a, filepath.Clean(b)+string(filepath.Separator))
}

// engineSystemPromptBase 与 CLI cmd/harness/prompt.go 的 systemPromptBase 保持一致。
const engineSystemPromptBase = "you are a minimal ai agent harness. use the provided tools to complete the task; when finished, call finish with a concise summary. all file paths are relative to the working directory shown in the <environment> block of the first user message and must not escape it."

// logWarn 统一走 logx（未初始化安全，见 logx.writeJSONL 判空）。
func logWarn(ctx context.Context, format string, args ...any) {
	logx.Warnf(ctx, format, args...)
}

// addCallLogSink 给 bus 挂上 calls.jsonl 事实源 sink（数据页依赖）。
// threadID 写入每条记录，供审计页按对话分组；CLI 调用时传空串。
func addCallLogSink(bus *event.Bus, dataDir, threadID string) error {
	sink, err := event.NewCallLogSinkWithThread(filepath.Join(dataDir, "logs", "calls.jsonl"), threadID)
	if err != nil {
		return fmt.Errorf("engine: call log sink: %w", err)
	}
	bus.AddSink(sink)
	return nil
}
