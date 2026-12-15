package mcp

import (
	"context"
	"fmt"
	"strings"

	"github.com/zouyilin0911/agent-harness/internal/logx"
	"github.com/zouyilin0911/agent-harness/internal/tools"
)

// Connected 是一个握手成功的服务器。
type Connected struct {
	Server    Server
	Client    *Client
	Info      InitInfo
	Tools     []tools.Tool
	ToolNames []string
}

// Failure 是一个连接/握手失败的服务器。
type Failure struct {
	Server Server
	Err    error
}

// Connect 逐个拉起并握手：单个服务器失败只记日志，不阻塞启动。
// 工具名冲突（mcp_<server>_<tool> 归一化后撞车）时保留先注册的那个。
func Connect(ctx context.Context, servers []Server, workDir string) ([]Connected, []Failure) {
	var connected []Connected
	var failures []Failure
	used := make(map[string]string) // 工具名 -> server/tool

	for _, server := range servers {
		if !server.IsEnabled() {
			logx.Infof(ctx, "mcp: server %q is disabled, skipped", server.Name)
			continue
		}
		client, err := Start(server, workDir)
		if err != nil {
			failures = append(failures, Failure{Server: server, Err: err})
			logx.Errorf(ctx, "mcp: %v", err)
			continue
		}
		info, err := client.Initialize(ctx)
		if err != nil {
			client.Close()
			failures = append(failures, Failure{Server: server, Err: err})
			logx.Errorf(ctx, "mcp: initialize %q failed: %v", server.Name, err)
			continue
		}
		specs, err := client.ListTools(ctx)
		if err != nil {
			client.Close()
			failures = append(failures, Failure{Server: server, Err: err})
			logx.Errorf(ctx, "mcp: list tools of %q failed: %v", server.Name, err)
			continue
		}

		entry := Connected{Server: server, Client: client, Info: info}
		for _, spec := range specs {
			name := ToolName(server.Name, spec.Name)
			if prev, ok := used[name]; ok {
				logx.Errorf(ctx, "mcp: tool %q (%s/%s) collides with %s, skipped", name, server.Name, spec.Name, prev)
				continue
			}
			used[name] = server.Name + "/" + spec.Name
			entry.Tools = append(entry.Tools, newToolAdapter(client, spec, name, server.RequireApproval))
			entry.ToolNames = append(entry.ToolNames, name)
		}
		connected = append(connected, entry)
		logx.Infof(ctx, "mcp: connected %q (%s %s) with %d tools",
			server.Name, info.ServerInfo.Name, info.ServerInfo.Version, len(entry.Tools))
	}
	return connected, failures
}

// CloseAll 关闭所有服务器子进程。
func CloseAll(list []Connected) {
	for _, entry := range list {
		if entry.Client != nil {
			entry.Client.Close()
		}
	}
}

// PromptSection 生成 system prompt 里的 MCP 索引；没有服务器时返回空串。
func PromptSection(list []Connected) string {
	if len(list) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("## mcp servers\n")
	b.WriteString("the mcp_* tools come from external mcp servers. read each tool's own description before calling it; their arguments follow the tool schema.\n")
	for _, entry := range list {
		desc := strings.TrimSpace(entry.Server.Description)
		if desc == "" && entry.Info.Instructions != "" {
			desc = clipUTF8(entry.Info.Instructions, 200)
		}
		if desc != "" {
			fmt.Fprintf(&b, "- %s: %s (%d tools)\n", entry.Server.Name, desc, len(entry.Tools))
			continue
		}
		fmt.Fprintf(&b, "- %s (%d tools)\n", entry.Server.Name, len(entry.Tools))
	}
	return strings.TrimRight(b.String(), "\n")
}
