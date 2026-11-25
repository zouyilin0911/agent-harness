package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

// TestMain 让同一个测试二进制兼职假的 MCP 服务器：
// 子进程带着 MCP_FAKE_SERVER=1 启动时，直接跑 stdio 服务循环，不进入测试框架。
func TestMain(m *testing.M) {
	if os.Getenv("MCP_FAKE_SERVER") == "1" {
		runFakeServer()
		return
	}
	os.Exit(m.Run())
}

func runFakeServer() {
	if os.Getenv("MCP_FAKE_EXIT") == "1" {
		return // 立刻退出，模拟启动即崩溃的服务器
	}
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 0, 64*1024), 1<<20)
	writer := bufio.NewWriter(os.Stdout)

	reply := func(id int64, payload map[string]any) {
		payload["jsonrpc"] = "2.0"
		payload["id"] = id
		data, _ := json.Marshal(payload)
		writer.Write(data)
		writer.WriteByte('\n')
		writer.Flush()
	}

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var req struct {
			ID     *int64          `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.Unmarshal([]byte(line), &req); err != nil || req.ID == nil {
			continue // 通知或噪声
		}
		switch req.Method {
		case "initialize":
			reply(*req.ID, map[string]any{
				"result": map[string]any{
					"protocolVersion": "2024-11-05",
					"capabilities":    map[string]any{"tools": map[string]any{}},
					"serverInfo":      map[string]any{"name": "fake", "version": "0.0.1"},
				},
			})
		case "tools/list":
			reply(*req.ID, map[string]any{
				"result": map[string]any{"tools": []any{
					map[string]any{
						"name":        "echo",
						"description": "echo back the text",
						"inputSchema": map[string]any{
							"type":       "object",
							"properties": map[string]any{"text": map[string]any{"type": "string"}},
							"required":   []string{"text"},
						},
					},
					map[string]any{"name": "fail", "description": "always fails", "inputSchema": map[string]any{"type": "object"}},
					map[string]any{"name": "slow", "description": "never answers in time", "inputSchema": map[string]any{"type": "object"}},
					map[string]any{"name": "picture", "description": "returns an image", "inputSchema": map[string]any{"type": "object"}},
					map[string]any{"name": "big.output", "description": "returns a lot of text", "inputSchema": map[string]any{"type": "object"}},
				}},
			})
		case "tools/call":
			var params struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			}
			_ = json.Unmarshal(req.Params, &params)
			switch params.Name {
			case "echo":
				text, _ := params.Arguments["text"].(string)
				reply(*req.ID, map[string]any{
					"result": map[string]any{"content": []any{map[string]any{"type": "text", "text": "echo: " + text}}},
				})
			case "fail":
				reply(*req.ID, map[string]any{
					"result": map[string]any{
						"content": []any{map[string]any{"type": "text", "text": "boom"}},
						"isError": true,
					},
				})
			case "slow":
				time.Sleep(3 * time.Second)
				reply(*req.ID, map[string]any{"result": map[string]any{"content": []any{}}})
			case "picture":
				reply(*req.ID, map[string]any{
					"result": map[string]any{"content": []any{map[string]any{"type": "image", "data": "AAAA", "mimeType": "image/png"}}},
				})
			case "big.output":
				reply(*req.ID, map[string]any{
					"result": map[string]any{"content": []any{map[string]any{"type": "text", "text": strings.Repeat("x", maxToolOutput+100)}}},
				})
			default:
				reply(*req.ID, map[string]any{
					"error": map[string]any{"code": -32602, "message": "unknown tool " + params.Name},
				})
			}
		default:
			reply(*req.ID, map[string]any{
				"error": map[string]any{"code": -32601, "message": "unknown method " + req.Method},
			})
		}
	}
}

// fakeServer 返回一个指向测试二进制自身的服务器配置。
func fakeServer(t *testing.T, timeoutSeconds int) Server {
	t.Helper()
	enabled := true
	return Server{
		Name:           "fake",
		Command:        os.Args[0],
		Env:            map[string]string{"MCP_FAKE_SERVER": "1"},
		TimeoutSeconds: timeoutSeconds,
		Enabled:        &enabled,
	}
}

func startFake(t *testing.T) *Client {
	t.Helper()
	client, err := Start(fakeServer(t, 5), t.TempDir())
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(client.Close)
	if _, err := client.Initialize(context.Background()); err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	return client
}

func TestClientHandshakeAndListTools(t *testing.T) {
	client, err := Start(fakeServer(t, 5), t.TempDir())
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer client.Close()

	info, err := client.Initialize(context.Background())
	if err != nil {
		t.Fatalf("Initialize: %v", err)
	}
	if info.ServerInfo.Name != "fake" || info.ProtocolVersion != protocolVersion {
		t.Fatalf("initialize info = %+v", info)
	}

	specs, err := client.ListTools(context.Background())
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if len(specs) != 5 {
		t.Fatalf("got %d tools, want 5: %+v", len(specs), specs)
	}
	if specs[0].Name != "echo" || specs[0].Description == "" {
		t.Fatalf("unexpected first tool: %+v", specs[0])
	}
}

func TestClientCallTool(t *testing.T) {
	client := startFake(t)

	result, err := client.CallTool(context.Background(), "echo", map[string]any{"text": "hi"})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if len(result.Content) != 1 || result.Content[0].Text != "echo: hi" {
		t.Fatalf("result = %+v", result)
	}

	failed, err := client.CallTool(context.Background(), "fail", nil)
	if err != nil {
		t.Fatalf("CallTool fail: %v", err)
	}
	if !failed.IsError {
		t.Fatalf("fail tool should set isError: %+v", failed)
	}

	if _, err := client.CallTool(context.Background(), "nope", nil); err == nil {
		t.Fatal("unknown tool should return an rpc error")
	}
}

func TestClientTimeout(t *testing.T) {
	client, err := Start(fakeServer(t, 1), t.TempDir())
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer client.Close()
	if _, err := client.Initialize(context.Background()); err != nil {
		t.Fatalf("Initialize: %v", err)
	}

	start := time.Now()
	if _, err := client.CallTool(context.Background(), "slow", nil); err == nil {
		t.Fatal("slow tool should time out")
	} else if !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("error = %v, want timeout", err)
	}
	if elapsed := time.Since(start); elapsed > 2500*time.Millisecond {
		t.Fatalf("timeout took %s, want ~1s", elapsed)
	}
}

func TestToolAdapter(t *testing.T) {
	client := startFake(t)
	specs, err := client.ListTools(context.Background())
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	var echo ToolSpec
	for _, spec := range specs {
		if spec.Name == "echo" {
			echo = spec
		}
	}

	tool := newToolAdapter(client, echo, ToolName("fake", echo.Name), false)
	if tool.Name() != "mcp_fake_echo" {
		t.Fatalf("tool name = %q", tool.Name())
	}
	if !strings.Contains(tool.Description(), "mcp server") {
		t.Fatalf("description = %q", tool.Description())
	}
	var schema map[string]any
	if err := json.Unmarshal(tool.Parameters(), &schema); err != nil {
		t.Fatalf("parameters not json: %v", err)
	}
	if schema["type"] != "object" {
		t.Fatalf("schema = %v", schema)
	}

	result := tool.Execute(context.Background(), map[string]any{"text": "yo"})
	if result.IsError || !strings.Contains(result.Content, "echo: yo") {
		t.Fatalf("execute = %q (error=%v)", result.Content, result.IsError)
	}
}

func TestToolRenderContent(t *testing.T) {
	client := startFake(t)
	specs, _ := client.ListTools(context.Background())
	byName := make(map[string]ToolSpec, len(specs))
	for _, spec := range specs {
		byName[spec.Name] = spec
	}

	image := newToolAdapter(client, byName["picture"], ToolName("fake", "picture"), false)
	result := image.Execute(context.Background(), nil)
	if result.IsError || !strings.Contains(result.Content, "image/png omitted") {
		t.Fatalf("image content = %q", result.Content)
	}

	big := newToolAdapter(client, byName["big.output"], ToolName("fake", "big.output"), false)
	result = big.Execute(context.Background(), nil)
	if !result.Truncated || len(result.Content) > maxToolOutput+100 {
		t.Fatalf("big output not truncated: len=%d truncated=%v", len(result.Content), result.Truncated)
	}
}

func TestToolNameSanitize(t *testing.T) {
	cases := map[[2]string]string{
		{"fake", "echo"}:             "mcp_fake_echo",
		{"Files-Server", "read..me"}: "mcp_files_server_read_me",
		{"a", "工具"}:                  "mcp_a",
	}
	for input, want := range cases {
		got := ToolName(input[0], input[1])
		if want == "mcp_a" {
			if !strings.HasPrefix(got, "mcp_a") {
				t.Fatalf("ToolName(%v) = %q", input, got)
			}
			continue
		}
		if got != want {
			t.Fatalf("ToolName(%v) = %q, want %q", input, got, want)
		}
	}
	long := ToolName("server", strings.Repeat("verylongtoolname", 10))
	if len(long) > 64 {
		t.Fatalf("tool name too long: %d", len(long))
	}
}

func TestConnectAndPromptSection(t *testing.T) {
	servers := []Server{fakeServer(t, 5)}
	connected, failures := Connect(context.Background(), servers, t.TempDir())
	defer CloseAll(connected)
	if len(failures) != 0 {
		t.Fatalf("failures: %+v", failures)
	}
	if len(connected) != 1 || len(connected[0].Tools) != 5 {
		t.Fatalf("connected = %+v", connected)
	}

	section := PromptSection(connected)
	if !strings.Contains(section, "## mcp servers") || !strings.Contains(section, "fake") {
		t.Fatalf("prompt section = %q", section)
	}
	if PromptSection(nil) != "" {
		t.Fatal("empty list should render nothing")
	}
}

func TestConnectSkipsBrokenAndDisabled(t *testing.T) {
	disabled := false
	broken := Server{Name: "broken", Command: "/nonexistent/mcp-server-binary", TimeoutSeconds: 2}
	off := Server{Name: "off", Command: os.Args[0], Enabled: &disabled}

	connected, failures := Connect(context.Background(), []Server{broken, off}, t.TempDir())
	defer CloseAll(connected)
	if len(connected) != 0 {
		t.Fatalf("connected = %+v, want none", connected)
	}
	if len(failures) != 1 || failures[0].Server.Name != "broken" {
		t.Fatalf("failures = %+v, want one for broken", failures)
	}
}

func TestClientHandlesServerExit(t *testing.T) {
	// 服务器进程立刻退出：调用应该尽快报错而不是挂住。
	server := Server{Name: "quits", Command: os.Args[0], TimeoutSeconds: 5,
		Env: map[string]string{"MCP_FAKE_SERVER": "1", "MCP_FAKE_EXIT": "1"}}
	client, err := Start(server, t.TempDir())
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer client.Close()
	if _, err := client.ListTools(context.Background()); err == nil {
		t.Fatal("expected an error when the server is not speaking mcp")
	}
}
