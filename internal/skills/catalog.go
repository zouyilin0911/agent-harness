package skills

import (
	"fmt"
	"sort"
	"strings"
)

// Catalog 是已加载技能（validated / trusted）的只读索引：
// 一处给 system prompt 列举，一处给 read_skill 按名字定位技能目录。
//
// draft / deprecated 不会进入 Catalog——它们在模型眼里就不存在。
type Catalog struct {
	byName map[string]*Skill
	order  []string
}

// NewCatalog 从已加载技能构建索引；同名只保留第一个（与 LoadRoots 的优先级一致）。
func NewCatalog(list []*Skill) *Catalog {
	catalog := &Catalog{byName: make(map[string]*Skill, len(list))}
	for _, skill := range list {
		if skill == nil {
			continue
		}
		name := skill.Name()
		if _, ok := catalog.byName[name]; ok {
			continue
		}
		catalog.byName[name] = skill
		catalog.order = append(catalog.order, name)
	}
	sort.Strings(catalog.order)
	return catalog
}

// Len 返回可用技能数量。
func (c *Catalog) Len() int {
	if c == nil {
		return 0
	}
	return len(c.order)
}

// Names 返回排好序的技能名。
func (c *Catalog) Names() []string {
	if c == nil {
		return nil
	}
	return append([]string(nil), c.order...)
}

// Lookup 按名字取技能。
func (c *Catalog) Lookup(name string) (*Skill, bool) {
	if c == nil {
		return nil, false
	}
	skill, ok := c.byName[name]
	return skill, ok
}

// PromptSection 生成 system prompt 里的技能索引；没有技能时返回空串。
//
// 只列名字和一句话描述，完整用法放 SKILL.md：既省 token，也让模型按需读取
// （工具参数 schema 已经在 tools 列表里，不需要重复）。
func (c *Catalog) PromptSection() string {
	if c.Len() == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("## installed skills\n")
	b.WriteString("these skills are already installed. do not reimplement them; call read_skill with {\"name\":\"<skill>\"} to read the skill's SKILL.md before using it.\n")
	for _, name := range c.order {
		skill := c.byName[name]
		desc := strings.TrimSpace(skill.Description())
		if desc == "" {
			desc = "(no description)"
		}
		fmt.Fprintf(&b, "- %s (v%d, %s): %s\n", name, skill.Manifest.Version, skill.Manifest.Status, desc)
	}
	return strings.TrimRight(b.String(), "\n")
}
