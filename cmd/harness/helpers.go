package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/zouyilin0911/agent-harness/internal/config"
	"github.com/zouyilin0911/agent-harness/internal/llm"
	"github.com/zouyilin0911/agent-harness/internal/loop"
	"github.com/zouyilin0911/agent-harness/internal/schema"
	"github.com/zouyilin0911/agent-harness/internal/termio"
	"github.com/zouyilin0911/agent-harness/internal/tools"
)

func newRunID() string {
	now := time.Now().UTC()
	return fmt.Sprintf("%s-%06d", now.Format("20060102-150405"), now.UnixNano()%1000000)
}

// resolveMemoryDir 校验记忆根目录：不得落在 data-dir 或内部代码目录里。
// 记忆是"真源"，运行时数据是"派生"，两者物理隔离，避免互相覆盖。
func resolveMemoryDir(raw, dataDir string) (string, error) {
	abs, err := filepath.Abs(raw)
	if err != nil {
		return "", fmt.Errorf("resolve path failed: %w", err)
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("get working directory failed: %w", err)
	}
	for _, name := range []string{"internal"} {
		forbidden := filepath.Join(cwd, name)
		if abs == forbidden || strings.HasPrefix(abs, forbidden+string(os.PathSeparator)) {
			return "", fmt.Errorf("memory-dir must not be inside %s/", name)
		}
	}
	if abs == dataDir || strings.HasPrefix(abs, dataDir+string(os.PathSeparator)) {
		return "", errors.New("memory-dir must not be inside data-dir (truth source vs derived data)")
	}
	if dataDir == abs || strings.HasPrefix(dataDir, abs+string(os.PathSeparator)) {
		return "", errors.New("data-dir must not be inside memory-dir (truth source vs derived data)")
	}
	return abs, nil
}

func resolveDataDir(raw string) (string, error) {
	abs, err := filepath.Abs(raw)
	if err != nil {
		return "", fmt.Errorf("resolve path failed: %w", err)
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("get working directory failed: %w", err)
	}
	for _, name := range []string{"internal", "memory"} {
		forbidden := filepath.Join(cwd, name)
		if abs == forbidden || strings.HasPrefix(abs, forbidden+string(os.PathSeparator)) {
			return "", fmt.Errorf("data-dir must not be inside %s/", name)
		}
	}
	return abs, nil
}

func buildProvider(fake bool, cfg config.Config, apiKey string) (llm.Provider, string, error) {
	if fake {
		return llm.NewDefaultFakeProvider(), "fake", nil
	}
	timeout := time.Duration(cfg.LLM.TimeoutSeconds) * time.Second

	// 多模型模式：llm.models 非空时构建 ModelRouter，按 priority 故障转移。
	if len(cfg.LLM.Models) > 0 {
		candidates := make([]llm.RoutedCandidate, 0, len(cfg.LLM.Models))
		primaryName := ""
		for _, m := range cfg.LLM.Models {
			if strings.TrimSpace(m.Model) == "" {
				continue
			}
			key := m.ResolveKey(cfg.LLM)
			p := llm.NewOpenAI(m.BaseURL, key, m.Model)
			// 重试收口到路由层：候选后端不在内部退避重试，故障直接切下一优先级，
			// 避免「单模型重试次数 × 候选数」把故障请求数放大。
			p.MaxRetries = 0
			if timeout > 0 {
				p.Timeout = timeout
				p.Client.Timeout = timeout
			}
			if primaryName == "" {
				primaryName = m.Model
			}
			candidates = append(candidates, llm.RoutedCandidate{
				Name:         m.Name,
				Model:        m.Model,
				Priority:     m.Priority,
				PriceRatio:   m.PriceRatio,
				ContextLimit: m.ContextLimit,
				Provider:     p,
			})
		}
		if len(candidates) == 0 {
			return nil, "", fmt.Errorf("llm: no valid models in llm.models")
		}
		router := llm.NewModelRouter(candidates, 0)
		return router, primaryName, nil
	}

	// 单模型模式（向后兼容）。
	if strings.TrimSpace(cfg.LLM.Model) == "" {
		return nil, "", fmt.Errorf("llm: model must not be empty")
	}
	provider := llm.NewOpenAI(cfg.LLM.BaseURL, apiKey, cfg.LLM.Model)
	if timeout > 0 {
		provider.Timeout = timeout
		provider.Client.Timeout = timeout
	}
	return provider, provider.Model, nil
}

// resolveServerTools 把配置里的 web_search 模式翻译成 provider 需要的服务端工具声明。
//
// 只有走服务端工具（模型自己决定搜不搜）时 DeepSeek 才免收工具调用费；
// 直连 /v1/tools/search 仍按次计费，所以这里默认用 deepseek 模式。
func resolveServerTools(mode string, fake bool) ([]llm.ServerTool, error) {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "", "deepseek", "server", "on", "true":
		if fake {
			return nil, nil
		}
		return llm.DeepSeekWebSearch(), nil
	case "off", "none", "disabled", "false":
		return nil, nil
	default:
		return nil, fmt.Errorf("unknown web-search mode %q: use deepseek or off", mode)
	}
}

