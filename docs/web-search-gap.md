# Web Search 能力差分：当前实现 vs 通用助手基线

> 日期：2026-12-22 · 范围：`cmd/harness` / `cmd/harnessd` / `internal/llm` / Web 前端
> 参照：OpenClaw `tools.web`（`web_search` / `web_fetch` / `x_search`，多 provider + 自动检测 + 15 分钟缓存 + 引用 + SSRF 策略）

## 1. 现有能力盘点（代码事实）

已落地（CLI 侧）：

- `llm.DeepSeekWebSearch()`：`deepseek_web_search` + `deepseek_read_url` 两种服务端工具声明。
- `llm.Request.ServerTools` → `encodeRequestWithStream` 序列化为 `tools:[{"type":"deepseek_web_search","name":...}]`。
- 同步/流式两条路径都带服务端工具；网关 400 拒绝时同步路径自动去掉工具重试一次，并永久置位 `serverToolsOff`（流式沿用该标志）。
- 响应解析保留 `server_tool_calls` / `annotations` / `reasoning_content` 原始字段，多轮原样回传（否则之前读过的网页不再进上下文）。
- `usage.server_tool_use`（tool_search / tool_fetch / tool_image_search）计入用量与 `calls.jsonl`。
- system prompt 明确工具名且"免费可调用"，避免模型误判无联网、转而写临时 Go 程序抓网页。
- 配置：`llm.web_search = "deepseek" | "off"`，CLI `-web-search`；子 agent 继承 `ServerTools`。
- 单测：`TestOpenAIEncodesServerTools`、`TestOpenAIFallsBackWhenServerToolsRejected` 等。

设计取舍（当初的理由）：DeepSeek 自 2026-11-18 起模型触发的服务端搜索/抓取**不收工具费**，只按 token 计费；直连 `/v1/tools/search` 按次收费，所以选了 provider 级服务端工具而不是 skill。

## 2. 差距清单

### P0（影响正确性 / 实际不可用）

1. **`harnessd` 完全没有 web search**。`internal/engine/assembly.go` 明确不接 server tools，system prompt 写死 "No web search or URL fetch tool"。所以 Web 页面里跟 daemon 对话时**没有联网能力**，CLI 有、Web 没有。
2. **`config.set` 改 `web_search` 不生效**。`configStore` 只更新脱敏视图和 `data-dir/config.local.json`，provider 与 prompt 在 daemon 启动时构造完就不再改；设置页改了值，当前会话/进程实际行为不变。
3. **流式路径丢失服务端工具上下文**：`internal/llm/openai_stream.go` 的 `streamDelta` 只解析 `content` / `reasoning_content` / `tool_calls`，`streamAccumulator.response()` 构造 `schema.Message` 时没有带 `ServerToolCalls` / `Annotations`。当前 Web 对话默认走流式，多轮时之前读过的网页正文和引用会丢——这正好绕过了同步路径里"原样回传"的保护。
4. **没有显式 `web_search` / `web_fetch` 工具**：完全依赖模型自己触发服务端工具，调用方不能强制搜一次、不能指定 query/条数；网关不支持服务端工具时（400 降级后）就彻底没有联网，没有第二条路。
5. **没有结果缓存**：OpenClaw 默认按 query 缓存 15 分钟；这里每次搜索都重新烧 token（工具本身免费，但 token 计费）。
6. **搜索结果/引用不可见**：`annotations` 只是原样回传，没有解析成 citations，前端 item 没有来源链接，审计页也看不到"这次搜了什么"。

### P1（通用能力补齐）

7. **单一 provider**：只有 DeepSeek；没有 Brave / DuckDuckGo（免 key）/ SearXNG（自托管）/ Tavily / Perplexity / Exa / Gemini 等，也没有按凭据自动检测与回退。
8. **没有搜索参数**：`count` / `country` / `language` / `freshness` / `date_after` / `domain_filter` 等一律不可配，模型只能自己决定 query。
9. **没有工具级策略**：服务端工具绕过 `tools` 注册表的授权链，没有 `group:web` 白名单、域名 allow/deny、每次调用审计（只有 usage 计数）。
10. **没有本地 `web_fetch` + SSRF 防护**：当初为省事只走服务端工具，但作为兜底至少应该有一个 `net/http` + IP 校验（禁内网/环回/链路本地/元数据地址）+ 15s 超时 + 512KB 截断的轻量实现。
11. **`signature` 未外置**：`docs/TODO.md` P1 #15 已登记——服务端联网工具返回的 `server_tool_calls` 内含整页正文，最多 10 条消息带正文，窗口容易被撑满；压缩时前缀稳定性受影响。
12. **无搜索诊断命令**：没有 `harness -web-test "query"` / `-web-providers` 之类的连通性与结果验证入口（OpenClaw 有 `openclaw configure --section web` 和 Test search）。
13. **流式 400 多一次失败请求**：流式请求遇 400 直接报错，依赖 loop 回退到同步 `Chat` 才置位 `serverToolsOff` 并重试；可以在流式路径直接识别 400 并重试。

