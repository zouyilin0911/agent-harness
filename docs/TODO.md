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
