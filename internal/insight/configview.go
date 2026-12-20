package insight

import (
	"runtime"
	"strings"

	"github.com/zouyilin0911/agent-harness/internal/config"
)

// ModelView 是脱敏后的模型条目。provider 从 base_url 粗略推断，仅供参考。
type ModelView struct {
	ID               string   `json:"id"`
	Label            string   `json:"label"`
	Provider         string   `json:"provider,omitempty"`
	ContextLimit     int      `json:"context_limit,omitempty"`
	Priority         int      `json:"priority,omitempty"`
	PriceRatio       float64  `json:"price_ratio,omitempty"`
	Reasoning        []string `json:"reasoning,omitempty"`
	DefaultReasoning string   `json:"default_reasoning,omitempty"`
}

// Credentials 是凭据脱敏视图：明文永不进入。协议 D8 铁律。
type Credentials struct {
	Configured bool   `json:"configured"`
	KeySource  string `json:"key_source"`
	MaskedTail string `json:"masked_tail,omitempty"`
}

// ConfigView 对齐协议 config.get 的脱敏视图（protocol-v1 §5.5）。
// api_key / base_url / 路径 / 策略规则永不出现；这些字段都是 daemon 会话态，
// 由 config.set 在 data-dir/config.local.json 里独立持久化，不污染 CLI 配置。
type ConfigView struct {
	DefaultModel      string      `json:"default_model"`
	Models            []ModelView `json:"models"`
	DefaultReasoning  string      `json:"default_reasoning,omitempty"`
	PermissionMode    string      `json:"permission_mode,omitempty"`
	Temperature       float64     `json:"temperature"`
	WebSearch         string      `json:"web_search"`
	MaxSteps          int         `json:"max_steps"`
	ContextLimit      int         `json:"context_limit"`
	CompactAtTokens   int         `json:"compact_at_tokens"`
	ToolResultChars   int         `json:"tool_result_chars"`
	MemoryBudgetChars int         `json:"memory_budget_chars"`
	SandboxBackend    string      `json:"sandbox_backend"`
	SandboxAvailable  []string    `json:"sandbox_available,omitempty"`
	AutoApprove       bool        `json:"auto_approve,omitempty"`
	DataDir           string      `json:"data_dir"`
	Credentials       Credentials `json:"credentials"`
}

// ConfigSnapshot 生成脱敏配置视图。api_key 只用于判定是否配置与取尾号，
// 不写入任何返回字段。
func ConfigSnapshot(cfg config.Config) ConfigView {
	v := ConfigView{
		DefaultModel:      cfg.LLM.Model,
		Models:            []ModelView{},
		DefaultReasoning:  "medium",
		PermissionMode:    "default",
		Temperature:       cfg.LLM.Temperature,
		WebSearch:         cfg.LLM.WebSearch,
		MaxSteps:          cfg.Harness.MaxSteps,
		ContextLimit:      cfg.Harness.ContextLimit,
		CompactAtTokens:   cfg.Harness.CompactAtTokens,
		ToolResultChars:   cfg.Harness.ToolResultChars,
		MemoryBudgetChars: cfg.Harness.MemoryBudgetChars,
		SandboxBackend:    cfg.Sandbox.Backend,
		SandboxAvailable:  availableSandboxBackends(),
		AutoApprove:       false,
		DataDir:           cfg.Harness.DataDir,
	}
	for _, m := range cfg.LLM.Models {
		id := m.Model
		if id == "" {
			id = m.Name
		}
		label := m.Name
		if label == "" {
			label = id
		}
		v.Models = append(v.Models, ModelView{
			ID:               id,
			Label:            label,
			Provider:         inferProvider(m.BaseURL),
			ContextLimit:     m.ContextLimit,
			Priority:         m.Priority,
			PriceRatio:       m.PriceRatio,
			Reasoning:        defaultReasoningLevels(),
			DefaultReasoning: "medium",
		})
	}
	// 单模型配置（无 models 数组）时补一个视图条目，否则前端模型下拉为空。
	if len(v.Models) == 0 && cfg.LLM.Model != "" {
		v.Models = append(v.Models, ModelView{
			ID:               cfg.LLM.Model,
			Label:            cfg.LLM.Model,
			Provider:         inferProvider(cfg.LLM.BaseURL),
			ContextLimit:     cfg.Harness.ContextLimit,
			Reasoning:        defaultReasoningLevels(),
			DefaultReasoning: "medium",
		})
	}

	// 凭据检测口径与 provider 构建一致：先看进程环境，再兜底 env 文件。
	// 否则 daemon 能读到 env 文件里的 key 正常调用，但视图显示"未配置"误导用户。
	key, source := cfg.ResolveAPIKey()
	if key == "" {
		key, source = cfg.ResolveAPIKeyWithFiles(config.DefaultEnvFiles()...)
	}
	v.Credentials = Credentials{
		Configured: key != "",
		KeySource:  source,
		MaskedTail: maskTail(key),
	}
	return v
}

// defaultReasoningLevels 是前端认可的推理档位全集（与 types.ts 的 ReasoningEffort 对齐）。
func defaultReasoningLevels() []string {
	return []string{"minimal", "low", "medium", "high"}
}

// availableSandboxBackends 按平台给出可选后端。local 永远可用；
// namespaces 仅 Linux（WSL 可用）；microvm 需 -tags microvm + cgo + KVM，
// 这里保守不列入，避免前端选中后 daemon 侧报错。
func availableSandboxBackends() []string {
	backends := []string{"local"}
	if runtime.GOOS == "linux" {
		backends = append(backends, "namespaces")
	}
	return backends
}

// inferProvider 仅按 URL 关键字给出可读来源，不参与任何决策。
func inferProvider(baseURL string) string {
	b := strings.ToLower(baseURL)
	switch {
	case strings.Contains(b, "deepseek"):
		return "deepseek"
	case strings.Contains(b, "openai"):
		return "openai"
	case strings.Contains(b, "anthropic"):
		return "anthropic"
	case strings.Contains(b, "tokenhub"):
		return "tokenhub"
	case b == "":
		return ""
	default:
		return "custom"
	}
}

// maskTail 只保留最后 4 位，前面固定省略号；短 key 全遮蔽。
func maskTail(key string) string {
	k := strings.TrimSpace(key)
	if k == "" {
		return ""
	}
	if len(k) <= 4 {
		return "…"
	}
	return "…" + k[len(k)-4:]
}
