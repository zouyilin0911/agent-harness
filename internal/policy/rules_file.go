package policy

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
)

// rulesFile 是 policy.json 的结构：静态策略规则，按顺序先匹配者生效。
//
//	{
//	  "rules": [
//	    {"tool": "delete", "effect": "deny"},
//	    {"category": "network", "effect": "allow"},
//	    {"scope": "workspace", "effect": "ask"}
//	  ]
//	}
type rulesFile struct {
	Rules []ruleJSON `json:"rules"`
}

type ruleJSON struct {
	Tool     string `json:"tool"`
	Category string `json:"category"`
	Scope    string `json:"scope"`
	Effect   string `json:"effect"`
}

// LoadRules 读取 policy.json；文件不存在视为"没有规则"，不是错误。
func LoadRules(path string) ([]Rule, error) {
	if strings.TrimSpace(path) == "" {
		return nil, nil
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("policy: read %q failed: %w", path, err)
	}

	var parsed rulesFile
	if err := json.Unmarshal(data, &parsed); err != nil {
		return nil, fmt.Errorf("policy: parse %q failed: %w", path, err)
	}

	rules := make([]Rule, 0, len(parsed.Rules))
	for i, entry := range parsed.Rules {
		effect := Effect(strings.ToLower(strings.TrimSpace(entry.Effect)))
		switch effect {
		case EffectAllow, EffectDeny, EffectAsk:
		default:
			return nil, fmt.Errorf("policy: rule %d has invalid effect %q (allow|deny|ask)", i+1, entry.Effect)
		}
		rules = append(rules, Rule{
			Tool:     strings.TrimSpace(entry.Tool),
			Category: RiskCategory(strings.TrimSpace(entry.Category)),
			Scope:    strings.TrimSpace(entry.Scope),
			Effect:   effect,
		})
	}
	return rules, nil
}
