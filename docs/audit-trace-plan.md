# 审计调用树（trace）探索方案 v0.1 · 结论待定

> 角色：激进架构师（architect-radical） · 日期：2026-12-21
> 需求：审计不只是工具调用，还要有大模型调用；形状是类似 trace 的调用树；支持按 session（thread_id）筛选、点击展开。

## 一句话判断

**能买不建**——LLM trace 树是成熟轮子，首选开源后端（Langfuse / Phoenix），不是自己画 UI。但本机 Docker 当前不可用（Windows daemon 未启动、WSL 无 docker），Langfuse 历史上还卡过镜像拉取，所以**今天能做的最优动作**是：用 **1 天做端到端 Demo**，把 `calls.jsonl` 投影成 `run → LLM step → tool / approval` 的调用树，接到协议 `audit.tree` 与网页审计页；**同时把 span 属性按 `gen_ai.*` / `session.id` 对齐**，让后端将来切到 Phoenix / Langfuse 不改埋点。代价是**日志追加一个可选字段 + 一个新只读协议方法**，不碰执行链路；收益上限是一次点击看清「哪一步模型调用、烧了多少 token、调了哪个工具、哪个被拒」。

## 现状与 D0 Spike（已完成，2026-12-21）

| 事实 | 证据 |
| --- | --- |
| 现有审计是**平铺时间线**，只投影 `approval.decision / tool.call / run.error` | `internal/insight/audit.go` 的 `toAudit()`；前端 `client/web/src/main.ts:868 renderAudit()` 按 thread 分组的平铺列表 |
| LLM 调用目前只在 `usage.summary` 里变成数字，不进审计 | `insight.UsageSummary` / `usage.summary` 协议方法 |
| 事实源有两份，但都不完整 | `calls.jsonl`（全局、有 `thread_id`、无 `call_id`）；`runs/<run>/events.jsonl`（CLI 才写，有 `call_id` / `parent_agent_id` / `seq`，**daemon 不写**） |
| daemon 的事件只走内存桥 + `calls.jsonl` | `internal/engine/real.go:120-131`：`eventBridge` + `addCallLogSink`，无 events 文件 sink |

**Spike 实测**（`runlog/ai-agent/var/logs/calls.jsonl`，666 行、15 个 run）：

| 指标 | 结果 |
| --- | --- |
| `llm.request` / `llm.response` 按 `(run_id, agent_id, step)` 配对 | 147 / 147 = **100%** |
| `tool.call` / `tool.result` 按 `(run_id, agent_id, step, tool)` 配对 | 186 / 186 = **100%** |
| 一个 step 内有多个工具调用 | **46 / 92 = 50%** |
| 同一 `(run, step, tool)` 重复（按名字配会串位） | **35 组 / 95 条记录** |
| `call_id` / `duration_ms` 字段在 calls.jsonl 中出现次数 | **0 / 0** |
| 样本里的 `thread_id` | 全空（CLI 历史）；daemon 写入的记录有 thread_id |

**Spike 结论**：树建得起来，但**必须给 `calls.jsonl` 补一个 `call_id`**，否则一半以上的工具节点父子关系不可信。不需要新存储、不需要新平台、不需要改 agent 执行逻辑。

## 开源工具对照（能买不建，但今天买不了）

你说得对，trace 有成熟开源工具，而且**本项目早就调研过**：`docs/research/07-logging-observability.md` 与架构 D9 选的是 Langfuse 自托管 + OTLP/HTTP，`deploy/langfuse/docker-compose.yml` 和 `scripts/langfuse-up.sh` 都已落地，但老板评审把它移出关键路径（2026-11-22 实测镜像拉取卡住 + 单人 7×24 运维负债）。2026-12 现状复核：

