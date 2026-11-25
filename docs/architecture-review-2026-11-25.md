# 架构评审：包结构与能力层归属（2026-11-25）

> 评审对象：`internal/` 16 个包 + `cmd/harness`（约 3.3k 行入口）。
> 对照文档：[architecture-v0.2.md](architecture-v0.2.md) §4 分层与包结构。
> 结论面向"现在要不要动、动哪一步"，不做无收益的大重构。

---

## 0. 一句话判断

**分层内核是清晰的，问题不在包数量，而在 `tools` 变成了"契约 + 内置实现 + 授权策略"三合一，
以及 `main.go` 承担了组合根的全部细节。** 把 `skills` / `mcp` 塞进 `tools` 只会加重这个症状，
方向与"让依赖单向、让每层只做一件事"相反。**可行但有隐患（3.5/5）**，属于"结构债"，不是"架构错"。

---

## 1. 事实核对（评审时快照，执行结果见 §8）

| 包 | 生产代码 | 实际职责 | 判断 |
| --- | --- | --- | --- |
| `internal/tools` | 2027 行 / 9 文件 | 契约（Tool/Registry）+ 7 个内置工具 + 风险校验 + 授权链 + 作用域 | **三合一，最大风险点** |
| `internal/skills` | 1849 行 / 5 文件 | 运行时加载 + 安装分发（zip/tar/git/http）+ `read_skill` | 一包三职，但文件已分开 |
| `internal/mcp` | 1196 行 / 5 文件 | stdio JSON-RPC 客户端 + 安装 + 工具适配 | 同上，文件边界清楚 |
| `internal/memory` | 1483 行 | MD 真源 + 索引 + 快照 | 合理 |
| `cmd/harness/main.go` | 900 行 | flag → config → 作用域 → 授权 → skills → mcp → prompt → engine → dag → interactive | **组合根过重** |

依赖层面发现两处与"只能向下依赖"冲突的事实：

1. **`tools` → `memory`**：`tools/memory.go` 里实现了 `memory_note` / `memory_recall`，
   于是 L4 的 `tools` 反向依赖 L6 的 `memory`。
2. **`tools` 内部已含 `policy` 职责**：`risk.go`(169) + `auth.go`(254) + `grants.go`(252) + `approval.go`(≈40)
   ≈ 715 行，本质是 L5 策略层，却和 `builtin.go`(771) 混在同一包。

文档与现实的偏差（不是代码错，是文档过期）：

| 文档 §4 承诺 | 现实 |
| --- | --- |
| `policy/` `context/` `telemetry/` `eval/` | **0/4 存在** |
| `super/` 下含 `board` `sched` | `board` / `sched` 是**顶层平级包** |
| `tools/` 含 MCP | MCP 是独立包（本评审认为这样更对，见 §3） |
| 层号 L0–L8 且"只能向下" | mermaid 里 `TOOLS --> SBX/POL` 与层号自相矛盾（tools=L4 依赖 sandbox/policy=L5） |

---

## 2. 维度打分（1–5，5 最好）

| 维度 | 分 | 依据 |
| --- | --- | --- |
| 正确性 | 4 | 事件溯源、预算三拆、fail-closed 授权都在；缺口是 `tools` 反向依赖 `memory` |
| 可扩展性 | 3 | 加一个能力提供方要改 main 的 4 处（加载/注册/prompt/关闭） |
| 可用性/可靠性 | 3.5 | 单进程 + 本机沙箱，符合当前定位；缺断点恢复 |
| 性能 | 4 | POC 场景足够，未见明显热点设计问题 |
| 安全 | 4 | 路径作用域 + 风险三态 + 授权链已闭环；MCP 调用尚未纳入 |
| 可观测性 | 4 | events/calls 双日志 + 缓存命中率；缺 telemetry 抽象 |
| 可运维性 | 3 | 无部署/健康检查概念，属工具属性，可接受 |
| 成本 | 4 | 无中间件，运维成本低 |
| 团队匹配 | 4 | 单人可维护的体量 |
| **演进性** | **2.5** | 层号与实现漂移、组合根过重，越往后加能力摩擦越大 |

