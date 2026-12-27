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
	// DefaultLangfuseEndpoint 是 deploy/langfuse 默认映射的 OTLP/HTTP 端点。
	DefaultLangfuseEndpoint = "http://127.0.0.1:3100/api/public/otel/v1/traces"
)

// Config 是完整配置。
type Config struct {
	LLM       LLMConfig       `json:"llm"`
	Harness   HarnessConfig   `json:"harness"`
	Sandbox   SandboxConfig   `json:"sandbox"`
	Telemetry TelemetryConfig `json:"telemetry"`

	keySource string
}

// TelemetryConfig 是可选的 Langfuse / OTLP 导出配置。
// 默认关闭；凭据绝不写进日志或 ConfigView（与 LLM api_key 同纪律）。
type TelemetryConfig struct {
	Enabled         bool   `json:"enabled"`
	Endpoint        string `json:"endpoint"`
	PublicKey       string `json:"public_key"`
	SecretKey       string `json:"secret_key"`
	ProjectID       string `json:"project_id"`
	SessionID       string `json:"session_id"`
	FlushIntervalMS int    `json:"flush_interval_ms"`
	MaxContentChars int    `json:"max_content_chars"`
	ServiceName     string `json:"service_name"`
}

// SandboxConfig 选择命令执行后端。
//
// 默认 local：白名单 + 超时 + 进程组强杀，没有隔离——README 里写明了它不是安全边界。
// namespaces：Linux 用户/挂载/PID/网络命名空间 + tmpfs 遮罩，需要内核允许
// 非特权 user namespace（WSL 可用；Arch/Hardened 或容器里常被禁用）。
type SandboxConfig struct {
	// Backend 取 local | namespaces；空值等同 local。
	Backend string `json:"backend"`
	// Network 仅对 namespaces 生效：true 表示保留宿主网络（默认断网）。
	Network bool `json:"network"`
	// MaskPaths 覆盖默认遮罩列表（默认见 sandbox.DefaultMaskPaths）。
	MaskPaths []string `json:"mask_paths"`
	// FallbackLocal 表示隔离后端不可用时是否回退到 local；nil 视为 true。
	FallbackLocal *bool `json:"fallback_local"`

	// 以下仅 microsandbox 后端使用（microVM）。
	//
	// Image 必须显式给：命令跑在 VM 里，白名单放行 `go` 不代表镜像里装了 go，
	// 所以不做默认猜测（默认空值直接报错）。
	Image string `json:"image"`
	// CPUs / MemoryMiB 是 VM 配额。
	CPUs      uint8  `json:"cpus"`
	MemoryMiB uint32 `json:"memory_mib"`
	// GuestWorkDir 是工作区在 VM 内的挂载点（默认 /workspace）。
	GuestWorkDir string `json:"guest_workdir"`
	// InstallRuntime 允许首次运行下载 microsandbox runtime（几十 MB）。
	InstallRuntime bool `json:"install_runtime"`
	// RuntimeMSBPath / RuntimeLibkrunfwPath 指向手工预置的 runtime 文件，
	// 用于无法访问 GitHub Releases 的网络（两个必须同时给）。
	RuntimeMSBPath       string `json:"runtime_msb_path"`
	RuntimeLibkrunfwPath string `json:"runtime_libkrunfw_path"`
}

// LLMConfig 是模型网关配置。
type LLMConfig struct {
	// Models 是模型配置列表，按 priority 升序依次尝试；为空则回退到
	// 下方的单模型字段（BaseURL/Model/APIKey），保持向后兼容。
	Models []ModelConfig `json:"models"`

	BaseURL        string  `json:"base_url"`
	Model          string  `json:"model"`
	APIKey         string  `json:"api_key"`
	APIKeyEnv      string  `json:"api_key_env"`
	Temperature    float64 `json:"temperature"`
	TimeoutSeconds int     `json:"timeout_seconds"`
	// WebSearch 控制服务端联网工具：deepseek（默认，免费）/ off。
	// 走服务端工具时 DeepSeek 只收 token 费，不按次收费；
	// 直连 /v1/tools/search 才是按次计费的那条路。
	WebSearch string `json:"web_search"`
}