| 工具 | 本需求命中度 | 自托管成本 | 许可证 | Go 接入 | 判断 |
| --- | --- | --- | --- | --- | --- |
| **Arize Phoenix** | ★★★ 原生 span 树 + `session.id` 会话聚合 + token/成本 | **1 容器**，空载 ~0.47 GiB | ELv2（源码可用，非 OSI；不自托管转售就无影响） | 官方 `openinference-instrumentation` Go 包，`WithSession(ctx, id)` | **开源路线首选**：最轻、Go 一等支持 |
| **Langfuse** | ★★★ 原生 trace 树 + session 视图 + eval/prompt 管理 | 6 容器（Web/Worker/PG/CH/Redis/S3），4C/16GiB 起 | MIT 核心（`ee/` 另授权） | 无官方 Go SDK，走 OTel Go SDK + OTLP/HTTP（不支持 gRPC） | 功能最全但最重；仓库里已有编排文件 |
| **Jaeger v2** | ★★ 瀑布图 + span 详情，无原生 session 视图 | 单二进制 + 存储后端 | Apache-2.0 | 标准 OTel Go SDK | 只要通用 trace UI、 Apache 许可时选它 |
| **SigNoz** | ★★ 有 AI Observability Explorer，session 需按属性过滤自建 | 多容器 + ClickHouse，≥4GB（实践 8GB） | MIT 核心（Collector AGPL） | 标准 OTel Go SDK | 已有 OTel 栈时才值 |
| **Langtrace** | ✗ 停更（2026-09 官网 404），不建议新选 | — | AGPL-3.0 | 仅 Python/TS | 排除 |
| **OpenLLMetry** | 只是埋点库，不是后端 | — | Apache-2.0 | Go 版 early-alpha（47★） | 用 OTel Go SDK 直接替代 |

**门禁（决断日 2026-12-22）**：若 Docker 可用且 1 天内起得来 Phoenix，就走**买**：OTLP 上报 + 将审计页的树视图替换为跳转/内嵌 Phoenix，本地 `audit.list` 只保留审批/授权审计（安全审计仍留本地，不放外部平台）。若 Docker 仍不可用（当前状态），走**建**：本方案的本地投影，但 span 属性先按 `gen_ai.*` / `session.id` 命名，保证将来切后端零改埋点。

## 我们要验证的假设

| # | 假设 | 度量指标 | 阈值 | 决断日 |
| --- | --- | --- | --- | --- |
| H1 | 补 `call_id` + `run.*` 后，调用树父子关系正确 | 新 run 中工具节点按 call_id 配对正确率；同名工具不串位 | fixture 100%；真实 run ≥ 95% | 2026-12-22 |
| H2 | 纯内存投影性能够用 | 10,000 条 calls 构建树的 p95 | < 200 ms | 2026-12-22 |
| H3 | 前端树交互流畅 | 1,000 节点展开/收起 p95 | < 300 ms | 2026-12-23 |
| H4 | 不泄露凭据与模型原文 | 树响应中 `api_key` / `Authorization` / prompt 正文命中数 | **0** | 2026-12-23 |
| H5 | 用户真的要树，不只是换个列表 | 抽 5 个真实 run，用户 30 秒内定位「最贵的一步」 | ≥ 4 / 5 | 2026-12-24 |
| H6 | 开源后端可替换自绘 UI | Docker 可用 + Phoenix 单容器 1 天启动 + session 过滤可用 | 三项全中 → 买；否则 → 建（保留 OTel 属性命名） | 2026-12-22 |

## 推荐方案（乐观上限）

```mermaid
flowchart TD
    A[loop.Emit 事件] --> B[event.Bus]
    B --> C[CallLogSink: calls.jsonl<br/>追加 call_id / parent_agent_id / run.*]
    B --> D[eventBridge / SessionStore<br/>链路不变]
    C --> E[insight.TraceTree<br/>纯只读投影]
    E --> F1[CLI: -audit-tree]
    E --> F2[daemon: audit.tree]
    F2 --> G[web 审计页<br/>session 下拉 + 可展开调用树]
```

**关键取舍**：选 `calls.jsonl + 补字段`，不选「让 daemon 也写 events.jsonl 再双源关联」。

