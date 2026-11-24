package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// protocolVersion 是客户端声明的 MCP 协议版本。
	protocolVersion = "2024-11-05"
	// maxLineBytes 是单条 JSON-RPC 消息的上限（stdio 以换行分隔）。
	maxLineBytes = 8 << 20
	// maxPages 是 tools/list 分页的安全上限。
	maxPages = 20
)

// rpcError 是 JSON-RPC 错误对象。
type rpcError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

func (e *rpcError) Error() string {
	if e == nil {
		return ""
	}
	if len(e.Data) > 0 {
		return fmt.Sprintf("mcp error %d: %s (%s)", e.Code, e.Message, strings.TrimSpace(string(e.Data)))
	}
	return fmt.Sprintf("mcp error %d: %s", e.Code, e.Message)
}

type rpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      *int64 `json:"id,omitempty"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      *int64          `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *rpcError       `json:"error"`
}

// InitInfo 是 initialize 的结果。
type InitInfo struct {
	ProtocolVersion string         `json:"protocolVersion"`
	ServerInfo      ServerInfo     `json:"serverInfo"`
	Capabilities    map[string]any `json:"capabilities"`
	Instructions    string         `json:"instructions"`
}

// ServerInfo 是 MCP 服务器自报的名字与版本。
type ServerInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

// ToolSpec 是 tools/list 里的一个工具。
type ToolSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

// Content 是 tools/call 结果里的一个内容块。
type Content struct {
	Type     string          `json:"type"`
	Text     string          `json:"text"`
	Data     string          `json:"data"`
	MimeType string          `json:"mimeType"`
	URI      string          `json:"uri"`
	Resource json.RawMessage `json:"resource"`
}

// ToolCallResult 是 tools/call 的结果。
type ToolCallResult struct {
	Content []Content `json:"content"`
	IsError bool      `json:"isError"`
}

// Client 是一个 stdio MCP 客户端（一个子进程 = 一个服务器）。
type Client struct {
	server Server
	cmd    *exec.Cmd
	stdin  io.WriteCloser

	mu      sync.Mutex
	nextID  int64
	pending map[int64]chan rpcResponse

	done      chan struct{}
	closeOnce sync.Once
	stderr    *tailBuffer
}

// Start 拉起服务器子进程；workDir 作为默认工作目录。
func Start(server Server, workDir string) (*Client, error) {
	cmd := exec.Command(server.Command, server.Args...)
	switch {
	case strings.TrimSpace(server.Cwd) != "":
		cmd.Dir = server.Cwd
	case strings.TrimSpace(workDir) != "":
		cmd.Dir = workDir
	}
	cmd.Env = buildEnv(server.Env)

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("mcp %s: stdin pipe failed: %w", server.Name, err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("mcp %s: stdout pipe failed: %w", server.Name, err)
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return nil, fmt.Errorf("mcp %s: stderr pipe failed: %w", server.Name, err)
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("mcp %s: start %q failed: %w", server.Name, server.Command, err)
	}

	client := &Client{
		server:  server,
		cmd:     cmd,
		stdin:   stdin,
		pending: make(map[int64]chan rpcResponse),
		done:    make(chan struct{}),
		stderr:  newTailBuffer(2048),
	}
	go client.readLoop(stdout)
	go func() {
		_, _ = io.Copy(client.stderr, stderrPipe)
	}()
	go func() {
		// Wait 负责回收进程；readLoop 读到 EOF 后退出，两边都靠 done 收尾。
		_ = cmd.Wait()
		close(client.done)
	}()
	return client, nil
}

// Server 返回客户端对应的配置。
func (c *Client) Server() Server { return c.server }

// Initialize 完成握手（initialize + notifications/initialized）。
func (c *Client) Initialize(ctx context.Context) (InitInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, c.server.Timeout())
	defer cancel()

	raw, err := c.call(ctx, "initialize", map[string]any{
		"protocolVersion": protocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo": map[string]any{
			"name":    "ai-agent-harness",
			"version": "0.1",
		},
	})
	if err != nil {
		return InitInfo{}, err
	}
	var info InitInfo
	if err := json.Unmarshal(raw, &info); err != nil {
		return InitInfo{}, fmt.Errorf("mcp %s: parse initialize result failed: %w", c.server.Name, err)
	}
	// 通知失败不致命：有些服务器不等这条也会继续工作。
	_ = c.notify("notifications/initialized", map[string]any{})
	return info, nil
}

