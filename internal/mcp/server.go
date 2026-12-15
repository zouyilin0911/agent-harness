// Package mcp 以客户端身份接入 MCP（Model Context Protocol）服务器。
//
// 与 skills 同一套思路：一个目录 = 一个 server.json（可带启动脚本），
// 装在软件自己的目录下（默认 ~/.ai_agent/mcp/servers/<name>/），
// 启动时逐个拉起子进程、完成 initialize 握手、把 tools/list 注册成工具。
//
// 传输目前只实现 stdio（本地子进程）；远程 HTTP/SSE 留作后续。
// 安全边界：server.json 里的 command 会被直接 exec，装一个服务器 = 信任它的代码，
// 所以安装只走人工 CLI，不在 run 中自动安装。
package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/zouyilin0911/agent-harness/internal/logx"
)

const (
	defaultTimeoutSeconds = 15
	maxTimeoutSeconds     = 120
	// manifestFile 是每个服务器目录里的配置文件名。
	manifestFile = "server.json"
)

var namePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{1,40}$`)

// Server 是一个 MCP 服务器的配置（server.json）。
type Server struct {
	// Name 是服务器名，也是目录名；工具会以 mcp_<name>_<tool> 的形式暴露。
	Name        string            `json:"name"`
	Description string            `json:"description"`
	Command     string            `json:"command"`
	Args        []string          `json:"args"`
	Env         map[string]string `json:"env"`
	// Cwd 是子进程工作目录；空值表示 agent 的工作目录。
	Cwd string `json:"cwd"`
	// TimeoutSeconds 是单次请求（含 initialize）的超时，默认 15s，上限 120s。
	TimeoutSeconds int `json:"timeout_seconds"`
	// Enabled 为 false 时不启动；缺省视为启用。
	Enabled *bool `json:"enabled"`
	// RequireApproval 为 true 时，每次工具调用都走授权链（policy 的 mcp-call）。
	// 默认 false：服务器在安装时就已被信任（command 会被直接 exec）。
	RequireApproval bool `json:"require_approval"`

	// Dir 是加载时这个配置所在的目录（安装位置）。
	Dir string `json:"-"`
	// Root 是它来自哪个根目录标签（project / installed）。
	Root string `json:"-"`
}

// IsEnabled 报告服务器是否启用（缺省启用）。
func (s Server) IsEnabled() bool { return s.Enabled == nil || *s.Enabled }

// Timeout 返回单次请求超时。
func (s Server) Timeout() time.Duration {
	seconds := s.TimeoutSeconds
	if seconds <= 0 {
		seconds = defaultTimeoutSeconds
	}
	if seconds > maxTimeoutSeconds {
		seconds = maxTimeoutSeconds
	}
	return time.Duration(seconds) * time.Second
}

// Root 是一处服务器配置目录。
type Root struct {
	Dir   string
	Label string
}

// DefaultHome 返回 MCP 配置根目录：$AI_AGENT_HOME/mcp，否则 ~/.ai_agent/mcp。
func DefaultHome() (string, error) {
	if home := strings.TrimSpace(os.Getenv("AI_AGENT_HOME")); home != "" {
		abs, err := filepath.Abs(home)
		if err != nil {
			return "", fmt.Errorf("mcp: resolve AI_AGENT_HOME failed: %w", err)
		}
		return filepath.Join(abs, "mcp"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("mcp: resolve user home failed: %w", err)
	}
	return filepath.Join(home, ".ai_agent", "mcp"), nil
}

// ServersDir 返回某个 MCP 根目录下的 servers/ 子目录。
func ServersDir(home string) string { return filepath.Join(home, "servers") }

// Validate 校验配置。
func Validate(server Server) error {
	if !namePattern.MatchString(server.Name) {
		return fmt.Errorf("name %q does not match %s", server.Name, namePattern.String())
	}
	if strings.TrimSpace(server.Command) == "" {
		return errors.New("command must not be empty")
	}
	if strings.ContainsAny(server.Command, "\r\n") {
		return errors.New("command must be a single executable name without newlines")
	}
	for i, arg := range server.Args {
		if strings.ContainsAny(arg, "\r\n") {
			return fmt.Errorf("args[%d] must not contain newlines", i)
		}
	}
	if server.Cwd != "" && strings.ContainsAny(server.Cwd, "\r\n") {
		return errors.New("cwd must not contain newlines")
	}
	if server.TimeoutSeconds < 0 {
		return errors.New("timeout_seconds must not be negative")
	}
	for key := range server.Env {
		if strings.TrimSpace(key) == "" {
			return errors.New("env keys must not be empty")
		}
	}
	return nil
}

// LoadServers 按顺序加载多个根目录下的服务器；同名先到先得（项目覆盖已安装）。
func LoadServers(roots []Root) ([]Server, error) {
	var loaded []Server
	seen := make(map[string]Root)
	visited := make(map[string]bool)

	for _, root := range roots {
		dir := strings.TrimSpace(root.Dir)
		if dir == "" {
			continue
		}
		abs, err := filepath.Abs(dir)
		if err != nil {
			return nil, fmt.Errorf("mcp: resolve root %q failed: %w", dir, err)
		}
		if visited[abs] {
			continue
		}
		visited[abs] = true

		servers, err := Entries(abs)
		if err != nil {
			return nil, err
		}
		label := root.Label
		if label == "" {
			label = abs
		}
		for _, entry := range servers {
			if entry.Err != nil {
				// 单个坏配置只跳过：不该因为一个手抄错的 server.json 让整个 run 起不来。
				logx.Errorf(context.Background(), "mcp: skipping %q: %v", entry.Dir, entry.Err)
				continue
			}
			server := entry.Server
			if _, ok := seen[server.Name]; ok {
				continue
			}
			seen[server.Name] = Root{Dir: abs, Label: label}
			server.Root = label
			loaded = append(loaded, server)
		}
	}
	return loaded, nil
}

// Entry 是目录里的一份配置：Err 非空表示这份配置读不出来或不合法，供 list 展示。
type Entry struct {
	Dir    string
	Server Server
	Err    error
}

// Entries 读取 dir 下所有服务器目录的配置，坏配置以 Err 返回而不是整体失败。
func Entries(dir string) ([]Entry, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("mcp: read directory %q failed: %w", dir, err)
	}
	var out []Entry
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		serverDir := filepath.Join(dir, entry.Name())
		data, err := os.ReadFile(filepath.Join(serverDir, manifestFile))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			out = append(out, Entry{Dir: serverDir, Err: err})
			continue
		}
		var server Server
		if err := json.Unmarshal(data, &server); err != nil {
			out = append(out, Entry{Dir: serverDir, Err: err})
			continue
		}
		if err := Validate(server); err != nil {
			out = append(out, Entry{Dir: serverDir, Server: server, Err: err})
			continue
		}
		server.Dir = serverDir
		out = append(out, Entry{Dir: serverDir, Server: server})
	}
	return out, nil
}