| 维度 | calls.jsonl + 补字段（Demo 选它） | events.jsonl 双源 |
| --- | --- | --- |
| `thread_id` | 已有 | 无（daemon 不写，需再关联） |
| `call_id` / `parent_agent_id` | 补后有（各 1 个字段） | 已有 |
| `run.started/finished/error` | 补进 sink 白名单即可 | 已有 |
| 接入成本 | 1 处 writer + 1 个投影函数 | daemon 新增文件 sink + 跨文件关联 |
| 风险 | 追加可选字段，旧 reader 无感 | 新文件生命周期、清理、一致性都要管 |

**写路径改动（唯一一处，additive）**：`internal/event/calllog.go` 的 `callLogRecord` 增加 `call_id` / `parent_agent_id` / `seq` / `finish_reason`；`Emit` 白名单加入 `run.started / run.finished / run.error`。旧日志行没有这些字段，reader 用零值兼容，配对时降级为「位置推断」并标记 `inferred`。

**树节点模型**（`internal/insight/trace.go`，纯函数）：

```go
type TraceNode struct {
    ID       string      `json:"id"`                  // runID:kind:seq；工具用 call_id
    Kind     string      `json:"kind"`                // run | llm | tool | approval | compact | error
    Name     string      `json:"name"`                // 模型名 / 工具名 / 任务摘要
    At       string      `json:"at"`
    Duration int         `json:"duration_ms,omitempty"` // request→response / call→result
    Status   string      `json:"status"`              // ok | error | inferred
    Step     int         `json:"step,omitempty"`
    ThreadID string      `json:"thread_id,omitempty"`
    RunID    string      `json:"run_id"`
    Attrs    TraceAttrs  `json:"attrs,omitempty"`
    Children []TraceNode `json:"children,omitempty"`
}
// TraceAttrs: model / messages / prompt_tokens / completion_tokens / total_tokens /
// cached_tokens / cache_hit_percent / arguments(截断) / output_bytes / is_error /
// clipped / category / level / scope / allow / decided_by / grant / reason
```

**协议**：新增 `audit.tree`（保留 `audit.list` 不动，老客户端无感）。

- 参数：`thread_id?`、`run_id?`、`since?`、`limit?`（默认 20 个 run）、`detail? = summary|full`
- 结果：`TraceNode[]`（根 = run，按时间倒序）
- **铁律**：不返回 prompt / assistant 正文 / api_key；`full` 只给裁剪到 ≤2 KB 的工具参数与输出预览。

**前端**：`client/web/src/types.ts` 加 `TraceNode`；`client.ts` 加 `auditTree(params)`；`main.ts` 的审计页加 session 下拉（从 `calls.jsonl` 里出现过的 `thread_id` 生成）+ 树视图（`<details>` 原生展开/收起，LLM 节点显示模型/token/缓存/耗时，工具节点显示参数/错误/耗时，审批作为子节点）；保留「树 / 列表」切换，列表就是现有 `audit.list`。

## 1 天 Demo 计划（编码快，验证慢）

| 时间 | 动作 | 产出 |
| --- | --- | --- |
| D0 上午 | Spike：真实 calls.jsonl 配对率、歧义率、字段缺口；开源工具门禁（Docker 可用性） | **已完成**，见上表；Docker 当前不可用 → 走「建」 |
| D0 下午 | `calllog.go` 追加字段（属性名对齐 `gen_ai.*` / `session.id`）+ `insight.TraceTree` + 表驱动单测（含同名工具并行的 call_id 消歧） | 可跑的投影函数 |
| D1 上午 | `audit.tree` 协议/schema/文档 + daemon 适配 + CLI `-audit-tree` | 一条命令能看到树 |
| D1 下午 | 网页审计页 session 筛选 + 展开树 + mock 数据 | 可点击的端到端 Demo |
| D1+ | 真实 run（≥2 个同名工具）验证父子关系；10k 行 benchmark；浏览器 1000 节点交互；密钥/正文泄露 grep | 数字 + 结论（go / no-go / 再来一轮） |

