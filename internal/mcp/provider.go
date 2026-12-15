package mcp

import (
	"context"

	"github.com/zouyilin0911/agent-harness/internal/logx"
	"github.com/zouyilin0911/agent-harness/internal/tools"
)

// Provider 把一组已连接的 MCP 服务器包成能力提供方。
//
// 每个服务器的工具名是 mcp_<server>_<tool>；Close 负责收掉子进程，
// 所以 Provider 的生命周期必须覆盖整个 run。
type Provider struct {
	connected []Connected
	failures  []Failure
}

// NewProvider 逐个拉起并握手；单个服务器失败只记日志，不阻塞启动。
func NewProvider(ctx context.Context, servers []Server, workDir string) *Provider {
	connected, failures := Connect(ctx, servers, workDir)

	toolCount := 0
	for _, entry := range connected {
		toolCount += len(entry.Tools)
	}
	if len(connected) > 0 || len(failures) > 0 {
		logx.Infof(ctx, "mcp: %d servers connected, %d tools available, %d failed",
			len(connected), toolCount, len(failures))
	}
	for _, failure := range failures {
		logx.Errorf(ctx, "mcp: %s unavailable: %v", failure.Server.Name, failure.Err)
	}
	return &Provider{connected: connected, failures: failures}
}

// Name 实现 capability.Provider。
func (*Provider) Name() string { return "mcp" }

// Tools 汇总所有服务器的工具。
func (p *Provider) Tools() []tools.Tool {
	out := make([]tools.Tool, 0, len(p.connected))
	for _, entry := range p.connected {
		out = append(out, entry.Tools...)
	}
	return out
}

// PromptSection 返回 MCP 服务器索引。
func (p *Provider) PromptSection() string { return PromptSection(p.connected) }

// Close 关闭所有服务器子进程。
func (p *Provider) Close() error {
	CloseAll(p.connected)
	return nil
}

// Failures 返回连接失败的服务器（供 CLI 判定退出码）。
func (p *Provider) Failures() []Failure { return p.failures }

// Connected 返回连接成功的服务器（日志与测试用）。
func (p *Provider) Connected() []Connected { return p.connected }
