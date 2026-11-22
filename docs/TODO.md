# TODO / 待办清单

> 最后更新 2026-11-22。P0 是"阻塞使用"或"高价值"，P1 是 A 档剩余项，P2 是代码审查 backlog。
> 状态：`[ ]` 未开始 · `[~]` 进行中 · `[x]` 完成。

## P0（本次新增，来自实际使用反馈）

### [ ] 1. 记忆压缩（token 超限）
- **现象**：交互多轮后 `token budget exceeded: used 532785, limit 500000`。
- **根因**：交互会话 memory 只增不减，没有压缩；`max_tokens` 只是硬上限。
- **方案**（B 档记忆那项）：① 窗口压缩（丢最老的非 system 消息，插 `[earlier truncated]` 标记）；② LLM 摘要压缩（把前半段历史摘要成一条）；③ 分层记忆（短期=当前上下文 / 会话=events+messages / 长期=MD 文件）。
- **触发**：每步算 `estimated_tokens`，达阈值（如 80%）就压缩，而不是等超了才报错。
- **注**：不要靠"继续放大 max_tokens"——那只推迟问题，压缩才是正解。

### [ ] 2. 终端彩色输出（交互模式）
- 交互 REPL 里用 ANSI 颜色区分：**输出**（普通）/ **工具调用**（如青色）/ **错误**（红色）/ **思考 reasoning**（如灰色，需流式或 reasoning 字段）。
- 中断（Ctrl+C）时也要把已产生的输出完整打印，不能只退出一行。
- 实现建议：加一层 `termio`（先手写 ANSI，不引第三方），`-verbose` 的事件流同时做颜色化；无 TTY 时自动降级为纯文本（`os.Stdout` 判 `isatty`）。

### [ ] 3. 记忆按类型分文件
- 现在 memory 只有一个 `messages.jsonl`。要拆成：
  - **用户记忆**：`memory/user/`（跨项目事实，MD，一个事实一个文件）
  - **工作记忆**：`memory/project/`（本仓库约定/架构决策）
  - **会话记忆**：`var/runs/<runID>/messages.jsonl`（本次会话）
  - **长期索引**：`var/index/`（FTS5/向量，派生、可重建）
- 对应架构文档 §8 与 `docs/research/05-memory.md` 的设计，落地即可。

### [ ] 4. harness 内部状态一律写 data-dir，绝不写 workdir
- 现在 events/messages/logs 已在 `var/`（data-dir）下，方向对；但要**审计**：learned tool 的 `create_tool`、`word_count` 示例、以及任何临时文件，有没有落到 workdir。
- 目标：workdir 里只应有"agent 本次任务真正要改的东西"，agent 自己的记忆/日志/轨迹一个都不许进。

### [ ] 5. 交互模式退出前确认
- 敲 `/exit` / `/quit` 时提示 `exit? [y/N]`，输入 `y` 才退出；直接回车 / 其它输入继续会话。
- `Ctrl+C` 第一次只中断当前 turn（不退出），第二次才提示退出。

---

## P1（本次新增：能力与安全）

### [ ] 6. web_fetch 内置工具
- **结论：集成到终端（builtin tool），不用 skill**。理由：fetch 是低频、无状态、通用能力，且需要 SSRF 防护（解析目标 IP、拒绝内网/环回/链路本地），这部分必须由 Go 代码控制，放 skill（脚本）里反而管不住。
- 实现：`net/http` 直接发（不经 shell），超时 15s，响应体截断 512KB，`Content-Type` 白名单（HTML/文本/JSON），`GET` only，禁重定向到内网。

### [ ] 7. web_search 用 skill 实现
- **结论：用 skill，不集成到终端**。理由：搜索后端各家不一（Serper/Bing/SearXNG/自建），skill 的 `SKILL.md + 脚本` 天然可插拔、可人审，换引擎只换文件不动内核；这也正好验证自学习工具的 skill 通道。
- 首个 skill 建议包一个本地可自部署的 SearXNG（`http://127.0.0.1:8080/search?q=...&format=json`），零 API key。

### [ ] 8. 权限系统（危险操作需权限 + 人工确认）
- 把"能力"与"权限"分开：`delete/rm`、覆盖写、网络出站等操作带**权限标签**；默认只读工具直接放行，危险工具走 `ask_user`（人工确认）。
- 对应架构 §L5 policy（allow/deny/ask）+ §6.4 人审（Waiting/resume）；当前只有沙箱命令白名单，没有"删除/写"这类**语义级**权限。
- 落地：`tools.Tool` 加 `Annotations()`（readOnly/destructive），policy 层据此拦截并弹确认；交互模式里就是终端一行 `confirm? [y/N]`。

### [ ] 9. 凭据处理：脚本不要 source 整个 profile（安全）
- **根因**：`init-config.sh` / `env-check.sh` / `llm-smoke.sh` / `run-task.sh` 里都写了 `source ~/.zsh_profile`，它会**重新执行** profile 里的 `export HUGGINGFACE_TOKEN=...` 和 `export TOKEN_HUB_APIKEY=...`，于是这两个明文凭据被导入了 shell 环境，进而被安全扫描标记进会话记录。
- **正解**：harness 二进制其实已经用 `config.ParseEnvFile` **只解析不执行**（正确）；要改的是这些辅助脚本——别 `source`，改用只读单个 key 的方式（或直接交给 harness 的 dotenv 解析）。
- **额外建议**：把密钥从 `~/.zsh_profile` 挪到 `~/.config/ai-agent/env`（权限 600），profile 里不再放明文；两个 token 建议轮换。

### [ ] 10. 调用日志：tool 调用与 llm 调用单独记录
- 现在 tool/llm 调用只以事件形式进 `events.jsonl`（机器事实），没有一份**人读的调用日志**。
- 目标：单独 `var/logs/calls.log`（或 `calls.jsonl`），每次记录一行/一条：`llm.request/response`（模型名、消息数、token、耗时）与 `tool.call/result`（工具名、参数、是否截断、退出码）。
- 与 #2 联动：交互模式下用彩色在终端实时展示这两类调用（工具=青色、LLM=蓝）。

---

## P1（A 档剩余）

- [ ] 沙箱真隔离：microsandbox（Go SDK，microVM，无 daemon）
- [ ] Langfuse 自托管部署（镜像通道已卡，需先解决 registry）+ OTLP 接入
- [ ] 断点恢复：事件回放 + 幂等重放（事件溯源已有，缺 checkpoint）
- [ ] 评测集：replay 驱动的回归集（改 prompt/循环可量化对比）

---

## P2（代码审查 backlog，见 code-review-*.md）

- [ ] sched/super 的 `emit` 事件写失败上抛（对齐 loop 的 H2 修法）
- [ ] orchestrator 对"绕过 parsePlan 的自定义 planner"也提前校验 blocked_by
- [ ] JoinAny 的 winner-only `in` 单独测试
- [ ] `board.Predecessors` 已加（已修）；剩余 low：`positiveInt` 上界、`summarize` 转义、`sub` 零值 footgun