---

## 3. 针对"skills / mcp 是否放进 tools"的正面回答

**结论：不放进 `tools`。** 理由不是"包多不好看"，而是三个具体后果：

| 方案 | 得到什么 | 代价 | 判断 |
| --- | --- | --- | --- |
| **A. 放进 `internal/tools/{skills,mcp}`** | 顶层少 2 个目录，肉眼上"能力层"聚在一起 | ① `tools` 从 2k 行涨到 5k 行，成为杂物间；② 子包必须 `import tools`（拿 `Tool` 接口），形成"子包→父包"，读者会误以为 `tools` 聚合它们，但**父包永远不能反过来 import**（注册仍在 main）；③ `skills` 还带安装分发、`mcp` 还带进程托管，都不是"工具" | ❌ 不建议 |
| **B. 保持平级 + 把策略拆成 `internal/policy`** | 每层一件事：`tools`=契约+内置实现，`policy`=风险与授权；符合文档原意 | 3 个文件搬家 + 若干 import 调整 | ✅ 先做 |
| **C. 能力族分组 `internal/capability/{skills,mcp}` + `Provider` 接口** | 目录语义最好（"能力提供方"），`main` 从 4 处装配降到 1 个循环 | 再改一轮 import；需同步文档 §4 | 🟡 第二步（可选） |

一句话：**`tools` 是"被调用的契约"，`skills`/`mcp` 是"提供能力的子系统"**，
两者是"接口 vs 实现方"的关系，不是"父目录 vs 子目录"的关系。

---

## 4. 问题清单

### P0-1 `tools` 三合一
- 现象：契约、7 个内置工具、715 行授权策略同包；`builtin.go` 单文件 771 行。
- 根因：能力扩张时按"能跑"落位，没有按职责分层。
- 建议：`risk.go` / `auth.go` / `grants.go` / `approval.go` → `internal/policy`（包名 `policy`，导出
  `Risk / Assessment / Request / Decision / Grant / Engine / GrantStore`）；`tools` 只保留
  `Tool / Registry / Result / Scopes` + 内置工具。
- 验证：`go list -deps ./internal/tools | grep memory` 为空；`tools` 行数降到 ~1.1k。

### P0-2 `tools` → `memory` 反向依赖
- 现象：`tools/memory.go` 实现 `memory_note` / `memory_recall`。
- 根因：工具实现放在了契约包里。
- 建议：把这两个工具迁到 `internal/memory/tools.go`（`memory` 实现 `tools.Tool`，
  方向变成 memory → tools，符合"实现依赖契约"），`main` 注册。
- 验证：依赖图无 `tools → memory`；`memory_note/recall` 行为不变（现有测试跟着搬）。

### P1-1 `main.go` 900 行组合根
- 现象：flag、配置合并、作用域、授权、skills、mcp、prompt 拼接、engine、dag、interactive 全在一处。
- 建议：拆成 `cmd/harness/wiring.go`（作用域/授权/注册）+ `prompt.go`（prompt 附加段）+
  `main.go`（只留 flag 与流程）；或直接抽 `internal/app`。
- 验证：`main.go` ≤ 200 行；新增能力时只改 wiring 一处。

### P1-2 能力提供方无统一契约
- 现象：`skills.LoadRoots` + `mcp.LoadServers/Connect` 各自实现，main 里分别做
  "加载→注册→prompt 段→关闭"，`read_skill` 还单独塞进 registry。
- 建议：`capability.Provider`：
  ```go
  type Provider interface {
      Name() string
      Tools() []tools.Tool
      PromptSection() string
      Close() error
  }
  ```
  `skills.Provider` / `mcp.Provider` 各实现一份；main 只需遍历。
- 收益：新增第三种能力（插件、HTTP 工具集）不改组合根；启动校验统一（"装了但没生效"只剩一处）。

### P2-1 文档与实现漂移
- 建议：architecture-v0.2.md §4 增加"现状偏差"小节（本次已加），缺失的 `policy/telemetry/eval`
  先建占位包（`doc.go`），避免以后随手加目录。

