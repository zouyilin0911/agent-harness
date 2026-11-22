# 日志与可观测方案（zlog + 事件日志 + Langfuse）

> 抓取/核实时间：2026-11-22。本文回答两件事：① 你现有的 `zlog` 怎么接进来；② Langfuse 能不能本地 Docker 部署、能不能看"用户查询 → LLM 调用"这条链路。

---

## 0. 结论摘要

1. **三类记录必须分开，不要用一个 logger 全干**：人读运行日志（zlog）、机器事实日志（事件 JSONL）、LLM 调用追踪（Langfuse）。
2. **zlog 保留，但只做"人读文本日志"**，外面包一层 `logx` 补三件它没有的东西：结构化字段、上下文多键（run/task/agent/trace）、文件轮转。**不改 zlog 本体**，它还被别的项目引用着。
3. **Langfuse 可以完全本地 Docker 部署**（37,710★，OSS v4），自带 UI 看 trace、token、成本、用户/会话维度；我们环境里 3000 端口被 open-webui 占了，映射到 **3100**。
4. **Go 没有官方 Langfuse SDK**，社区两个都只有 45★。正确做法是 **OpenTelemetry Go SDK → OTLP/HTTP → Langfuse**，Langfuse 原生支持作为 OTel backend。
5. **可观测必须"可失败"**：Langfuse 连不上、zlog 写不进去，都不能让 agent 主流程失败。默认关闭、异步上报、错误只记一次。

---

## 1. 三类记录的分工

| 类别 | 回答什么问题 | 载体 | 格式 | 保留期 | 失败影响 |
| --- | --- | --- | --- | --- | --- |
| **人读运行日志** | "刚才为什么卡住了" | `var/logs/app.log` + stderr（zlog） | 文本，带 `[Info]`/`[Error]`/log_id | 7 天轮转 | 无（写不进去就丢日志） |
| **机器事实日志** | "到底发生了什么，能不能重放" | `var/runs/<runID>/events.jsonl` | JSONL，append-only，带 `Seq` | 永久（可归档） | **致命**：写不进去必须中止 |
| **LLM 调用追踪** | "这次回答用了多少 token、慢在哪、哪步错了" | Langfuse（OTLP → 自托管） | trace/observation | 30 天 | 无（降级为只写本地） |
| **审计** | "谁在什么时候让 agent 干了什么危险动作" | `var/logs/audit.log` | JSONL，只追加，不轮转 | 永久 | 致命 |

关键区分：**事件日志是事实源，Langfuse 是它的可视化投影，zlog 是给人看的旁白**。三者不能互相替代——OpenHands 把这三件事混在事件里（事件既当审计又当上下文），代价是事件 schema 一旦发布就要长期兼容；我们拆开。

---

## 2. zlog 现状评估

### 2.1 它有什么（读源码确认，`~/zlog` 687 行）

| 能力 | 实现 |
| --- | --- |
| 7 级日志 | Trace / Debug / Info / Notice / Warn / Error / Fatal |
| 三套接口 | `Logger`（无格式）、`FormatLogger`（`Infof` 等）、`CtxLogger`（`CtxInfof` 带 ctx） |
| 全局默认 logger + 系统 logger | `DefaultLogger()` / `SystemLogger()`，系统日志带 `[SYS]` 前缀 |
| 输出与级别 | `SetOutput(io.Writer)` / `SetLevel(Level)` |
| 调用链 ID | `CtxWithLogID(ctx)` 注入、`CtxGetLogID(ctx)` 取出，`ctxlogf` 自动把 log_id 拼在行首 |
| 行号 | `log.Lshortfile` + depth |

设计上它是 **Hertz 风格的轻量 logger**：接口分层清楚（Logger/FormatLogger/CtxLogger/Control 组合成 FullLogger），比自己手写 `log.Printf` 强很多，尤其 `CtxLogger` + `LogID` 这条线正好是 agent 需要的"一次请求一个 id"。

### 2.2 它缺什么（这些缺口要在 `logx` 里补，不动 zlog）