// ModelConfig 是单个模型后端配置，是「多模型 + 优先级切换」的最小单元。
type ModelConfig struct {
	// Name 是唯一标识，用于日志与打点；空值回退到 Model。
	Name      string `json:"name"`
	BaseURL   string `json:"base_url"`
	APIKey    string `json:"api_key"`
	APIKeyEnv string `json:"api_key_env"`
	Model     string `json:"model"`
	// Priority 越小越优先，[0] 为默认主模型。
	Priority int `json:"priority"`
	// PriceRatio 相对基准价格倍率；切换时超过上限会被拒绝（防向上跨档兜底）。
	PriceRatio float64 `json:"price_ratio"`
	// ContextLimit 是该模型的上下文窗口上限（token 数）。切换模型时，
	// 压缩水位与硬边界要按「目标模型」的窗口重新判定，而不是沿用主模型的
	// 全局阈值——不同模型的窗口大小和 tokenizer 切分差异很大，写死会
	// 出现「切到小窗口模型塞不下」或「明明还空却提前压缩」。
	// 0 表示未显式声明，回退到全局 Harness.ContextLimit。
	ContextLimit int `json:"context_limit"`
}

// HarnessConfig 是运行期配置。
type HarnessConfig struct {
	MaxSteps int `json:"max_steps"`
	// MaxTokens 是单次 run 的累计 token 预算（成本闸，0 = 不限）。
	// 每一步都要重发全量历史，所以累计用量会是单次上下文的十几倍，
	// 不要把它当成上下文长度来调。
	MaxTokens int `json:"max_tokens"`
	// ContextLimit 是单次请求的上下文估算上限（模型窗口闸）。
	ContextLimit int `json:"context_limit"`
	// CompactAtTokens 是压缩触发水位（成本闸），默认 96000（120K 窗口的 80%）。
	// 不建议设得过低：每次压缩都会重写历史，导致该请求的前缀缓存全部失效，
	// 压得太勤反而更贵（Codex 的 auto_compact_limit 也是这个教训）。
	// 它通常远小于 ContextLimit：前者是「模型装不下」，后者是「再大就不划算」。
	CompactAtTokens int `json:"compact_at_tokens"`
	// CompactKeepRecent 是压缩后保留的最近消息条数，默认 10。
	CompactKeepRecent int `json:"compact_keep_recent"`
	// ToolResultChars 是单条工具结果写入 memory 前的裁剪长度，默认 6000。
	ToolResultChars int    `json:"tool_result_chars"`
	DataDir         string `json:"data_dir"`
	// MemoryDir 是 Markdown 真源的根目录（user/ project/ session/）。
	// 生产配置指向 F:/ai-agent/memory；内置默认保持相对路径以便测试/CI 可移植。
	MemoryDir string `json:"memory_dir"`
	// MemoryBudgetChars 是长期记忆注入的字符预算，默认 6000；0 表示使用默认。
	MemoryBudgetChars int `json:"memory_budget_chars"`
	// SkillsDir 是项目级技能目录（相对当前工作目录），优先级高于 SkillsHome。
	SkillsDir string `json:"skills_dir"`
	// SkillsHome 是安装后的技能目录，空值表示 ~/.ai_agent/skills（$AI_AGENT_HOME/skills）。
	// 它是软件自己的目录，与当前工作目录无关，-skills-install 默认装到这里。
	SkillsHome string `json:"skills_home"`
	// MCPDir 是项目级 MCP 配置目录（直接含 <name>/server.json），默认 .mcp，优先级最高。
	MCPDir string `json:"mcp_dir"`
	// MCPHome 是已安装 MCP 的根目录，空值表示 ~/.ai_agent/mcp（$AI_AGENT_HOME/mcp）。
	MCPHome string `json:"mcp_home"`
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
			WebSearch:      "deepseek",
		},
		Harness: HarnessConfig{
			MaxSteps:     16,
			MaxTokens:    2000000,
			ContextLimit: 120000,
			// 压缩即一次前缀重写（缓存全失效），所以水位要贴近窗口而不是保守压低。
			// 96K = 120K 的 80%，给压缩后的继续生成留 20%。
			CompactAtTokens:   96000,
			CompactKeepRecent: 10,
			ToolResultChars:   6000,
			DataDir:           "var",
			MemoryDir:         "memory",
			MemoryBudgetChars: 6000,
			SkillsDir:         "skills",
			MCPDir:            ".mcp",
		},
		Sandbox: SandboxConfig{Backend: "local"},
		Telemetry: TelemetryConfig{
			Enabled:         false,
			Endpoint:        DefaultLangfuseEndpoint,
			FlushIntervalMS: 2000,
			MaxContentChars: 2048,
			ServiceName:     "agent-harness",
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
	if value := strings.TrimSpace(os.Getenv("LANGFUSE_ENABLED")); value != "" {
		switch strings.ToLower(value) {
		case "1", "true", "yes", "on":
			out.Telemetry.Enabled = true
		case "0", "false", "no", "off":
			out.Telemetry.Enabled = false
		}
	}
	if value := strings.TrimSpace(os.Getenv("LANGFUSE_ENDPOINT")); value != "" {
		out.Telemetry.Endpoint = value
	}
	if value := strings.TrimSpace(os.Getenv("LANGFUSE_PUBLIC_KEY")); value != "" {
		out.Telemetry.PublicKey = value
	}
	if value := strings.TrimSpace(os.Getenv("LANGFUSE_SECRET_KEY")); value != "" {
		out.Telemetry.SecretKey = value
	}
	if value := strings.TrimSpace(os.Getenv("LANGFUSE_PROJECT_ID")); value != "" {
		out.Telemetry.ProjectID = value
	}
	if value := strings.TrimSpace(os.Getenv("LANGFUSE_SESSION_ID")); value != "" {
		out.Telemetry.SessionID = value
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
	if override.LLM.Models != nil {
		out.LLM.Models = append([]ModelConfig(nil), override.LLM.Models...)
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
	if override.LLM.WebSearch != "" {
		out.LLM.WebSearch = override.LLM.WebSearch
	}
	if override.Harness.MaxSteps != 0 {
		out.Harness.MaxSteps = override.Harness.MaxSteps
	}
	if override.Harness.MaxTokens != 0 {
		out.Harness.MaxTokens = override.Harness.MaxTokens
	}
	if override.Harness.ContextLimit != 0 {
		out.Harness.ContextLimit = override.Harness.ContextLimit
	}
	if override.Harness.CompactAtTokens != 0 {
		out.Harness.CompactAtTokens = override.Harness.CompactAtTokens
	}
	if override.Harness.CompactKeepRecent != 0 {
		out.Harness.CompactKeepRecent = override.Harness.CompactKeepRecent
	}
	if override.Harness.ToolResultChars != 0 {
		out.Harness.ToolResultChars = override.Harness.ToolResultChars
	}
	if override.Harness.DataDir != "" {
		out.Harness.DataDir = override.Harness.DataDir
	}
	if override.Harness.MemoryDir != "" {
		out.Harness.MemoryDir = override.Harness.MemoryDir
	}
	if override.Harness.MemoryBudgetChars != 0 {
		out.Harness.MemoryBudgetChars = override.Harness.MemoryBudgetChars
	}
	if override.Harness.SkillsDir != "" {
		out.Harness.SkillsDir = override.Harness.SkillsDir
	}
	if override.Harness.SkillsHome != "" {
		out.Harness.SkillsHome = override.Harness.SkillsHome
	}
	if override.Harness.MCPDir != "" {
		out.Harness.MCPDir = override.Harness.MCPDir
	}
	if override.Harness.MCPHome != "" {
		out.Harness.MCPHome = override.Harness.MCPHome
	}
	if override.Sandbox.Backend != "" {
		out.Sandbox.Backend = override.Sandbox.Backend
	}
	if override.Sandbox.Network {
		out.Sandbox.Network = true
	}
	if override.Sandbox.MaskPaths != nil {
		out.Sandbox.MaskPaths = append([]string(nil), override.Sandbox.MaskPaths...)
	}
	if override.Sandbox.FallbackLocal != nil {
		out.Sandbox.FallbackLocal = override.Sandbox.FallbackLocal
	}
	if override.Sandbox.Image != "" {
		out.Sandbox.Image = override.Sandbox.Image
	}
	if override.Sandbox.CPUs != 0 {
		out.Sandbox.CPUs = override.Sandbox.CPUs
	}
	if override.Sandbox.MemoryMiB != 0 {
		out.Sandbox.MemoryMiB = override.Sandbox.MemoryMiB
	}
	if override.Sandbox.GuestWorkDir != "" {
		out.Sandbox.GuestWorkDir = override.Sandbox.GuestWorkDir
	}
	if override.Sandbox.InstallRuntime {
		out.Sandbox.InstallRuntime = true
	}
	if override.Sandbox.RuntimeMSBPath != "" {
		out.Sandbox.RuntimeMSBPath = override.Sandbox.RuntimeMSBPath
	}
	if override.Sandbox.RuntimeLibkrunfwPath != "" {
		out.Sandbox.RuntimeLibkrunfwPath = override.Sandbox.RuntimeLibkrunfwPath
	}
	if override.Telemetry.Enabled {
		out.Telemetry.Enabled = true
	}
	if override.Telemetry.Endpoint != "" {
		out.Telemetry.Endpoint = override.Telemetry.Endpoint
	}
	if override.Telemetry.PublicKey != "" {
		out.Telemetry.PublicKey = override.Telemetry.PublicKey
	}
	if override.Telemetry.SecretKey != "" {
		out.Telemetry.SecretKey = override.Telemetry.SecretKey
	}
	if override.Telemetry.ProjectID != "" {
		out.Telemetry.ProjectID = override.Telemetry.ProjectID
	}
	if override.Telemetry.SessionID != "" {
		out.Telemetry.SessionID = override.Telemetry.SessionID
	}
	if override.Telemetry.FlushIntervalMS != 0 {
		out.Telemetry.FlushIntervalMS = override.Telemetry.FlushIntervalMS
	}
	if override.Telemetry.MaxContentChars != 0 {
		out.Telemetry.MaxContentChars = override.Telemetry.MaxContentChars
	}
	if override.Telemetry.ServiceName != "" {
		out.Telemetry.ServiceName = override.Telemetry.ServiceName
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

// ResolveKey 按 api_key > api_key_env 的顺序解析单个模型的 key。
// 若两者都为空，回退到全局 LLMConfig 的 key（兼容「单 key 走多模型」的场景）。
func (m ModelConfig) ResolveKey(global LLMConfig) string {
	if strings.TrimSpace(m.APIKey) != "" {
		return strings.TrimSpace(m.APIKey)
	}
	if env := strings.TrimSpace(m.APIKeyEnv); env != "" {
		if value := strings.TrimSpace(os.Getenv(env)); value != "" {
			return value
		}
	}
	if strings.TrimSpace(global.APIKey) != "" {
		return strings.TrimSpace(global.APIKey)
	}
	if env := strings.TrimSpace(global.APIKeyEnv); env != "" {
		if value := strings.TrimSpace(os.Getenv(env)); value != "" {
			return value
		}
	}
	return ""
}
