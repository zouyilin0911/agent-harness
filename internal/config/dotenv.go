// Package config 的 dotenv 支持：从 shell 配置文件里安全地读取 KEY=VALUE。
//
// 为什么需要：进程只能看到"父 shell 已经 export 的环境变量"。
// 从 Windows 直接 `wsl.exe -e bash -c ...` 启动的是非登录 shell，不会加载 ~/.zsh_profile，
// 于是 TOKEN_HUB_APIKEY 不在环境里。这里用"解析"而不是"source"的方式兜底：
// 不执行任何 shell 代码，只识别 `export KEY=VALUE` / `KEY=VALUE` 这类纯赋值行。
package config

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// DefaultEnvFiles 返回默认的 dotenv 候选文件（按顺序，先命中先用）。
func DefaultEnvFiles() []string {
	var paths []string
	if home, err := os.UserHomeDir(); err == nil {
		paths = append(paths,
			filepath.Join(home, ".config", "ai-agent", "env"),
			filepath.Join(home, ".zsh_profile"),
			filepath.Join(home, ".profile"),
		)
	}
	return paths
}

// ParseEnvFile 解析 dotenv 风格文件，返回 KEY -> VALUE。
//
// 只接受以下两类行，其余一律忽略（注释、函数定义、if 块、eval 等）：
//
//	export KEY=VALUE
//	KEY=VALUE
//
// 值支持单/双引号包裹；不做变量展开（避免引入 shell 语义）。
func ParseEnvFile(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	out := map[string]string{}
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:eq])
		if !isEnvName(key) {
			continue
		}
		value := strings.TrimSpace(line[eq+1:])
		value = trimQuotes(value)
		if value == "" {
			continue
		}
		out[key] = value
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("config: read env file %q failed: %w", path, err)
	}
	return out, nil
}

func isEnvName(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		switch {
		case r == '_':
		case r >= 'A' && r <= 'Z':
		case r >= 'a' && r <= 'z':
		case r >= '0' && r <= '9' && i > 0:
		default:
			return false
		}
	}
	return true
}

func trimQuotes(s string) string {
	if len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'') {
			return s[1 : len(s)-1]
		}
	}
	// 去掉行尾注释：只处理 "value # comment" 这种未加引号的形式
	if idx := strings.Index(s, " #"); idx > 0 {
		s = strings.TrimSpace(s[:idx])
	}
	return s
}

// ResolveAPIKeyWithFiles 在 ResolveAPIKey 的基础上增加 env 文件兜底。
//
// 顺序：配置里的 api_key > 真实环境变量 > envFiles（按顺序）> none。
func (c Config) ResolveAPIKeyWithFiles(envFiles ...string) (string, string) {
	if key, source := c.ResolveAPIKey(); key != "" {
		return key, source
	}
	name := c.LLM.APIKeyEnv
	if name == "" {
		name = DefaultAPIKeyEnv
	}
	for _, path := range envFiles {
		if path == "" {
			continue
		}
		values, err := ParseEnvFile(path)
		if err != nil {
			continue
		}
		if v := strings.TrimSpace(values[name]); v != "" {
			return v, "envfile:" + path
		}
	}
	return "", "none"
}