### P2（进阶）

14. **无 `x_search`**（X/Twitter 搜索）。
15. **无 Browser 自动化**：JS 重、需要登录的页面搜索/抓取覆盖不了；OpenClaw 的建议是这类场景转 Web Browser。
16. **无多源聚合与引用代理**：Anthropic 的多 agent research 模式（lead + 3–5 个 subagent 并行搜索 + CitationAgent）在 `docs/research/04b-agent-orchestration.md` 里有调研，但没落地；这里只做单 provider 单轮。
17. **无搜索质量评测**：没有 query 集、命中率/引用准确率的可复现测试。

## 3. 建议落地设计（按优先级）

### A. 先修正确性与一致性

- `openai_stream.go`：`streamDelta` 增 `ServerToolCalls` / `Annotations` 原始字段，累积到 `streamAccumulator`，在 `response()` 里写入 `schema.Message`；补单测（SSE chunk 带 `server_tool_calls` → 完整 Response 保留）。
- `internal/engine/assembly.go` + `cmd/harnessd/main.go`：把 `llm.DeepSeekWebSearch()` 按配置注入 `RealRunner` / loop，并把 `networkGuidance(serverTools)` 写进 daemon system prompt，让 Web 对话与 CLI 同口径。
- `config.set`：web_search 改动后要真正作用于运行态—— provider 层增 `SetServerTools` 或在每次 `Chat` 前由 engine 从当前配置视图构造 `ServerTools`；仅改 `config.get` 视图不算生效。

### B. 再补"可控性"

- 引入显式工具 `web_search` / `web_fetch`（放 `internal/tools/`，走现有 Registry + 授权链）：
  - 默认仍优先 provider 服务端工具（免费路径）；显式工具作为网关不支持时的兜底，接可配置的低成本 provider（DuckDuckGo 免 key 或自托管 SearXNG）。
  - 参数：`query` / `count` / `country` / `language` / `freshness` / `domain_filter`；`fetch` 参数：`url` + SSRF 校验 + 超时 + 截断。
- 结果缓存：`data-dir/web/cache/<sha256(provider+query+filters)>.json`，TTL 默认 15 分钟，可配；缓存命中写 `calls.jsonl`。
- 引用透出：`annotations` 解析为 `Citations`（url + title），`schema.Message` 增字段，loop emit `item/cited` 或写进 item payload，前端在回答下渲染来源链接，审计页加搜索查询与结果数。

### C. 最后补 provider 生态

- `internal/web` 定义 `SearchProvider` 接口（`Search` / `Fetch` / `Name`），provider 按凭据自动检测，支持显式 pin；失败按序回退。
- 先做两个：DuckDuckGo（免 key，验证链路）+ SearXNG（自托管，可内网）；再按需求加 Brave / Tavily / Perplexity。
- `signature` 外置：与 `internal/blob` 打通，请求构造时按 blob_id 还原原始 `server_tool_calls`（注意必须在发请求前还原，不能只改展示）。
- 评测：固化 10–20 条 query 的录制回放，比较结果数/引用/token；与 `cases/` 的 eval 框架合并。

## 4. 验收口径

- Web 对话里问"今天 X 的最新情况"能真正搜索并给出带来源的回答；把 `web_search` 设成 `off` 后立即停止，不需要重启 daemon。
- 流式模式下连续两轮搜索，第二轮上下文里仍有第一轮读过的网页（`server_tool_calls` 完整回传）。
- 网关不支持服务端工具时，显式工具兜底能完成一次搜索；任意 URL 抓取都过 SSRF 校验。
- `calls.jsonl` 能看到每次搜索的 query、provider、结果数、是否命中缓存、引用列表。