// resetTurnTools 在每轮对话开始前重置"本轮状态"（write/exec 的关联状态）。
// 删除拒绝名单不在这里重置——它是会话级的，不随聊天轮次清除。
func resetTurnTools(list []tools.Tool) {
	for _, tool := range list {
		if r, ok := tool.(tools.Resettable); ok {
			r.Reset()
		}
	}
}

// grantDeletions 把用户输入交给删除工具：只有用户明确再次提到某个被拒路径时
// 才解除该路径的拒绝，普通闲聊不会让 agent 又拿到删除许可。
func grantDeletions(list []tools.Tool, input string) {
	for _, tool := range list {
		if g, ok := tool.(interface{ GrantDeletions(string) }); ok {
			g.GrantDeletions(input)
		}
	}
}

func printSummary(runID, model, dataDir, eventsPath, messagesPath string, result *loop.Result) {
	fmt.Printf("run id: %s\n", runID)
	fmt.Printf("model: %s\n", model)
	if result != nil {
		fmt.Printf("steps: %d\n", result.Steps)
		fmt.Printf("tool calls: %s\n", strings.Join(result.ToolCalls, ", "))
		fmt.Printf("tokens: prompt=%d completion=%d total=%d\n", result.Usage.PromptTokens, result.Usage.CompletionTokens, result.Usage.TotalTokens)
		// 命中率是唯一能直接反映"省了多少输入成本"的指标，放在汇总里一眼能看到。
		fmt.Printf("cache: hit=%d miss=%d rate=%.1f%%\n",
			result.Usage.CachedTokens, result.Usage.UncachedPromptTokens(), result.Usage.CacheHitRate()*100)
		fmt.Printf("context: %d/%d tokens (%.1f%%)\n", result.ContextTokens, result.ContextLimit, result.ContextPercent())
		if result.Output != "" {
			fmt.Printf("summary: %s\n", result.Output)
		}
	}
	fmt.Printf("events: %s\n", eventsPath)
	fmt.Printf("messages: %s\n", messagesPath)
	fmt.Printf("calls: %s\n", filepath.Join(dataDir, "logs", "calls.jsonl"))
	fmt.Printf("logs: %s\n", filepath.Join(dataDir, "logs", "app.log"))
}

// verboseSink 把事件摘要打印到 stderr，便于调试每一步。
type verboseSink struct {
	mu sync.Mutex
}

func (s *verboseSink) Emit(ev schema.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	data := strings.ReplaceAll(string(ev.Data), "\n", " ")
	if len(data) > 240 {
		data = data[:240] + "..."
	}
	kind := string(ev.Kind)
	coloredKind := kind
	switch {
	case ev.Kind == schema.KindRunError || ev.Kind == schema.KindTaskFailed:
		coloredKind = termio.Error(kind)
		coloredKind = termio.Bold(coloredKind)
	case ev.Kind == schema.KindToolCall || ev.Kind == schema.KindToolResult:
		coloredKind = termio.Tool(kind)
	case ev.Kind == schema.KindLLMRequest || ev.Kind == schema.KindLLMResponse:
		coloredKind = termio.LLM(kind)
	case ev.Kind == schema.KindMemoryCompacted:
		coloredKind = termio.Warn(kind)
	case ev.Kind == schema.KindRunFinished || ev.Kind == schema.KindTaskFinished:
		coloredKind = termio.Success(kind)
	default:
		coloredKind = termio.Dim(kind)
	}
	fmt.Fprintf(os.Stderr, "event seq=%d kind=%s data=%s\n", ev.Seq, coloredKind, termio.Dim(data))
	return nil
}

func (*verboseSink) Close() error { return nil }

// envFileCandidates 返回 API key 的 dotenv 候选：
// 显式 -env-file 优先，其次 ~/.config/ai-agent/env、~/.zsh_profile、~/.profile。
// 这样在新开的 WSL 窗口里直接跑（非登录 shell）也能拿到 key。
func envFileCandidates(explicit string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		if p == "" || seen[p] {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	add(explicit)
	for _, p := range config.DefaultEnvFiles() {
		add(p)
	}
	return out
}

// envNotice 生成会话级环境信息。主 agent 与子 agent 共用一份，
// 保证它只出现在首条 user 消息里，不污染跨会话共享的 SystemPrompt。
func envNotice(workDir string) string {
	return fmt.Sprintf("<environment>\ncwd: %s\nplatform: %s\ndate: %s\n</environment>",
		workDir, runtime.GOOS, time.Now().Format("2006-01-02"))
}
