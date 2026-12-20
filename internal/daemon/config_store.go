package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/zouyilin0911/agent-harness/internal/insight"
)

// configPatch 是 config.set 的白名单补丁。用指针字段区分「未提供」与「显式零值」，
// 避免 temperature=0 / max_steps=0 这类合法值被误当作未设置而丢弃。
//
// 铁律（protocol-v1 §5.5 D8）：这里绝不含 api_key / base_url / 任何路径 / 策略规则。
// 字段与前端 types.ts 的 ConfigPatch 一一对应，多一个都不行。
type configPatch struct {
	DefaultModel      *string              `json:"default_model,omitempty"`
	Models            *[]insight.ModelView `json:"models,omitempty"`
	DefaultReasoning  *string              `json:"default_reasoning,omitempty"`
	PermissionMode    *string              `json:"permission_mode,omitempty"`
	Temperature       *float64             `json:"temperature,omitempty"`
	WebSearch         *string              `json:"web_search,omitempty"`
	MaxSteps          *int                 `json:"max_steps,omitempty"`
	ContextLimit      *int                 `json:"context_limit,omitempty"`
	CompactAtTokens   *int                 `json:"compact_at_tokens,omitempty"`
	ToolResultChars   *int                 `json:"tool_result_chars,omitempty"`
	MemoryBudgetChars *int                 `json:"memory_budget_chars,omitempty"`
	AutoApprove       *bool                `json:"auto_approve,omitempty"`
	SandboxBackend    *string              `json:"sandbox_backend,omitempty"`
}

var (
	errConfigNoDataDir = errors.New("config.set: no data-dir configured")
	errConfigNoView    = errors.New("config.set: no config view available")
)

// configStore 管理 daemon 侧可写配置：白名单补丁 → 校验 → 原子写盘 → 叠加到内存视图。
// 持久化文件固定为 <data-dir>/config.local.json，权限 0600，不污染 CLI 的 -config 文件。
type configStore struct {
	dataDir string
	mu      sync.Mutex
	view    *insight.ConfigView
}

func newConfigStore(dataDir string, view *insight.ConfigView) *configStore {
	return &configStore{dataDir: dataDir, view: view}
}

// path 返回补丁落盘路径。
func (c *configStore) path() (string, error) {
	if strings.TrimSpace(c.dataDir) == "" {
		return "", errConfigNoDataDir
	}
	return filepath.Join(c.dataDir, "config.local.json"), nil
}

// load 在 daemon 启动时把已持久化的补丁叠加到视图（重启后 config.get 仍返回上次保存值）。
func (c *configStore) load() error {
	if c.view == nil {
		return errConfigNoView
	}
	p, err := c.path()
	if err != nil {
		return err // data-dir 为空是合法场景（默认），不视为错误
	}
	data, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("config.set: read %q: %w", p, err)
	}
	var patch configPatch
	if err := json.Unmarshal(data, &patch); err != nil {
		return fmt.Errorf("config.set: parse %q: %w", p, err)
	}
	// 已落盘的数据此前已校验过；叠加时再校验一次，防止手工改坏文件。
	if err := validatePatch(&patch, c.view); err != nil {
		return fmt.Errorf("config.set: invalid persisted patch %q: %w", p, err)
	}
	applyPatch(c.view, &patch)
	return nil
}