### P2-2 `context/` 命名冲突
- 文档预留 `context/` 与标准库同名，import 后可读性差。
- 建议改名 `contextbuild/`（或 `promptctx/`），职责：静态段 + 动态段 + 预算。

### P2-3 `skills` 一包三职
- 运行时加载 / 安装分发 / `read_skill` 工具同包；文件已分开，暂不拆包。
- 触发条件：安装源再增加（如 OCI 镜像、内网仓库）时，拆 `skills/install`。

---

## 5. 目标结构（推荐终态）

```
internal/
  schema/           L0  契约：Event / Message / Usage
  event/ logx/ config/ termio/   L1 基础设施（无业务知识）
  llm/              L1  模型网关
  loop/             L2  ReAct 内核
  tools/            L3  契约 + 内置工具 + Scopes（不依赖上层）
  policy/           L3  风险校验 + 授权链 + 持久授权（从 tools 拆出）
  memory/           L4  记忆真源 + 索引 + memory 工具（实现 tools.Tool）
  sandbox/          L4  执行沙箱
  capability/       L4  能力提供方契约（可选）
    skills/         L4.1 技能：加载 / 安装 / read_skill
    mcp/            L4.1 MCP：stdio 客户端 / 安装 / 工具适配
  board/ sched/ sub/ super/      L5 编排（可后续收拢到 super/ 下）
  telemetry/ eval/  L6  预留占位（本文件同批创建）
```

依赖规则（写进文档，评审时对照）：
1. 只能向上层编号递减的方向依赖；`schema` 最底，任何包都可依赖它。
2. **实现依赖契约**：`memory` / `capability/*` 可以 import `tools`，`tools` 不许 import 它们。
3. `policy` 不 import 任何业务包（只用标注字符串），保持可被任意工具复用。

---

## 6. 迁移三步（每步可独立发布、可回滚）

| 步骤 | 改动 | 工作量 | 风险 | 回滚 | 验证 |
| --- | --- | --- | --- | --- | --- |
| **M1** | 拆 `policy`：4 个文件搬家 + `tools` 内引用改成 `policy.*` + main 改 import | 0.5 天 | 低（纯改名/移动） | 单 commit revert | `go test ./...`；`go list -deps ./internal/tools` 不含 policy 反向依赖 |
| **M2** | `memory_note/recall` 迁到 `memory`；`builtin.go` 按工具拆 4 个文件 | 0.5 天 | 低 | 同上 | 依赖图无 `tools→memory`；工具行为测试全绿 |
| **M3** | ✅ `capability.Provider` + `skills`/`mcp` 实现；main 变循环 | 1 天 | 中（碰启动路径） | 单 commit revert | 技能/MCP 端到端（`-skills-list` / `-mcp-test`） |

不建议一次做完：M1/M2 是纯结构收益，M3 要看是否马上要接第三种能力。

---

## 7. 预留模块占位（本批已创建）

| 路径 | 层 | 用途 | 现状 |
| --- | --- | --- | --- |
| `internal/policy/doc.go` | L3 | 风险/授权（M1 迁入） | 占位 |
| `internal/telemetry/doc.go` | L6 | Langfuse/OTLP trace 与成本归因 | 占位 |
| `internal/eval/doc.go` | L6 | replay 驱动的回归集 | 占位 |

约定：占位包只放 `doc.go`，不写实现；落地时在文件头把"占位"改成实际职责说明。

---

## 8. 执行记录（2026-11-25 当日落地 M1 + M2）

| 指标 | 评审时 | 执行后 |
| --- | --- | --- |
| `internal/tools` 生产代码 | 2027 行 / 9 文件 | **1311 行 / 8 文件**（契约 144、turnState+构造 155、read 105、write 365、exec 107、scope 254、approval 58、spawn 123） |
| `internal/policy` | 不存在（占位） | **666 行**（risk 182、auth 218、grants 252、doc 13） |
| 单文件最大 | `builtin.go` 771 行 | `builtin_write.go` 365 行 |
| 依赖方向 | `tools → memory`（反向） | `tools` 只依赖 `policy` / `sandbox` / `schema`；`memory` 实现 `tools.Tool` |
| 风险/授权调用点 | 4 个工具各自拼提示语 | 统一 `policy.AssessFile/AssessExec → authorize` |