| 缺口 | 影响 | 补法 |
| --- | --- | --- |
| **无结构化字段** | 只能 `Infof("run=%s task=%s ...")` 手拼，后续没法按字段检索 | `logx` 提供 `With(fields...)`，内部仍调 `zlog.Infof`，同时另写一份 JSONL |
| **无文件轮转** | 长跑必然写爆磁盘 | `logx` 自己实现按大小轮转（不引第三方依赖） |
| **上下文只有 log_id** | 拿不到 run_id / task_id / agent_id / trace_id | `logx` 定义自己的 ctx key，`log_id` 只做人读关联 |
| **`Fatal` 直接 `os.Exit(1)`** | agent 里一个 Fatal 会把整个 harness 干掉 | 约定：harness 内**禁用** `Fatal/Fatalf`，统一 `Error` + 返回 error |
| **`SetLevel`/`SetOutput` 非并发安全**（源码注释自承） | 运行期改级别会 race | 只在启动阶段设置，运行期不改 |
| **`getGoroutineID()` 实现有 bug**：`runtime.Stack` 的**返回值是写入长度**，不是 goroutine id | `LogID` 的哈希熵变低（同长度不同协程会撞） | 不改 zlog；`logx` 生成自己的 request id（时间戳 + 原子计数 + 随机数） |
| **无采样、无异步** | 高频日志拖慢主流程 | `logx` 的 JSONL sink 用 buffered channel + 单写协程，满了丢并计数 |

> 结论：**zlog 作为"人读文本层"足够好，不要重写它**；结构化与轮转是"包装层"的职责。这样别的项目继续用 zlog 不受影响。

---

## 3. Langfuse：能不能本地部署

### 3.1 事实（2026-11-22 核实）

| 项 | 值 |
| --- | --- |
| 仓库 | `langfuse/langfuse`，**37,710★**，TypeScript，MIT + EE 目录双许可 |
| 定位 | 开源 AI 工程平台：LLM 可观测 + 评测 + prompt 管理 + AI Gateway |
| 自托管 | **官方 Docker Compose**，也可 K8s（HA/高吞吐） |
| 依赖组件 | postgres:17、clickhouse:26.3、redis:7、minio（S3 兼容） |
| 服务端口 | web `3000`、worker `3030`、minio `9000/9001`、clickhouse `8123/9000`、redis、postgres |
| 资源建议 | 官方给 VM 的建议是 4 核 16GB（本地开发小数据量足够） |
| 数据模型 | trace → observation（`generation` / `tool` / `agent` / `retriever` / `span` / `event`） |

**能否看"用户查询 → LLM 调用"**：能，而且这正是它的主场景。一次用户请求 = 一个 trace；trace 下挂多个 observation：主 agent 的 span、每次 LLM 调用（`generation`，带 model/token/cost）、每次工具调用（`tool`）、每个子 agent（`agent`）。Langfuse 还支持 `userId` / `sessionId` 维度过滤，所以"某个用户这次会话问了什么、触发了哪些模型调用、花了多少钱"是一条链路直接能看的。

### 3.2 我们环境的部署参数（已落地）

`3000` 端口被 `open-webui` 占用，所以：

| 项 | 值 |
| --- | --- |
| Web UI | `http://localhost:3100`（容器内 3000） |
| MinIO | `http://localhost:9190`（容器内 9000） |
| 其余 | 全部绑 `127.0.0.1`（5432 / 6379 / 8123 / 9000 / 3030 / 9191），不对外 |
| 部署文件 | `deploy/langfuse/docker-compose.yml`（官方 v4 精简，去掉 AI Gateway） |
| 启停脚本 | `bash scripts/langfuse-up.sh` / `bash scripts/langfuse-down.sh` |
| 自动初始化 | `.env` 里设 `LANGFUSE_INIT_*`，首次启动自动建组织/项目/API Key，省掉手点 UI |

**首次启动仍需注意**：拉镜像有数 GB（clickhouse 最大），国内网络慢的话第一次要等；`docker compose up -d` 之后 web 还要跑迁移，通常 1~3 分钟才 200。

### 3.3 数据接入方式（重要）

Langfuse v4 用 **OTLP** 作为唯一 ingestion 入口：

