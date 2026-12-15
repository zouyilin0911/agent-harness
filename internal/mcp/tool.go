package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/zouyilin0911/agent-harness/internal/policy"
	"github.com/zouyilin0911/agent-harness/internal/tools"
)

const maxToolOutput = 8 * 1024

var nonToolNameChars = regexp.MustCompile(`[^a-z0-9_]+`)

// ToolName 生成模型可见的工具名：mcp_<server>_<tool>。
// 只保留 [a-z0-9_]，长度上限 64（OpenAI 兼容接口对名字的要求）。
func ToolName(server, tool string) string {
	lower := strings.ToLower("mcp_" + server + "_" + tool)
	clean := nonToolNameChars.ReplaceAllString(lower, "_")
	clean = strings.Trim(clean, "_")
	if clean == "" {
		clean = "mcp_tool"
	}
	if len(clean) > 64 {
		clean = clean[:64]
	}
	if clean[0] < 'a' || clean[0] > 'z' {
		clean = "mcp_" + clean
		if len(clean) > 64 {
			clean = clean[:64]
		}
	}
	return clean
}

// toolAdapter 把一个 MCP 工具包装成 tools.Tool。
type toolAdapter struct {
	client *Client
	server string
	spec   ToolSpec
	name   string
	// requireApproval 来自 server.json：为 true 时每次调用都问授权链。
	requireApproval bool
}

func newToolAdapter(client *Client, spec ToolSpec, name string, requireApproval bool) *toolAdapter {
	return &toolAdapter{client: client, server: client.server.Name, spec: spec, name: name, requireApproval: requireApproval}
}

func (t *toolAdapter) Name() string { return t.name }

func (t *toolAdapter) Description() string {
	desc := strings.TrimSpace(t.spec.Description)
	if desc == "" {
		desc = t.spec.Name
	}
	return fmt.Sprintf("%s (external tool from mcp server %q)", desc, t.server)
}

func (t *toolAdapter) Parameters() json.RawMessage { return normalizeSchema(t.spec.InputSchema) }

func (t *toolAdapter) Execute(ctx context.Context, args map[string]any) tools.Result {
	if t.requireApproval {
		assessment := policy.AssessMCPCall(t.server, t.spec.Name)
		decision := tools.Authorize(ctx, policy.NewRequest(assessment, assessment.Risk.Summary,
			"server: "+t.server, "tool: "+t.spec.Name, "reversible: no (external side effects unknown)"))
		if !decision.Allow {
			return tools.Result{
				Content: fmt.Sprintf("mcp %s/%s canceled: approval required but not granted (%s). Do NOT retry; ask the user whether this tool should be allowed.", t.server, t.spec.Name, decision.Reason),
				IsError: true,
				Data:    map[string]any{"declined": true, "server": t.server, "tool": t.spec.Name, "decided_by": decision.DecidedBy},
			}
		}
	}

	result, err := t.client.CallTool(ctx, t.spec.Name, args)
	if err != nil {
		return tools.Result{
			Content: fmt.Sprintf("mcp %s/%s failed: %v", t.server, t.spec.Name, err),
			IsError: true,
			Data:    map[string]any{"server": t.server, "tool": t.spec.Name},
		}
	}
	content, truncated := renderContent(result.Content)
	return tools.Result{
		Content:   content,
		IsError:   result.IsError,
		Truncated: truncated,
		Data:      map[string]any{"server": t.server, "tool": t.spec.Name, "blocks": len(result.Content)},
	}
}

// normalizeSchema 保证 inputSchema 是对象 schema；服务器给的字段原样保留。
func normalizeSchema(raw json.RawMessage) json.RawMessage {
	const fallback = `{"type":"object","properties":{}}`
	var schema map[string]any
	if len(strings.TrimSpace(string(raw))) == 0 || json.Unmarshal(raw, &schema) != nil || schema == nil {
		return json.RawMessage(fallback)
	}
	if _, ok := schema["type"]; !ok {
		schema["type"] = "object"
	}
	if schema["type"] == "object" {
		if _, ok := schema["properties"]; !ok {
			schema["properties"] = map[string]any{}
		}
	}
	encoded, err := json.Marshal(schema)
	if err != nil {
		return json.RawMessage(fallback)
	}
	return encoded
}

// renderContent 把 MCP 的内容块拼成纯文本；图片等二进制只留占位符。
func renderContent(blocks []Content) (string, bool) {
	parts := make([]string, 0, len(blocks))
	for _, block := range blocks {
		switch block.Type {
		case "text":
			parts = append(parts, block.Text)
		case "image":
			mime := block.MimeType
			if mime == "" {
				mime = "image"
			}
			parts = append(parts, fmt.Sprintf("[%s omitted, %d base64 chars]", mime, len(block.Data)))
		case "resource":
			parts = append(parts, fmt.Sprintf("[resource: %s]", resourceRef(block)))
		default:
			parts = append(parts, fmt.Sprintf("[unsupported content type %q]", block.Type))
		}
	}
	text := strings.Join(parts, "\n")
	if strings.TrimSpace(text) == "" {
		return "(no output)", false
	}
	if len(text) > maxToolOutput {
		return clipUTF8(text, maxToolOutput) + "\n...[mcp output truncated]", true
	}
	return text, false
}

func resourceRef(block Content) string {
	if block.URI != "" {
		return block.URI
	}
	var resource struct {
		URI  string `json:"uri"`
		Text string `json:"text"`
	}
	if len(block.Resource) > 0 && json.Unmarshal(block.Resource, &resource) == nil {
		if resource.URI != "" {
			return resource.URI
		}
		if resource.Text != "" {
			return clipUTF8(resource.Text, 200)
		}
	}
	return "embedded"
}

// clipUTF8 按字节裁剪但不切断多字节字符。
func clipUTF8(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	cut := text[:limit]
	for len(cut) > 0 && !utf8.ValidString(cut) {
		cut = cut[:len(cut)-1]
	}
	return cut
}