// update 校验并应用一份补丁：先校验整体，通过后才写盘 + 改内存（不做部分写入）。
func (c *configStore) update(patch configPatch) (*insight.ConfigView, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.view == nil {
		return nil, errConfigNoView
	}
	if err := validatePatch(&patch, c.view); err != nil {
		return nil, err
	}
	p, err := c.path()
	if err != nil {
		return nil, err
	}
	// 原子写：临时文件 + rename，避免半写。
	data, err := json.MarshalIndent(patch, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("config.set: marshal patch: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return nil, fmt.Errorf("config.set: mkdir: %w", err)
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return nil, fmt.Errorf("config.set: write temp: %w", err)
	}
	if err := os.Rename(tmp, p); err != nil {
		_ = os.Remove(tmp)
		return nil, fmt.Errorf("config.set: rename: %w", err)
	}
	applyPatch(c.view, &patch)
	return c.view, nil
}

// view 返回当前配置视图的副本（供 config.get 读取，避免并发读指针内容）。
func (c *configStore) snapshot() insight.ConfigView {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.view == nil {
		return insight.ConfigView{}
	}
	v := *c.view
	v.Models = append([]insight.ModelView(nil), c.view.Models...)
	return v
}

// validatePatch 整体校验补丁，任一不通过则整体拒绝。
func validatePatch(p *configPatch, base *insight.ConfigView) error {
	// 数值范围：负数与明显越界一律拒绝。
	if p.Temperature != nil && (*p.Temperature < 0 || *p.Temperature > 2) {
		return fmt.Errorf("temperature out of range [0,2]: %v", *p.Temperature)
	}
	intFields := map[string]*int{
		"max_steps": p.MaxSteps, "context_limit": p.ContextLimit,
		"compact_at_tokens": p.CompactAtTokens, "tool_result_chars": p.ToolResultChars,
		"memory_budget_chars": p.MemoryBudgetChars,
	}
	for name, v := range intFields {
		if v != nil && *v < 0 {
			return fmt.Errorf("%s must be >= 0", name)
		}
	}

	// sandbox_backend 只能从可用列表里选，不可用时拒绝，不静默降级。
	if p.SandboxBackend != nil {
		allowed := base.SandboxAvailable
		if len(allowed) == 0 {
			allowed = []string{"local"}
		}
		if !containsString(allowed, *p.SandboxBackend) {
			return fmt.Errorf("sandbox_backend %q not available (allowed: %v)", *p.SandboxBackend, allowed)
		}
	}

	// permission_mode / web_search / default_reasoning 白名单值。
	if p.PermissionMode != nil && !containsString([]string{"read-only", "default", "auto", "full"}, *p.PermissionMode) {
		return fmt.Errorf("invalid permission_mode: %q", *p.PermissionMode)
	}
	if p.WebSearch != nil && !containsString([]string{"deepseek", "off"}, *p.WebSearch) {
		return fmt.Errorf("invalid web_search: %q", *p.WebSearch)
	}
	reasoningLevels := []string{"minimal", "low", "medium", "high"}
	if p.DefaultReasoning != nil && !containsString(reasoningLevels, *p.DefaultReasoning) {
		return fmt.Errorf("invalid default_reasoning: %q", *p.DefaultReasoning)
	}

	// models 规则：≥1、id 唯一、reasoning 非空、default_reasoning 属该模型档位、
	// default_model 必须存在于 models。校验在「合并后的最终视图」上做。
	if p.Models != nil {
		models := *p.Models
		if len(models) == 0 {
			return errors.New("models must contain at least one entry")
		}
		seen := map[string]bool{}
		for _, m := range models {
			id := strings.TrimSpace(m.ID)
			if id == "" {
				return errors.New("model id must not be empty")
			}
			if seen[id] {
				return fmt.Errorf("duplicate model id: %q", id)
			}
			seen[id] = true
			if len(m.Reasoning) == 0 {
				return fmt.Errorf("model %q: reasoning must not be empty", id)
			}
			if m.DefaultReasoning != "" && !containsString(m.Reasoning, m.DefaultReasoning) {
				return fmt.Errorf("model %q: default_reasoning %q not in reasoning", id, m.DefaultReasoning)
			}
		}
		// 合并后的 default_model 必存在于 models。
		finalDefault := base.DefaultModel
		if p.DefaultModel != nil {
			finalDefault = *p.DefaultModel
		}
		if !seen[finalDefault] {
			return fmt.Errorf("default_model %q not found in models", finalDefault)
		}
		// 合并后的 default_reasoning 必须是某个模型的合法档位（宽松：至少有一个模型支持）。
		if p.DefaultReasoning != nil {
			ok := false
			for _, m := range models {
				if containsString(m.Reasoning, *p.DefaultReasoning) {
					ok = true
					break
				}
			}
			if !ok {
				return fmt.Errorf("default_reasoning %q not supported by any model", *p.DefaultReasoning)
			}
		}
	} else if p.DefaultModel != nil {
		// 未提供 models 时，default_model 必须在现有视图里。
		found := false
		for _, m := range base.Models {
			if m.ID == *p.DefaultModel {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("default_model %q not found in current models", *p.DefaultModel)
		}
	}
	return nil
}

// applyPatch 把已校验的补丁应用到视图（仅覆盖显式提供的字段）。
func applyPatch(v *insight.ConfigView, p *configPatch) {
	if p.DefaultModel != nil {
		v.DefaultModel = *p.DefaultModel
	}
	if p.Models != nil {
		v.Models = append([]insight.ModelView(nil), (*p.Models)...)
	}
	if p.DefaultReasoning != nil {
		v.DefaultReasoning = *p.DefaultReasoning
	}
	if p.PermissionMode != nil {
		v.PermissionMode = *p.PermissionMode
	}
	if p.Temperature != nil {
		v.Temperature = *p.Temperature
	}
	if p.WebSearch != nil {
		v.WebSearch = *p.WebSearch
	}
	if p.MaxSteps != nil {
		v.MaxSteps = *p.MaxSteps
	}
	if p.ContextLimit != nil {
		v.ContextLimit = *p.ContextLimit
	}
	if p.CompactAtTokens != nil {
		v.CompactAtTokens = *p.CompactAtTokens
	}
	if p.ToolResultChars != nil {
		v.ToolResultChars = *p.ToolResultChars
	}
	if p.MemoryBudgetChars != nil {
		v.MemoryBudgetChars = *p.MemoryBudgetChars
	}
	if p.AutoApprove != nil {
		v.AutoApprove = *p.AutoApprove
	}
	if p.SandboxBackend != nil {
		v.SandboxBackend = *p.SandboxBackend
	}
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