- 端点：`http://localhost:3100/api/public/otel`
- 认证：HTTP Basic，用户名=public key（`pk-lf-...`），密码=secret key（`sk-lf-...`）
- **只支持 OTLP over HTTP**（JSON 或 protobuf），**不支持 gRPC**
- 实时性：带 `x-langfuse-ingestion-version: 4` 头才是实时；不带可能延迟到 10 分钟
- 属性命名空间：`langfuse.*`（如 `langfuse.user.id`、`langfuse.session.id`、`langfuse.trace.metadata.*`、`langfuse.observation.type`、`langfuse.observation.model.name`、`langfuse.observation.usage_details`）
- **坑**：`userId` / `sessionId` / `tags` / `metadata` 要**打到每个 span 上**才可过滤聚合，只打根 span 不够（推荐用 OTel Baggage + BaggageSpanProcessor）

### 3.4 Go 怎么接：不要用社区 SDK

| 方案 | 现状 | 结论 |
| --- | --- | --- |
| `henomis/langfuse-go` | 45★，2024-05 后停更 | ❌ 不跟 |
| `git-hulk/langfuse-go` | 45★，2026-11 还活跃，Apache-2.0 | ⚠️ 可参考，但小众 |
| `AEKurt/langfuse-go` | 8★，async batch | ❌ |
| **OTel Go SDK + OTLP/HTTP exporter** | 官方维护，Langfuse 官方文档明确支持这条路 | ✅ **选它** |

原因：Langfuse 已经是 OTel backend，用官方 OTel 意味着以后换 Tempo/Jaeger/Grafana 不用改埋点；而社区 SDK 是在 Langfuse 私有 API 上包了一层，换不动。

---

## 4. 三层记录的数据流

```mermaid
flowchart TD
    subgraph 进程内
        LOOP[执行循环] -->|结构化字段| LOGX[logx 包装层]
        LOOP -->|事件| EVBUS[事件总线]
        LOOP -->|span| OTEL[OpenTelemetry SDK]
    end
    LOGX -->|人读文本| APP[(var/logs/app.log)]
    LOGX -->|"信息级另写一份"| APPJ[(var/logs/app.jsonl)]
    EVBUS -->|append-only| RUN[(var/runs/runID/events.jsonl)]
    OTEL -->|OTLP HTTP| LF[Langfuse web 3100]
    LF --> PG[(postgres)]
    LF --> CH[(clickhouse)]
    LF --> S3[(minio)]
    APP --> HUMAN[人看]
    RUN --> REPLAY[replay 与评测]
    LF --> DASH[UI: 用户 会话 模型 成本 延迟]
```

三条链路互不阻塞：`OTEL` 的 exporter 是批量异步的；`APP` 的 JSONL sink 是 channel + 单写协程。

---

## 5. 埋点映射（agent 语义 → Langfuse 数据模型）

| 我们的概念 | Langfuse 模型 | 关键属性 |
| --- | --- | --- |
| 一次用户请求 / 一个 run | **trace** | `langfuse.trace.name=run`、`langfuse.user.id`、`langfuse.session.id`（= 会话 id） |
| 一次 Turn（一次模型调用） | **generation** observation | `langfuse.observation.type=generation`、`model.name`、`usage_details`、`input`/`output` |
| 一次工具调用 | **tool** observation | `type=tool`、`input`=参数、`output`=结果摘要、`metadata.exit_code` |
| 一个子 agent | **agent** observation | `type=agent`、`metadata.task_id` / `parent_task_id` / `write_scope` |
| 上下文压缩 | **event** observation | `type=event`、`metadata.tokens_before` / `tokens_after` / `reason` |
| 人工审批 | **event** observation | `type=event`、`metadata.decision=allow/deny/ask` |
| 计划的变更 | **span** | `metadata.plan_revision`、`metadata.patch_op` |

**父子关系**：子 agent 的 span 用 OTel 的 `parent span` 挂在主 agent 下，而不是靠 `TaskID` 字符串关联——这样 UI 里看到的是一棵树，跟事件日志的 `ParentID` 树同构。