**Demo 明确不做**：改 agent 执行逻辑、OTLP/Langfuse 导出、持久化索引、子 agent 完整嵌套、trace 访问权限控制、回填历史日志的 call_id。

## 失败与退出

- **失败信号**：H1/H2/H3/H4 任一不达标；抽测用户中 < 3/5 认为树比列表更好；新增字段被外部日志消费者破坏。
- **止损方式**：所有改动是 additive——删掉 `audit.tree` 方法/前端树视图即可回到现状；`callLogRecord` 多几个可选字段不会让旧 reader 出错；无数据迁移、无不可逆操作。
- **影响面隔离**：只碰观测/审计路径，不碰 provider、loop、授权、沙箱。
- **谁拍板 / 谁兜底**：需求方拍板 go/no-go；我 owner Demo 与验证；失败成本封顶 **1 人日**。

## 技术债登记

| 债 | 产生原因 | 利息 | 到期日 / 偿还触发 |
| --- | --- | --- | --- |
| 旧日志无 `call_id`，按位置推断配对并标 `inferred` | 不回填历史 | 同名工具可能串位 | 首次用户报告错挂即回填或禁用旧数据的推断配对 |
| 旧 run 的根节点由首末记录合成 | 旧日志没有 `run.*` | 缺 task / 结束状态 | 写路径补丁上线后自然消失 |
| 审批节点挂到工具靠时间窗 | 事件无显式 parent | 并发审批可能错挂 | 出现 > 1 次错挂即加 parent_id |
| 全量扫描 `calls.jsonl` | 早期数据量小 | O(n) | 10k 行构建 p95 > 200 ms 触发索引 |
| 子 agent 按 `agent_id` 平铺 | spawn 未纳入 Demo | 嵌套缺失 | 用户要求看子 agent 树时接 `parent_agent_id` |

## 如果验证通过：生产化要补的 5 件事

1. **Span 规范化**：`trace_id / span_id / parent_span_id` 在事件产生时写入，字段对齐 OTLP，为 B 档 Langfuse 导出留机械映射。
2. **存储与索引**：按 `thread_id` 建索引、分页、日志轮转与保留策略，避免每次扫全量 `calls.jsonl`。
3. **脱敏与访问控制**：工具参数/输出、模型原文、密钥的脱敏规则；「查看 trace」这个动作本身也进审计。
4. **完整嵌套**：`parent_agent_id` 子 agent 层级、并行工具、run 取消/错误节点。
5. **观测的观测**：树构建失败率、schema 版本、CLI/daemon/前端三端契约测试与兼容性回归。

## 什么时候切到开源后端（买）

- Docker 通道恢复（镜像能拉、WSL 能连 daemon），并且 1 天起得来 Phoenix → 走 Phoenix，审计页只做跳转/内嵌，本地 `audit.list` 保留审批审计；
- 需要 eval / prompt 管理 / 成本看板 → 换 Langfuse（已有 `deploy/langfuse/` 编排，注意 6 容器与 4C/16GiB）；
- 已有 Grafana / OTel 栈 → Tempo + Grafana 或 Jaeger v2，只为看树不必引入 LLM 专用平台；
- 无论哪家，切后端的前提都是**埋点已按 OTel 语义命名**——这是本 Demo 必须现在做对的一件事。

## 什么时候改用稳健方案

- `calls.jsonl` 被外部系统消费且不接受新增字段 → 新开 `traces.jsonl` 旁路，不动原 schema；
- 合规要求审计格式不可变 → 只读 `events.jsonl` + 外部索引，走正式评审；
- 没人 owner 新协议方法 → 只做 CLI `-audit-tree`，网页端不动；
- 需要跨重启保留会话才能筛选 → 先做 `SessionStore` 持久化（已有债），再做树。