// ListTools 拉取全部工具（自动翻页）。
func (c *Client) ListTools(ctx context.Context) ([]ToolSpec, error) {
	ctx, cancel := context.WithTimeout(ctx, c.server.Timeout())
	defer cancel()

	var all []ToolSpec
	cursor := ""
	for page := 0; page < maxPages; page++ {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		raw, err := c.call(ctx, "tools/list", params)
		if err != nil {
			return nil, err
		}
		var payload struct {
			Tools      []ToolSpec `json:"tools"`
			NextCursor string     `json:"nextCursor"`
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			return nil, fmt.Errorf("mcp %s: parse tools/list failed: %w", c.server.Name, err)
		}
		all = append(all, payload.Tools...)
		if payload.NextCursor == "" {
			break
		}
		cursor = payload.NextCursor
	}
	return all, nil
}

// CallTool 调用服务器上的一个工具。
func (c *Client) CallTool(ctx context.Context, name string, args map[string]any) (ToolCallResult, error) {
	ctx, cancel := context.WithTimeout(ctx, c.server.Timeout())
	defer cancel()

	if args == nil {
		args = map[string]any{}
	}
	raw, err := c.call(ctx, "tools/call", map[string]any{"name": name, "arguments": args})
	if err != nil {
		return ToolCallResult{}, err
	}
	var result ToolCallResult
	if err := json.Unmarshal(raw, &result); err != nil {
		return ToolCallResult{}, fmt.Errorf("mcp %s: parse tools/call result failed: %w", c.server.Name, err)
	}
	return result, nil
}

// Close 关闭 stdin，等进程退出；超时则强杀。
func (c *Client) Close() {
	c.closeOnce.Do(func() {
		_ = c.stdin.Close()
		select {
		case <-c.done:
		case <-time.After(2 * time.Second):
			if c.cmd.Process != nil {
				_ = c.cmd.Process.Kill()
			}
			<-c.done
		}
	})
}

// StderrTail 返回子进程 stderr 的尾部，用于错误信息。
func (c *Client) StderrTail() string {
	if c.stderr == nil {
		return ""
	}
	return strings.TrimSpace(c.stderr.String())
}

func (c *Client) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	c.mu.Lock()
	c.nextID++
	id := c.nextID
	ch := make(chan rpcResponse, 1)
	c.pending[id] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()

	if err := c.write(rpcRequest{JSONRPC: "2.0", ID: &id, Method: method, Params: params}); err != nil {
		return nil, err
	}

	select {
	case <-ctx.Done():
		return nil, fmt.Errorf("mcp %s: %s timed out: %w", c.server.Name, method, ctx.Err())
	case <-c.done:
		detail := c.StderrTail()
		if detail != "" {
			return nil, fmt.Errorf("mcp %s: server exited during %s: %s", c.server.Name, method, detail)
		}
		return nil, fmt.Errorf("mcp %s: server exited during %s", c.server.Name, method)
	case resp := <-ch:
		if resp.Error != nil {
			return nil, resp.Error
		}
		return resp.Result, nil
	}
}

func (c *Client) notify(method string, params any) error {
	return c.write(rpcRequest{JSONRPC: "2.0", Method: method, Params: params})
}

func (c *Client) write(req rpcRequest) error {
	payload, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("mcp %s: encode request failed: %w", c.server.Name, err)
	}
	payload = append(payload, '\n')
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, err := c.stdin.Write(payload); err != nil {
		return fmt.Errorf("mcp %s: write request failed: %w", c.server.Name, err)
	}
	return nil
}

func (c *Client) readLoop(stdout io.Reader) {
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 0, 64*1024), maxLineBytes)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var resp rpcResponse
		if err := json.Unmarshal([]byte(line), &resp); err != nil {
			// 服务器往 stdout 打日志的并不少见：跳过而不是整条连接失败。
			continue
		}
		if resp.ID == nil {
			continue // 通知（如 tools/list_changed）暂时不处理
		}
		c.mu.Lock()
		ch, ok := c.pending[*resp.ID]
		c.mu.Unlock()
		if !ok {
			continue
		}
		select {
		case ch <- resp:
		default:
		}
	}
}

func buildEnv(extra map[string]string) []string {
	env := os.Environ()
	if len(extra) == 0 {
		return env
	}
	keys := make([]string, 0, len(extra))
	for key := range extra {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		env = append(env, key+"="+extra[key])
	}
	return env
}

// tailBuffer 是只保留最后 N 字节的环形缓冲。
type tailBuffer struct {
	mu    sync.Mutex
	limit int
	buf   []byte
}

func newTailBuffer(limit int) *tailBuffer { return &tailBuffer{limit: limit} }

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.limit {
		t.buf = t.buf[len(t.buf)-t.limit:]
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}