**用户查询维度**：`langfuse.user.id` 用你的用户标识，`langfuse.session.id` 用会话 id。这样在 Langfuse 里可以按"用户 → 会话 → trace → generation"逐层下钻，这正是你问的"用户查询 llm 调用"。

---

## 6. Go 接入草案（设计稿，不是最终代码）

```go
// internal/telemetry/otel.go
func InitLangfuse(ctx context.Context, cfg Config) (shutdown func(context.Context) error, err error) {
    if !cfg.Enabled {
        return func(context.Context) error { return nil }, nil   // 默认关闭
    }
    auth := base64.StdEncoding.EncodeToString([]byte(cfg.PublicKey + ":" + cfg.SecretKey))
    exp, err := otlptracehttp.New(ctx,
        otlptracehttp.WithEndpointURL(cfg.Host+"/api/public/otel"),
        otlptracehttp.WithHeaders(map[string]string{
            "Authorization":              "Basic " + auth,
            "x-langfuse-ingestion-version": "4",   // 不带会延迟 10 分钟
        }),
    )
    ...
    tracer := otel.Tracer("ai-agent-harness")
    return shutdown, nil
}
```

三条工程纪律：

1. **Context 是唯一传递媒介**：`run_id`/`task_id`/`log_id` 全放 ctx，`logx` 与 OTel 各自从 ctx 取；不要用全局变量。
2. **上报失败静默**：exporter 的 error 只打一次 Warn（用 `zlog.Warnf`），绝不返回给主流程。
3. **敏感内容脱敏**：`input`/`output` 默认只发前 2KB + 全文哈希；密钥、绝对路径按正则剔除。Langfuse 本地部署，数据不出机器，但脱敏仍然要有——它会存到 postgres/clickhouse 里长期保留。

---

## 7. zlog 与 trace 的关联方式

```go
// 一次 run 开始：生成 log_id 与 trace 的关联
ctx = zlog.CtxWithLogID(ctx)              // 复用你现成的机制
logID := zlog.CtxGetLogID(ctx)
ctx = logx.With(ctx, "run_id", runID, "log_id", logID)
ctx, span := tracer.Start(ctx, "run")
logID -> span.SpanContext().TraceID()     // 双向可查：日志里有 log_id，Langfuse 里 metadata.log_id
```

关键点：**`log_id` 进 Langfuse 的 `langfuse.trace.metadata.log_id`**。这样"UI 里看到异常 trace → 拿 log_id 去 `grep app.log`"是一条 5 秒的路径，比翻事件日志快。

---

## 8. 目录与保留策略

```
var/logs/
├─ app.log          zlog 人读日志，按 100MB × 7 轮转
├─ app.jsonl        logx 结构化镜像，便于 grep/jq
└─ audit.log        审计（只追加、不轮转、不可关闭）
tmp/traces/         LLM 原始请求/响应（调试用，可随时删）
```

- Langfuse 的数据在 docker volume 里（`langfuse_clickhouse_data` 等），**不进仓库**。
- 事故排查顺序建议：Langfuse trace（定位哪一步）→ `events.jsonl`（还原精确时序）→ `app.log`（看人写的旁白）。

---

## 9. 落地顺序（对应架构里程碑）

| 阶段 | 做什么 |
| --- | --- |
| M2（单 agent 内核） | zlog + logx（字段、轮转、ctx 多键）；事件日志已有 |
| M3（DAG 任务板） | 审计日志 `audit.log`；Langfuse 只接"run + generation"两级 |
| M5（沙箱/人审） | 补齐 tool / agent / event 三类 observation；脱敏规则 |
| M6（评测） | Langfuse 的 dataset + score 与本地 `eval` 打通（可选） |

---

## 10. 明确不做

- 不引入 OTel Collector（个人项目单进程直连 Langfuse 就够；将来要多后端再加）
- 不用 Langfuse 的 prompt 管理（我们的 prompt 在代码/文件里，版本化靠 git）
- 不做全链路采样（先 100% 上报，量大了再加 head sampling）
- 不把 Langfuse 当事实源（它挂了不影响 agent 跑，事件日志才是真相）
