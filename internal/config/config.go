// Package config 负责读取配置并处理 flag/env/file/default 的优先级。
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
)

const (
	// DefaultBaseURL 是内置的 TokenHub 网关地址。
	DefaultBaseURL = "https://cn-api.tokenhub.com/v1"
	// DefaultModel 是内置的 TokenHub 模型名。
	DefaultModel = "deepseek-v4.1-flash"
	// DefaultAPIKeyEnv 是内置的 API key 环境变量名。
	DefaultAPIKeyEnv = "TOKEN_HUB_APIKEY"
)

// Config 是完整配置。
type Config struct {
	LLM     LLMConfig     `json:"llm"`
	Harness HarnessConfig `json:"harness"`

	keySource string
}

// LLMConfig 是模型网关配置。
type LLMConfig struct {
	BaseURL        string  `json:"base_url"`
	Model          string  `json:"model"`
	APIKey         string  `json:"api_key"`
	APIKeyEnv      string  `json:"api_key_env"`
	Temperature    float64 `json:"temperature"`
	TimeoutSeconds int     `json:"timeout_seconds"`
}

// HarnessConfig 是运行期配置。
type HarnessConfig struct {
	MaxSteps  int    `json:"max_steps"`
	MaxTokens int    `json:"max_tokens"`
	DataDir   string `json:"data_dir"`
	SkillsDir string `json:"skills_dir"`
}

// Default 返回内置默认配置。
func Default() Config {
	return Config{
		LLM: LLMConfig{
			BaseURL:        DefaultBaseURL,
			Model:          DefaultModel,
			APIKeyEnv:      DefaultAPIKeyEnv,
			Temperature:    0.2,
			TimeoutSeconds: 120,
		},
		Harness: HarnessConfig{
			MaxSteps:  16,
			MaxTokens: 500000,
			DataDir:   "var",
			SkillsDir: "skills",
		},
	}
}

// Load 按 -config / config.local.json / config.json / 默认的顺序读取配置。
// 文件不存在时返回默认值且 error 为 nil；JSON 解析失败返回 error。
func Load(path string) (*Config, error) {
	cfg := Default()
	file := path
	if file == "" {
		for _, candidate := range []string{"config.local.json", "config.json"} {
			if _, err := os.Stat(candidate); err == nil {
				file = candidate
				break
			} else if !errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("config: stat %q failed: %w", candidate, err)
			}
		}
	}
	if file == "" {
		return &cfg, nil
	}

	data, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		return &cfg, nil
	}
	if err != nil {
		return nil, fmt.Errorf("config: read %q failed: %w", file, err)
	}
	var fileCfg Config
	if err := json.Unmarshal(data, &fileCfg); err != nil {
		return nil, fmt.Errorf("config: parse %q failed: %w", file, err)
	}
	if fileCfg.LLM.APIKey != "" {
		fileCfg.keySource = "config"
	}
	merged := Merge(cfg, fileCfg)
	return &merged, nil
}

// ApplyEnv 用 LLM_BASE_URL / LLM_API_KEY / LLM_MODEL 覆盖配置。
func ApplyEnv(cfg Config) Config {
	out := cfg
	if value := strings.TrimSpace(os.Getenv("LLM_BASE_URL")); value != "" {
		out.LLM.BaseURL = value
	}
	if value := strings.TrimSpace(os.Getenv("LLM_MODEL")); value != "" {
		out.LLM.Model = value
	}
	if value := strings.TrimSpace(os.Getenv("LLM_API_KEY")); value != "" {
		out.LLM.APIKey = value
		out.keySource = "env"
	}
	return out
}

// Merge 用 override 中的非零字段覆盖 base，供 flag 覆盖环境变量使用。
func Merge(base, override Config) Config {
	out := base
	if override.LLM.BaseURL != "" {
		out.LLM.BaseURL = override.LLM.BaseURL
	}
	if override.LLM.Model != "" {
		out.LLM.Model = override.LLM.Model
	}
	if override.LLM.APIKey != "" {
		out.LLM.APIKey = override.LLM.APIKey
	}
	if override.LLM.APIKeyEnv != "" {
		out.LLM.APIKeyEnv = override.LLM.APIKeyEnv
	}
	if override.LLM.Temperature != 0 {
		out.LLM.Temperature = override.LLM.Temperature
	}
	if override.LLM.TimeoutSeconds != 0 {
		out.LLM.TimeoutSeconds = override.LLM.TimeoutSeconds
	}
	if override.Harness.MaxSteps != 0 {
		out.Harness.MaxSteps = override.Harness.MaxSteps
	}
	if override.Harness.MaxTokens != 0 {
		out.Harness.MaxTokens = override.Harness.MaxTokens
	}
	if override.Harness.DataDir != "" {
		out.Harness.DataDir = override.Harness.DataDir
	}
	if override.Harness.SkillsDir != "" {
		out.Harness.SkillsDir = override.Harness.SkillsDir
	}
	if override.keySource != "" {
		out.keySource = override.keySource
	}
	return out
}

// ResolveAPIKey 按 api_key > api_key_env 的顺序解析 key，并返回来源。
// 来源为 config / env / none。
func (c Config) ResolveAPIKey() (string, string) {
	if c.LLM.APIKey != "" {
		source := c.keySource
		if source == "" {
			source = "config"
		}
		return c.LLM.APIKey, source
	}
	if c.LLM.APIKeyEnv != "" {
		if value := strings.TrimSpace(os.Getenv(c.LLM.APIKeyEnv)); value != "" {
			return value, "env"
		}
	}
	return "", "none"
}
