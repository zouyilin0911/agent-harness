package skills

import (
	"context"
	"fmt"

	"github.com/zouyilin0911/agent-harness/internal/logx"
	"github.com/zouyilin0911/agent-harness/internal/sandbox"
	"github.com/zouyilin0911/agent-harness/internal/tools"
)

// Provider 把「已安装技能 + read_skill」包成能力提供方。
//
// 技能是磁盘上的文件（tool.json + 脚本 + SKILL.md），安装/卸载由 CLI 负责；
// 这里只关心本次启动能用的部分：已加载工具 + 供模型按名字读文档的入口。
type Provider struct {
	learned  []*Skill
	catalog  *Catalog
	readTool tools.Tool
}

// NewProvider 按 roots 顺序加载技能并建索引；单个坏技能只跳过，不阻塞启动。
func NewProvider(ctx context.Context, roots []Root, workDir string, runner sandbox.ArgvRunner) (*Provider, error) {
	for _, root := range roots {
		logx.Infof(ctx, "skills root: %s (%s)", root.Dir, root.Label)
	}
	learned, err := LoadRoots(roots, workDir, runner)
	if err != nil {
		return nil, err
	}

	names := make([]string, 0, len(learned))
	for _, skill := range learned {
		names = append(names, skill.Name())
	}
	logx.Infof(ctx, "loaded %d learned tools: %v", len(names), names)

	provider := &Provider{learned: learned, catalog: NewCatalog(learned)}
	if provider.catalog.Len() > 0 {
		provider.readTool = NewReadSkillTool(provider.catalog)
		logx.Infof(ctx, "read_skill enabled: %d skills readable", provider.catalog.Len())
	}
	return provider, nil
}

// Name 实现 capability.Provider。
func (*Provider) Name() string { return "skills" }

// Tools 返回已加载技能与 read_skill（有文档时才注册）。
func (p *Provider) Tools() []tools.Tool {
	out := make([]tools.Tool, 0, len(p.learned)+1)
	for _, skill := range p.learned {
		out = append(out, skill)
	}
	if p.readTool != nil {
		out = append(out, p.readTool)
	}
	return out
}

// PromptSection 返回技能索引；没有技能时为空。
func (p *Provider) PromptSection() string { return p.catalog.PromptSection() }

// Close 无外部资源需要释放（技能是磁盘文件）。
func (*Provider) Close() error { return nil }

// Learned 返回已加载的技能（日志与测试用）。
func (p *Provider) Learned() []*Skill { return p.learned }

// Catalog 返回技能索引（只读）。
func (p *Provider) Catalog() *Catalog { return p.catalog }

// String 便于日志排查：技能数 + 工具名。
func (p *Provider) String() string {
	return fmt.Sprintf("skills(%d learned)", len(p.learned))
}