改动要点：

1. `risk.go` / `auth.go` / `grants.go` 迁入 `internal/policy`，`Scope` 侧新增
   `Scope.Target() policy.Target`，policy 不 import 任何业务包（依赖倒置）。
2. `approval.go` 留在 `tools`：它只是"旧 Approver 兼容 + ctx 取 Authorizer"的薄适配，
   真正的决策链在 policy。
3. `memory_note` / `memory_recall` 迁到 `internal/memory/tools.go`（包内导出 `NewNoteTool` /
   `NewRecallTool`），依赖方向改成 `memory → tools`。
4. `builtin.go` 拆成 `builtin.go`（契约装配 + turnState）、`builtin_read.go`、
   `builtin_write.go`、`builtin_exec.go`；路径辅助函数并入 `scope.go`。
5. 测试随包迁移：`internal/policy/auth_test.go`（决策矩阵/持久化/撤销）、
   `internal/memory/tools_test.go`、`internal/tools/authorizer_test.go`（`-auto` 边界 + Approver 回退）。

**M3 已于同日完成**（`internal/capability`）：

- 契约：`Provider{Name, Tools, PromptSection, Close}` + `Register` / `PromptSections` / `CloseAll`（逆序关闭）；
- `skills.Provider`：加载 → 索引 → 自带 `read_skill`，日志（roots / learned / read_skill）收进提供方；
- `mcp.Provider`：握手 → 工具聚合 → `Close` 收子进程，失败列表由 `Failures()` 暴露；
- `main` 的装配从「加载 skills → 注册 → 建索引 → 注册 read_skill → 加载 mcp → 连接 → 注册 → 拼 prompt」
  收敛成「构造两个 provider → `capability.Register` → `PromptSections` → `CloseAll`」，900 → 865 行。

**仍未做**：`main.go` 拆分（P1-1，flag/config/记忆/DAG/交互仍在同一文件，目标 ≤200 行）；
MCP 工具调用尚未纳入授权链（TODO #12 d）；策略规则仍无配置文件入口。

---

## 9. P1-1 组合根拆分（同日完成）

`cmd/harness/main.go` 865 → **114 行**，只保留「解析 flag → 合并配置 → 解析路径 → 分发」。

| 文件 | 职责 | 行数 |
| --- | --- | --- |
| `main.go` | 组合根：四步流程 + 各阶段调用 | 114 |
| `flags.go` | `options` 结构、全部 flag、`-color`、`haveWork` 判断 | 164 |
| `config_setup.go` | config.json + env + 显式 flag 的三层合并；`settingsFrom` | 115 |
| `layout.go` | 绝对路径解析与「记忆 / 数据目录不嵌套」校验 | 82 |
| `commands.go` | 本地命令分发（approvals / mcp / skills） | 43 |
| `wiring.go` | 记忆环境、日志/总线/信号 ctx/授权链、工具集、引擎、spawn 工具 | 387 |
| `prompt.go` | system prompt（缓存友好顺序）+ networkGuidance | 63 |
| `modes.go` | 交互、单任务、reindex/recall 输出 | 82 |
| `helpers.go` | 纯辅助函数（run id、目录校验、provider、summary、verboseSink） | 197 |

拆分纪律：

1. **阶段函数返回 error 而不是直接 `os.Exit`**，错误信息带原始前缀（如 `init logger failed: …`），
   输出与拆分前逐字一致；
2. **收尾顺序不变**：`stop → capability.CloseAll → bus.Close → logx.Close`，由 `defer` 逆序保证；
3. `dagDemo` 仍在工具集装配之前，`reindex/recall` 仍不启动事件总线；
4. 全部本地命令与退出码（0/1/2）逐条回归验证过。
