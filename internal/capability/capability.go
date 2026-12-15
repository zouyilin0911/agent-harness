// Package capability 定义「能力提供方」契约。
//
// 内置工具在 internal/tools 里固定装配；技能（skills）与 MCP 服务器这类
// **后装、可插拔** 的能力，统一实现 Provider，让组合根只做三件事：
// 按顺序收集提供方 → 注册工具 → 拼接 prompt 段，并在退出时统一关闭。
//
// 依赖方向：capability 只依赖 tools（工具契约）；skills / mcp 实现本接口，
// capability 不知道它们的存在——加第三种提供方（插件、HTTP 工具集）不需要改这里。
package capability

import (
	"context"

	"github.com/zouyilin0911/agent-harness/internal/logx"
	"github.com/zouyilin0911/agent-harness/internal/tools"
)

// Provider 是一组可插拔能力的提供方。
type Provider interface {
	// Name 用于日志与排错（如 skills / mcp）。
	Name() string
	// Tools 返回本次启动可用的工具；注册失败不会重试，所以顺序要稳定。
	Tools() []tools.Tool
	// PromptSection 返回 system prompt 附加段；空串表示不占位置。
	PromptSection() string
	// Close 释放资源（子进程、临时目录等）；只调一次。
	Close() error
}

// Register 把各提供方的工具注册进 registry。
// 单个工具冲突（重名）只记日志跳过，不阻塞启动；返回成功注册的数量。
func Register(ctx context.Context, registry *tools.Registry, providers []Provider) int {
	registered := 0
	for _, provider := range providers {
		for _, tool := range provider.Tools() {
			if err := registry.Register(tool); err != nil {
				logx.Errorf(ctx, "capability %s: register tool %q failed: %v", provider.Name(), tool.Name(), err)
				continue
			}
			registered++
		}
	}
	return registered
}

// PromptSections 按提供方顺序返回非空的 prompt 附加段。
func PromptSections(providers []Provider) []string {
	sections := make([]string, 0, len(providers))
	for _, provider := range providers {
		if section := provider.PromptSection(); section != "" {
			sections = append(sections, section)
		}
	}
	return sections
}

// CloseAll 逆序关闭各提供方（后创建的先关，符合子进程依赖顺序）。
func CloseAll(ctx context.Context, providers []Provider) {
	for i := len(providers) - 1; i >= 0; i-- {
		if err := providers[i].Close(); err != nil {
			logx.Errorf(ctx, "capability %s: close failed: %v", providers[i].Name(), err)
		}
	}
}
