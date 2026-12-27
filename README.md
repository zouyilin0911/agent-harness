# agent-harness — Go Agent Harness

一个用 Go 写的 AI Agent 执行内核。当前处于 **C 档（最小可运行版本）**，目标是把"读文件 → 改文件 → 跑命令 → 收尾"这条最小闭环跑通，并且**每一步都能回放**。

> 架构蓝图见 [docs/architecture-v0.2.md](docs/architecture-v0.2.md)，评审结论见 [docs/review/boss-review-v0.2.md](docs/review/boss-review-v0.2.md)。
> 当前实现是 C 档；DAG 并行、记忆索引、Langfuse 是 B 档规划，代码里尚未实现。

---

## 快速开始

不需要模型、不需要密钥，离线跑一次完整流程：

```bash
bash scripts/demo.sh
```

输出大致是：

```
run id: 20261122-072346-739749
model: fake
steps: 3
tool calls: list, write, finish
tokens: prompt=360 completion=120 total=480
summary: listed workspace and wrote hello.txt
events: .../var/runs/20261122-072346-739749/events.jsonl
```

构建与测试：

```bash
bash scripts/verify.sh      # gofmt + vet + build + test 一条命令
# 或
make build test
```

> 本机 Go 装在 WSL 的 `/usr/local/go/bin`，脚本里已经 `export PATH`。Windows 侧直接跑 `go` 不可用。

---

## 用真实模型

配置优先级：**命令行 flag > 环境变量 > 配置文件 > 默认值**。

API key 的解析顺序是**三级兜底**，所以新开一个 WSL 窗口直接跑就行，不需要每次 `source`：

1. `config.local.json` 里的 `api_key`（最确定）
2. 进程环境变量（`api_key_env` 指向的变量，比如 `TOKEN_HUB_APIKEY`）
3. dotenv 兜底：按顺序解析 `~/.config/ai-agent/env` → `~/.zsh_profile` → `~/.profile`（**只解析 `export KEY=VALUE` 行，不执行任何 shell 代码**），也可用 `-env-file` 指定

启动日志会告诉你实际用了哪一级：`key_source=config` / `env` / `envfile:/home/you/.zsh_profile` / `none`。

### 方式一：配置文件（推荐，不用每次 source 环境）

```bash
bash scripts/init-config.sh     # 从 config.example.json 生成 config.local.json（含 key，已 gitignore）
go run ./cmd/harness -task "read main.go, fix the failing test, then run go test"
```

`config.local.json` 找不到时会回退 `config.json`，再回退内置默认。示例：
```json
{
  "llm": {
    "base_url": "https://cn-api.tokenhub.com/v1",
    "model": "deepseek-v4.1-flash",
    "api_key": "",
    "api_key_env": "TOKEN_HUB_APIKEY",
    "temperature": 0.2,
    "timeout_seconds": 120,
    "web_search": "deepseek"
  },
  "harness": {
    "max_steps": 16,
    "max_tokens": 2000000,
    "context_limit": 120000,
    "compact_at_tokens": 96000,
    "compact_keep_recent": 10,
    "tool_result_chars": 6000,
    "data_dir": "runlog/ai-agent/var",
    "memory_dir": "runlog/ai-agent/memory",
    "memory_budget_chars": 6000,
    "skills_dir": "skills",
    "skills_home": "~/.ai_agent/skills",
    "mcp_dir": ".mcp",
    "mcp_home": ""
  }
}
```

> **两个预算别混用**：`max_tokens` 是整轮 run 的**累计**成本闸（每一步都要重发全量历史，
> 累计用量通常是单次上下文的十几倍）；`context_limit` 才是**单次请求**的上下文闸，
> 达到 `compact_at_tokens`（默认取窗口的 80%，120K 窗口即 96K）时会自动压缩历史。详见
> [docs/token-budget.md](docs/token-budget.md)。

### 方式二：环境变量

```bash
export LLM_BASE_URL=https://api.deepseek.com/v1
export LLM_API_KEY=sk-xxx
export LLM_MODEL=deepseek-chat
```

密钥文件的查找顺序（harness 与脚本共用）：`~/.config/ai-agent/env` → `~/.zsh_profile` → `~/.profile`，
只解析不执行。推荐把凭据放在第一个位置（权限 600）：

```bash
bash scripts/migrate-secrets.sh   # 从 ~/.zsh_profile 迁到 ~/.config/ai-agent/env，只解析不打印
bash scripts/env-check.sh         # 确认 key 来源与端点可达性（输出脱敏）
```

`~/.zsh_profile` 里的明文 key 应按已泄露处理：迁完后手工删除对应行并轮换。

也支持 vLLM（`http://127.0.0.1:8000/v1` + `--enable-auto-tool-choice`），详见 [docs/model-setup.md](docs/model-setup.md)。

---

## 命令行参数

| 参数 | 默认 | 说明 |
| --- | --- | --- |
| `-task` | 必填 | 任务描述 |
| `-config` | 自动 | 配置文件路径（默认探测 `config.local.json` → `config.json`） |
| `-model` | 配置值 | 覆盖模型名 |
| `-fake` | false | 用脚本化 provider，离线可跑 |
| `-dir` | `var/sandboxes/demo` | agent 的工作目录（只允许在这里读写） |
| `-data-dir` | `runlog/ai-agent/var` | 运行时数据根目录（事件、日志、派生索引） |
| `-memory-dir` | `runlog/ai-agent/memory` | Markdown 记忆真源（`user/` `project/` `session/`） |
| `-memory-budget` | 6000 | 注入 system prompt 的长期记忆字符预算 |
| `-reindex` | false | 重建 `var/index/` 派生索引后退出 |
| `-recall` | 空 | 按关键词检索长期记忆后退出 |
| `-max-steps` | 16 | 最大轮次 |
| `-max-tokens` | 2000000 | 整轮 run 的**累计** token 预算（0 = 不限） |
| `-context-limit` | 120000 | **单次请求**上下文估算上限（模型窗口闸）；只改它时压缩水位按 80% 自动跟随 |
| `-compact-tokens` | 96,000 | 单次请求估算超过该值就压缩历史（成本闸；不给则取窗口 80%） |
| `-tool-result-chars` | 6000 | 单条工具结果写入 memory 前的裁剪长度 |
| `-web-search` | `deepseek` | 服务端联网工具：`deepseek`（免费）或 `off` |
| `-dag` | false | 用 planner 拆任务、并行子 agent、汇总（super agent） |
| `-interactive` / `-i` | false | 进入交互式对话循环 |
| `-skills-dir` | `skills` | 项目级技能目录（相对工作目录，优先级最高） |
| `-skills-home` | `~/.ai_agent/skills` | 已安装技能的目录（软件内部目录，与 cwd 无关） |
| `-skills-install` | 空 | 安装技能（目录 / 归档 / URL / git；目录里有多个技能会整批导入），完成后退出 |
| `-skills-list` | false | 列出项目与安装目录下的技能，完成后退出 |
| `-skills-remove` | 空 | 按名字卸载已安装技能，完成后退出 |
| `-skills-force` | false | 安装时覆盖同名技能 |
| `-skills-status` | 空 | 安装后强制状态：`draft` / `validated` / `trusted` |
| `-skills-smoke` | 空 | 安装后用它作为参数跑冒烟，`draft` 通过则晋升 `validated` |
| `-mcp-dir` | `.mcp` | 项目级 MCP 配置目录（直接含 `<name>/server.json`），优先级最高 |
| `-mcp-home` | `~/.ai_agent/mcp` | 已安装 MCP 的根目录（配置在 `servers/` 下） |
| `-mcp-install` | 空 | 从目录 / `.json` 安装 MCP 服务器，完成后退出 |
| `-mcp-add` | 空 | 用内联 JSON 注册 MCP 服务器，完成后退出 |
| `-mcp-list` | false | 列出配置过的 MCP 服务器，完成后退出 |
| `-mcp-test` | false | 真的拉起每个服务器并列出工具，完成后退出 |
| `-mcp-remove` | 空 | 按名字卸载 MCP 服务器，完成后退出 |
| `-mcp-force` | false | 安装时覆盖同名服务器 |
| `-auto` | false | 自动放行低风险可回滚动作；删除 / 执行 / 网络 / 写软件目录仍需确认 |
| `-policy` | 空 | 策略文件路径（默认 `~/.ai_agent/policy.json`）：allow / deny / ask 规则 |
| `-sandbox` | 空（local） | 命令沙箱后端：`local` 或 `namespaces`（详见「命令沙箱」） |
| `-sandbox-network` | false | 仅 `namespaces`：保留宿主网络，默认是断网的空 netns |
| `-approvals-list` | false | 列出已授予的授权（会话 + 持久），完成后退出 |
| `-approvals-revoke` | 空 | 按 key / 工具名 / 目标路径撤销授权，完成后退出 |
| `-verbose` | false | 在 trace 之上叠加原始事件行，并把 logx 升到 Debug（调试用） |
| `-quiet` | false | 关闭每步 trace（脚本 / CI 用） |
| `-color` | `auto` | 终端颜色：`auto`（按 TTY / NO_COLOR）/ `always` / `never` |

---

## 终端输出（工具调用）

默认只在**工具调用前后各打一行**到 stderr（stdout 只留最终回答与汇总，管道不受污染）：

```
→ list {"path":"."}
← list ok 17B 0ms
→ write {"content":"hello harness\n","path":"hello.txt"}
← write ok 26B 0ms
→ exec {"command":"go test ./..."}
← exec ERROR 143B 412ms
  go: cannot find main module: go.mod file not found
```

| 符号 | 含义 |
| --- | --- |
| `→ tool {args}` | 调用前：工具名与参数（压成单行，超 110 字符截断） |
| `← tool ok 1.2KB 12ms` | 返回后：状态、输出字节、耗时；`clipped` / `truncated` 会标出来 |
| `← tool ERROR …` + 缩进行 | 失败时额外回显错误首行（只一行，不刷屏） |
| `? approval allow/deny tool=… by=…` | 授权决策与来源（policy / grant / auto / human），只有需要授权的动作才出现 |
| `[agent-id]` 前缀 | 子 agent（DAG / spawn）的调用 |

大模型调用本身不打印——每步都打会把真正关心的"agent 动了什么"淹没；
需要看 `llm.request` / `llm.response` 原文时用 `-verbose`（原始事件行）。
`-quiet` 关闭这一层；颜色随 `-color`，`NO_COLOR=1` 或重定向到管道时自动变纯文本。

---

## 重放评测（改 prompt / 循环后量化对比）

评测不调模型：先把一次真实 run **录下来**（含模型原文），之后用录像重放。
模型输出固定，diff 就只反映代码改动。

```bash
# 录制（llm.response 会带上 assistant 原文，事件文件会变大）
bin/harness -task "..." -record

# 建用例 + 生成金标准
mkdir -p cases/my-case && cp var/runs/<runID>/events.jsonl cases/my-case/
printf '{"name":"my-case","task":"..."}\n' > cases/my-case/case.json
bin/harness -eval ./cases -eval-update

# 回归检查（有 diff 时退出码 1，可挂 CI）
bin/harness -eval ./cases
```

```text
PASS fake-smoke               steps=3 tools=3 tokens=480 cache=0%
FAIL write-then-patch         1 difference(s)
     steps          want=6            got=3            differs by 3 (tolerance 0)
```

比对项：步数、**工具名序列 + 参数**、total tokens（只拦变贵）、缓存命中率（拦下降）、
run 级错误、结束原因、是否发生压缩。容差写在 `cases/<name>/case.json`，
用例目录结构见 [cases/README.md](cases/README.md)，完整方案（含缺口与路线图）见
[docs/eval-plan.md](docs/eval-plan.md)。

实现要点：

- 重放在**临时工作区**里跑，用例目录的 `seed/` 提供初始文件，不碰真实项目；
- 回放轮次用尽会直接报错——"循环比录制时多走了步"本身就是一处行为变化，不该被静默吞掉；
- 只有开了 `-record` 的 run 才能重放（默认不记模型原文，避免日志随文件内容膨胀）。

---

## 日志与输出通道

三条通道各管一件事，互不干扰：

| 通道 | 内容 | 关掉的方式 |
| --- | --- | --- |
| **stdout** | 最终回答、任务汇总、本地命令输出（`-skills-list` / `-approvals-list` 等） | 不可关；管道里只拿这些 |
| **stderr** | ① 工具前后两行 trace；② `logx` 日志（默认 Info）；③ 交互确认提示与错误 | trace 用 `-quiet`；日志用 `2>/dev/null` |
| **文件**（`-data-dir`，默认 `var/`） | `logs/app.log`（人读，100MB × 7 轮转）、`logs/app.jsonl`（结构化镜像）、`logs/calls.jsonl`（每步 llm / tool / approval）、`runs/<runID>/events.jsonl`（事实源）、`messages.jsonl`（消息流水，只追加）+ `messages.jsonl.folds`、`blobs/<sha256>.txt`（超大工具结果） | 日志文件总在写，不受 `-quiet` 影响 |
| **Langfuse**（可选，默认关闭） | 把事件流投影成 OTLP 调用树：run → LLM generation → tool / approval，按 `session.id`（daemon 的 `thread_id`）筛选 | `telemetry.enabled` / `-langfuse` / `LANGFUSE_ENABLED` |

几个容易踩的点：

- **`-quiet` 只关 trace，不关 `logx`**：启动时那十来行（`terminal:` / `file scopes:` / `capabilities:` 等）
  仍会打到 stderr。要完全安静的 stderr 用 `2>/dev/null`，日志依旧落在 `app.log`，事后能查。
- **`-verbose` 是加不是替**：在 trace 之上再打原始事件行（`event seq=… kind=…`），并把 `logx` 升到 Debug；
  它不会关掉工具两行，也不会只留日志。
- **颜色只影响终端**：`app.log` / `calls.jsonl` 永远是纯文本；`NO_COLOR=1` 或重定向到管道时 stderr 自动去色，
  所以 `grep`/`awk` 处理 stderr 不需要先剥 ANSI。
- **只想要工具那两行**：`NO_COLOR=1 ... 2>&1 >/dev/null | grep -E '^(→|←)'`。

### Langfuse trace 导出（可选）

`telemetry.enabled=true`（或 `-langfuse` / `LANGFUSE_ENABLED=1`）时，把同一套事件投影成 Langfuse 调用树：
run → LLM `generation`（模型 / token / 缓存命中）→ `tool`（参数与结果预览）→ `approval` 事件。
daemon 用 `thread_id` 作为 `langfuse.session.id`，CLI 用 `run_id`；凭据按正则脱敏，默认只传 ≤2048 字符预览。
Langfuse 连不上只警告一次，不阻断 run；本地部署见 [deploy/langfuse/README.md](deploy/langfuse/README.md)。

---

## 交互模式

```bash
export PATH="$PATH:/usr/local/go/bin"
cd /mnt/d/workspace/project/go/src/github.com/zouyilin0911/agent-harness
go run ./cmd/harness -interactive -dir var/sandboxes/chat
```

进去后直接敲任务，回车交给 agent；会话历史在整个交互期间保留（memory 持续累积）：

```
interactive agent (workdir=... model=deepseek-v4.1-flash)
> 列出当前目录有什么
...（agent 输出）...
> 写一个 hello.go 打印 hello
...（agent 输出）...
> /exit
bye
```

内置命令：`/help`、`/exit`（会二次确认）、`/quit`。空行跳过。

每轮结束都会回显一行当前上下文使用量，例如
`[context 354/120000 tokens (0.3%) | cumulative 480]`——左边是**本次请求**装了多少，
右边是整轮 run **累计**花掉多少。非交互模式同样会在总结里打印 `context: ...`。

终端输出默认着色（工具调用青 / LLM 蓝 / 错误整行红 / 警告整行黄 / 调试灰 / 次要信息暗）。
自动判定顺序：真实 TTY → 开；`wsl.exe`、Git Bash、IDE 终端把输出包成管道时，用 `TERM` 兜底；
`NO_COLOR` / `FORCE_COLOR=1` / `-color=always|never` 可显式覆盖。启动时会打一行
`terminal: enabled=true stdout_tty=... TERM=...`，排查"为什么没颜色"先看它。
着色只作用于 stderr/stdout，`app.log` 与 `calls.jsonl` 永远是纯文本。

> 上下文满了会自动压缩：单次请求估算达到 `compact_at_tokens`（默认窗口 80%）就把最老的一段历史
> **折叠**成一条摘要。原始消息一条不删（`messages.jsonl` 仍是完整流水），`Messages()` 读时投影成
> 「摘要 + 未折叠部分」，折叠记录写在 `messages.jsonl.folds`。压缩不就地改写旧消息——前缀缓存是
> 字节匹配，改写会让命中点永久前移；折叠只影响这一次的请求前缀，之后保持稳定。
> 命中率与断裂检测见 [docs/cache-hit-rate-plan.md](docs/cache-hit-rate-plan.md)。

---

## 联网搜索（DeepSeek 服务端工具，免费）

`-web-search deepseek`（默认）会在每次请求里声明两个**服务端工具**：

```json
"tools": [
  {"type": "deepseek_web_search", "name": "deepseek_web_search"},
  {"type": "deepseek_read_url",  "name": "deepseek_read_url"}
]
```

模型自己决定要不要搜、要不要打开页面，客户端不参与执行。**工具调用本身不计费**
（2026-11-18 12:00 起，DeepSeek 模型触发的服务端搜索/抓取只按 token 计费）；
注意这只是免掉工具费——抓回来的正文仍然进上下文、按 token 计费。

对比：代码里直连 `POST /v1/tools/search` 是另一条计费路径，仍按每千次成功请求收费。
这也是为什么 web_search 做在 provider 层而不是 skill 层。

多轮时 `server_tool_calls` / `annotations` / `reasoning_content` 会被原样回传，
否则之前读过的网页不再进入上下文。网关若返回 400（不认识服务端工具），
会自动去掉该声明重试一次并永久降级，不会把 run 拖死。

`-web-search off` 可关闭。

---

## 目录约定（代码 / 运行时 / 调试 严格分开）

```
cmd/ internal/ scripts/ docs/ fixtures/   ← 代码与文档（入 git）

runlog/ai-agent/                          ← 默认根（仓库内，Windows / WSL 通用）
├─ memory/                                ← 长期记忆真源：人可改，可 diff
│  ├─ index.md                            ← 可选的人工目录，注入时优先
│  ├─ user/                               ← 跨项目事实，一个事实一个 MD 文件
│  ├─ project/                            ← 本仓库约定/架构决策
│  └─ session/<runID>/candidates.md       ← agent 唯一可写的长期层（候选，不注入）
└─ var/                                   ← 运行时数据（派生，可整删）
   ├─ runs/<runID>/events.jsonl           ← 事件日志：唯一事实源，可回放
   ├─ runs/<runID>/messages.jsonl         ← 会话记忆：本次会话消息流
   ├─ runs/<runID>/messages.jsonl.folds   ← 折叠记录 {after, digest}（只追加，读时投影用）
   ├─ index/                              ← 长期记忆派生索引（删掉可重建）
   │  ├─ manifest.json                    ← stat + sha256，增量依据
   │  ├─ postings.json                    ← 倒排索引
   │  └─ vectors.json                     ← 64 维哈希词向量
   └─ logs/app.log · app.jsonl            ← zlog 人读日志 + 结构化镜像
      logs/calls.jsonl                    ← 调用日志：每个 llm/tool 调用一行

tmp/                                      ← 调试产物（gitignore）
references/                               ← 上游源码副本（gitignore，175MB）
```

规则：`-data-dir` 与 `-memory-dir` 不得互相包含，也不得指向 `internal/`（启动时会拒绝）。
记忆是真源、运行时数据是派生，两者物理隔离。`memory/user` 与 `memory/project` 入库，
`var/` 与 `memory/session/` 在 .gitignore 里。

在 WSL 中直接用仓库里的脚本即可（相对路径自动解析到 `/mnt/d/.../runlog/ai-agent/`）：

```bash
bash scripts/run-wsl.sh -interactive     # WSL 终端里执行
bash scripts/run-wsl.sh -reindex
bash scripts/run-wsl.sh -fake -task "list files and finish"
```

> 派生索引用纯 Go 的倒排 + 哈希向量实现（当前 go.mod 零第三方依赖、无 CGO）。
> 若将来要换 sqlite FTS5 / sqlite-vec，只需替换 `internal/memory/index.go` 的内部实现，
> `Rebuild` / `Recall` 接口不变，MD 真源不受影响。

---

## 事件类型

| Kind | 含义 |
| --- | --- |
| `run.started` | 一次 run 开始（task / model / 预算） |
| `llm.request` | 即将调用模型（步号、消息数、工具数、估算 token） |
| `llm.response` | 模型返回（内容长度、tool_calls 数、usage、累计 token） |
| `tool.call` | 工具调用（名字、参数、call_id） |
| `tool.result` | 工具结果（内容、是否错误、是否截断、是否入库前裁剪） |
| `memory.compacted` | 历史被折叠（丢弃条数、压缩前后 token、`mode=fold / rewrite`） |
| `run.finished` | 正常结束（含摘要与统计） |
| `run.error` | 异常结束（超步数 / 卡死 / 取消 / 超预算 / 超上下文） |

`seq` 在同一个 run 内从 1 连续递增，`event.Replay` 会校验连续性。

---

## 包结构

| 包 | 职责 |
| --- | --- |
| `internal/schema` | 公共数据结构：Message / ToolCall / ToolResult / Event / Usage |
| `internal/event` | 事件总线、JSONL 落盘、回放校验 |
| `internal/logx` | 包本地 `zlog`：ctx 多键、双写、100MB×7 轮转 |
| `internal/llm` | Provider 接口 + OpenAI 兼容实现 + FakeProvider |
| `internal/loop` | ReAct 循环：工具分发、卡死检测、预算、取消 |
| `internal/memory` | 消息存储（内存 / JSONL） |
| `internal/sandbox` | 命令执行：白名单、元字符拦截、超时、进程组强杀 |
| `internal/tools` | 工具契约（Tool / Registry / Result）+ 内置工具 + 路径作用域（Scopes）；不依赖上层包 |
| `internal/policy` | 风险校验（Risk / Assessment 三态）与授权链（Authorizer / Engine / GrantStore） |
| `internal/capability` | 能力提供方契约（`Provider`）：统一「工具 + prompt 段 + 关闭」，技能与 MCP 各实现一份 |
| `internal/skills` | 技能加载 / 安装 / `read_skill`：一个目录 = `tool.json` + 脚本 + `SKILL.md`（能力提供方） |
| `internal/mcp` | MCP 客户端：`server.json` 配置、stdio JSON-RPC、`tools/list` → 工具适配（能力提供方） |
| `cmd/harness` | 命令行入口 |

---

## 内置工具

工具名刻意用**单字动词**（`read` / `write` / `edit` / `list` / `search` / `move` / `delete` / `exec`）：
这类名字在训练数据里出现得多，模型调用时更少出现"名字抄错、参数拼错"。
2026-11-26 之前叫 `read_file` / `write_file` / `list_dir` / `rename_file` / `delete_file`。

| 工具 | 作用 | 约束 |
| --- | --- | --- |
| `read` | 读文本文件，可按行分页 | `offset` / `limit`（1 基行号，默认 2000 行）；超 1 MiB 截断 |
| `list` | 列目录，一行一个 `name size mode` | 目录以 `/` 结尾 |
| `search` | 按正则搜索文件内容，返回 `path:line: text` | 跳过 `.git` / 二进制 / >1 MiB；结果上限 200 |
| `read_blob` | 按 id 回读被外置的大工具结果 | 超 `-tool-result-chars` 的结果自动落 `runs/<runID>/blobs/` |
| `write` | 新建或覆盖文件，自动建父目录 | 写软件运行目录需确认 |
| `edit` | 按 `old_string` → `new_string` 定点替换 | 要求唯一命中；`replace_all` 才能全替换 |
| `move` | 移动 / 重命名 | 软件目录内移动需确认 |
| `delete` | 删除文件或空目录 | 需确认；拒 symlink / 递归删除 |
| `exec` | 执行单条命令 | 白名单 + 超时；执行本轮写出的程序、网络出站需确认 |
| `finish` | 结束并给出摘要 | 每轮必须以它收尾 |
| `read_skill` | 按名字读 `SKILL.md` | 有已加载技能时才注册 |
| `memory_note` / `memory_recall` | 写候选记忆 / 按关键词召回 | 只能写 `session/<run>/candidates.md` |
| `spawn_agent` | 派生隔离子 agent | 预算对半切，工具集去掉自身 |
| `create_tool` | 现场学一个新工具 | 仅 `-learn` 时注册 |

MCP 工具统一是 `mcp_<server>_<tool>`，与前缀隔离，不会和内置名冲突。

## 命令沙箱（隔离后端）

`exec` 与 learned tool 都经同一个 runner 执行，由 `sandbox.backend` 选择后端：

| 后端 | 隔离内容 | 代价 | 适用 |
| --- | --- | --- | --- |
| `local`（默认） | **无隔离**：白名单 + 元字符拦截 + 超时 + 进程组强杀 | 0 | 本机自用、调试；行为与以前完全一致 |
| `namespaces` | Linux user/mount/PID/net 命名空间：**断网**（只有 lo）、看不到宿主进程、敏感路径用空 tmpfs 盖住、超时后整组强杀 | 依赖内核允许非特权 user namespace（WSL 可用） | 要跑不完全可信的命令时 |
| `microsandbox` | **microVM**（独立内核，硬件虚拟化边界）：宿主只挂工作区进去，其余文件系统/进程/网络都不共享 | 需要 `/dev/kvm` 可读写、`-tags microvm` 重编、runtime 与镜像能下载 | 跑不可信代码 |

```bash
harness -interactive -dir var/sandboxes/chat -sandbox namespaces
harness -sandbox namespaces -sandbox-network   # 保留宿主网络（默认是空 netns）
```

配置文件对应：

```json
{
  "sandbox": {
    "backend": "namespaces",
    "network": false,
    "mask_paths": ["/srv/other-project"],
    "fallback_local": true
  }
}
```

`mask_paths` 为空数组表示"用默认遮罩"（不提供"全部关闭"的开关，避免静默削弱隔离）。

默认遮罩（只遮敏感项，**不遮整个 `/home`**——工作区和 go 缓存都在里面）：
`~/.ssh` `~/.aws` `~/.gnupg` `~/.docker` `~/.kube` `~/.netrc` `~/.npmrc`、
`/root`、`/mnt`、`/media`、docker socket、`/dev/kvm`。

### microVM 档（可选）

```bash
# 1) 让当前用户能用 kvm（一次性；新会话生效）
wsl -u root -e usermod -aG kvm "$USER"

# 2) 带 tag 重编（SDK 用 cgo，默认构建不引入）
CGO_ENABLED=1 go build -tags microvm -o bin/harness ./cmd/harness

# 3) 跑（镜像里必须有你要放行的命令；alpine 只有 busybox，没有 go/git）
bin/harness -interactive -dir var/sandboxes/chat \
  -sandbox microsandbox \
  -sandbox-image docker.m.daocloud.io/library/alpine:3.19 \
  -sandbox-msb /opt/msb/msb-linux-x86_64 \
  -sandbox-libkrunfw /opt/msb/libkrunfw-linux-x86_64.so
```

首次运行要两样东西，都是**可绕开直连**的：

| 要什么 | 从哪来 | 国内网络怎么做 |
| --- | --- | --- |
| guest 镜像 | 容器 registry | 直接给镜像加 registry 镜像前缀：`docker.m.daocloud.io/library/alpine:3.19`（实测可用） |
| runtime（`msb` + `libkrunfw`） | GitHub Releases | 用 release 镜像站下两个文件，再用 `-sandbox-msb/-sandbox-libkrunfw` 指过去（实测可用） |

runtime 一次性准备（约 85MB，校验通过再使用）——有脚本，也可以手动：

```bash
bash scripts/msb-runtime.sh /opt/msb   # 下载 + sha256 校验 + 打印可直接用的参数

# 等价的手动步骤：
V=0.8.3
BASE=https://gh-proxy.com/https://github.com/superradcompany/microsandbox/releases/download/v$V
mkdir -p /opt/msb && cd /opt/msb
curl -fL -O $BASE/msb-linux-x86_64
curl -fL -O $BASE/libkrunfw-linux-x86_64.so
curl -fL -O $BASE/checksums.sha256
sha256sum -c <(grep -E 'msb-linux-x86_64|libkrunfw-linux-x86_64' checksums.sha256)
chmod +x msb-linux-x86_64 && ./msb-linux-x86_64 --version   # msb 0.8.3
```

镜像源与 release 镜像站都不是"随便填"：前者必须是 HTTP(S) registry（`docker.m.daocloud.io`
实测返回 401 challenge，属正常），后者要能透传 GitHub 的 `releases/download` 路径
（`gh-proxy.com` 实测 200，`ghfast.top` 对 GitHub 页面 403）。**Docker 镜像代理解决不了
runtime**：`msb`/`libkrunfw` 是 GitHub release 资产，不在 registry 里。

也可以直连：不配 `-sandbox-msb/-sandbox-libkrunfw` 且 `sandbox.install_runtime=true` 时，
SDK 会自己从 GitHub 下 runtime、从 Docker Hub 拉镜像——网络通就不用管上面这些。

实测（本机 WSL，v0.8.3 + alpine:3.19）：

| 指标 | 值 |
| --- | --- |
| 冷启动（拉镜像 + boot） | ~41s |
| 热启动（镜像已缓存） | <1s |
| VM 内 `uname -a` | `6.12.118 ... x86_64`（独立内核，与宿主不同） |
| 工作区挂载 | 宿主写入在 VM 可见，VM 里 `touch` 的文件回写宿主 |
| 出网 | `net-blocked`（`DefaultEgress=deny`） |
| 宿主 `/etc/passwd` | VM 内看不到宿主用户表 |

三条实现约束值得记住：

1. **工作区优先**：遮罩路径若是工作区的祖先（比如工作区就在 `/mnt/d/...`），该项自动让路，
   否则 `chdir` 进去就是空 tmpfs。
2. **回退要出声**：`fallback_local`（默认 true）在 user namespace 不可用时回退 `local`，
   但会打 Warn 并在启动日志写明 `backend=local (fallback: …)`，不允许静默降级。
3. **microVM 是可选构建**：SDK 走 cgo，默认构建保持纯 Go；未编入时选 `-sandbox microsandbox`
   会回退 `local` 并明确报 `fallback: microvm unavailable`（`fallback_local=false` 可改成硬失败）。
   配置错误（没给镜像）永远是硬失败，不参与回退。

## 安全边界（v0 的已知限制）

- 默认后端的沙箱是**本机进程 + 白名单 + 元字符拦截**，不是容器隔离；需要隔离请显式开 `-sandbox namespaces`。
- 命令只允许单条简单命令（禁止 `; & | < > $ \` ( ) { }` 与换行），需要写文件请用 `write`。
- 文件工具限制在**工作区 + 软件运行目录**内：相对路径只在工作区解析，绝对路径必须落在某个放行目录里，
  `..` 与符号链接逃逸会被拒绝。放行目录与写权限：

  | 范围 | 权限 | 说明 |
  | --- | --- | --- |
  | 工作区（`-dir`） | 读写 | 相对路径的基准，行为与以前一致 |
  | `~/.ai_agent/skills` | 读写 + 敏感 | 新增文件直接放行；**覆盖已有文件 / 移动 / 删除要人工确认** |
  | 记忆目录 | 读写 + 敏感 | 同上（agent 可以整理自己的记忆 MD） |
  | 数据目录（日志 / 事件） | 只读 | 不让 agent 篡改自己的审计轨迹 |

  范围外的路径一律拒绝，错误信息里会列出当前可用目录。
- **授权链**（`internal/policy`）：有副作用的动作统一走
  `策略 → 已授权 → 自动（`-auto`）→ 人工确认`，工具只调 `authorize`，不自己拼提示语。
  - **风险校验**先决定"能不能做"：越界 / symlink / 写只读目录 → 直接拒绝；
    覆盖、移动、删除、执行自写程序、写软件目录 → 标记风险等级交给授权层。
  - 交互确认支持四档：`y` 只这次、`s` 本会话、`a` 永久（写入 `~/.ai_agent/approvals.json`，30 天过期）、其它一律拒绝；
    持久授权用 `-approvals-list` / `-approvals-revoke <key|tool|target>` 管理。
  - **`-auto` 的边界**：只放行低风险，以及"中风险 + 工作区内 + 可回滚"的动作；
    删除、执行、写软件目录仍然要人点头；非交互且没开 `-auto` 时**一律拒绝**（fail closed）。
  - 被拒绝过的路径在**整个会话内持续有效**：agent 再请求时直接挡掉且不再弹确认，
    不会每轮拿同一个文件来烦用户；只有用户自己明确再次提到该路径才恢复询问。
  - 每次决策写 `calls.jsonl`（`kind: approval.decision`，含 tool / category / level / scope /
    targets / allow / grant / decided_by），可按 run 复盘"谁批的、批了什么"。
- **运行 agent 自己写出的程序需要确认**：本轮经 `write` 写出的文件，若被执行命令引用
  （`go run wxcheck/main.go`、`go run ./wxcheck` 等），走同一条授权链（`category=exec`）；
  非交互 run 没有确认通道时一律拒绝。拒绝后同轮不再重试，下一轮需重新写出并重新确认。
- `zlog.Fatal` 在整个 harness 内禁用（它会 `os.Exit(1)`）。

---

### 策略文件（policy.json）

授权链最前面是**静态策略**，来自 `~/.ai_agent/policy.json`（可用 `-policy` 指定）。
先匹配者生效，字段省略即通配：

```json
{
  "rules": [
    {"tool": "delete", "effect": "deny"},
    {"category": "network", "effect": "allow"},
    {"scope": "workspace", "effect": "ask"}
  ]
}
```

- `effect` 只能是 `allow` / `deny` / `ask`；`ask` 表示继续走后面的环节（已授权 → 自动 → 人工）
- 文件不存在 = 没有规则（正常启动）；JSON 非法或 effect 写错会**直接启动失败**，不静默忽略
- **网络出站**默认按 high 风险要人确认：`git clone/fetch/pull/push`、`go get`、`go mod download`，
  以及白名单里可能出现的 `curl` / `wget` / `ssh` 等；长期放行就写
  `{"category": "network", "effect": "allow"}`，或用 `-auto` 之外的人工 `a` 档授权

---

## 自学习工具（PoC）

`skills/<name>/` 下有 `tool.json` + 脚本就是"一个学到的工具"，启动时自动加载（只加载 `validated` / `trusted`）：

```bash
go run ./cmd/harness -fake -task "..." -learn     # -learn 才会暴露 create_tool
```

- 参数**通过 stdin JSON** 传给脚本，入口走 argv（不经 shell），所以不存在拼接注入；
- `create_tool` 写文件 → 静态检查 → 用 `sample_args` 冒烟 → 通过才标 `validated`；
- `draft` 状态的工具**不会**出现在模型可见的工具列表里。

### 安装外部技能

技能可以装进**软件自己的目录**，与当前工作目录无关：默认 `~/.ai_agent/skills`
（`AI_AGENT_HOME` 可整体改根，配置项 `harness.skills_home` / 参数 `-skills-home` 亦可）。

```bash
# 单个技能：本地目录 / zip / tar.gz / http(s) 归档 / git 仓库都支持
go run ./cmd/harness -skills-install ./vendor/skills/word_count
go run ./cmd/harness -skills-install ./dist/word_count.tar.gz -skills-force
go run ./cmd/harness -skills-install https://example.com/skills/pdf_ocr.zip
go run ./cmd/harness -skills-install git+https://github.com/me/my-skill.git

# 文件夹导入：目录里有多少个技能就装多少个，逐个报告，坏的只跳过自己
go run ./cmd/harness -skills-install ./vendor/skills
go run ./cmd/harness -skills-install ./dist/skills-pack.tar.gz

go run ./cmd/harness -skills-list                 # 项目目录 + 安装目录，标注 loaded/hidden/doc
go run ./cmd/harness -skills-remove word_count    # 卸载（只删含 tool.json 的技能目录）
```

- **加载顺序**：项目 `skills/`（开发期覆盖）→ `~/.ai_agent/skills`（已安装），同名技能先到先得，被遮蔽的会记日志；
- **文件夹导入**：递归两层找 `tool.json`，隐藏目录与 `node_modules` 跳过；单个技能失败不影响整批，
  退出码为 1 便于脚本判断；`-skills-force` 才会覆盖同名技能；
- **装了就能用**：启动时加载到的技能会进 system prompt 的技能索引，并注册 `read_skill`
  让模型按名字读 `SKILL.md`（文件工具虽然放行了技能目录，但按名字定位比让模型拼绝对路径稳）；
- **安装是原子的**：先落 `.staging/` 再 rename，失败不留半成品；覆盖前把旧目录挪走，失败自动还原；
- **安全**：包内绝对路径 / `..` / 符号链接一律拒绝，限制 2000 文件与 64MB（防 zip 炸弹）；
  git clone 禁用交互式凭据提示，远程请求有超时与大小上限；
- **默认可见，但升级仍要人点头**：`tool.json` 没写 `status` 时，人工安装按 `validated` 处理
  （否则装完是 `draft`，模型看不见）；清单里写了 `draft` 就尊重原作者，用 `-skills-status validated`
  或 `-skills-smoke '<json>'` 冒烟后晋升；
- 每个技能目录会写一个 `.install.json`，记录来源、时间与冒烟结果。

设计与"自己更新工具"的版本化方案见 [docs/self-learning-tools.md](docs/self-learning-tools.md)。

---

## MCP 服务器（客户端）

只当**客户端**：启动时拉起 `server.json` 里配置的本地进程，握手后把 `tools/list` 注册成工具，
命名 `mcp_<server>_<tool>`（例如 `mcp_demo_greet`）。单个服务器起不来只记日志，不影响整个 run。

```bash
# 1) 最省事：内联 JSON 注册（npx/uvx 这类没有本地文件的服务器）
go run ./cmd/harness -mcp-add '{"name":"fs","description":"filesystem tools","command":"npx","args":["-y","@modelcontextprotocol/server-filesystem","."]}'

# 2) 从目录 / 单个 .json 安装；目录里有多个服务器就整批导入
go run ./cmd/harness -mcp-install ./vendor/mcp/fs-server
go run ./cmd/harness -mcp-install ./vendor/mcp          # 批量
go run ./cmd/harness -mcp-add '<json>' -mcp-force       # 覆盖同名

# 3) 看清状态：list 只读配置，test 会真的拉起进程并列出工具
go run ./cmd/harness -mcp-list
go run ./cmd/harness -mcp-test
go run ./cmd/harness -mcp-remove fs
```

`server.json`（装到 `~/.ai_agent/mcp/servers/<name>/server.json`，或项目 `.mcp/<name>/server.json`）：

```json
{
  "name": "fs",
  "description": "filesystem tools for the workspace",
  "command": "npx",
  "args": ["-y", "@modelcontextprotocol/server-filesystem", "."],
  "env": { "LOG_LEVEL": "warn" },
  "timeout_seconds": 20,
  "enabled": true,
  "require_approval": false
}
```

- **加载顺序**：项目 `.mcp/`（`-mcp-dir`）→ `~/.ai_agent/mcp/servers/`，同名先到先得；
- **工具形状**：参数 schema 用服务器给的 `inputSchema`（缺 `type` 时补 `object`），
  返回内容把 `text` 拼起来，图片等二进制只留占位符，超过 8KB 截断；
- **超时**：单次请求默认 15s（`timeout_seconds` 可调，上限 120s），超时/进程崩溃都会转成工具错误；
- **授权**：默认信任已装服务器（安装即授权），每次调用不弹确认；把 `require_approval` 设为 `true`
  后，该服务器的**每次工具调用**都走授权链（`category=mcp-call`，high），支持 `y/s/a`
  与 `-approvals-list` / `-approvals-revoke`，`-auto` 不会自动放行这类调用。
- **安全**：`command` 会被直接 `exec`，装一个服务器等于信任它的代码——所以只能人工 CLI 安装，
  run 中不会自动装；`enabled: false` 可先登记不启动。stdio 传输，远程 HTTP/SSE 尚未实现。

配置格式与取舍见 [docs/mcp.md](docs/mcp.md)。

---

## 下一步（B 档，尚未实现）

1. 断点恢复：事件回放 + checkpoint
2. 沙箱切 microsandbox / Docker
3. 可观测：Langfuse（OTLP）接入
4. 交互模式彩色输出（工具=青色 / LLM=蓝 / 错误=红 / reasoning=灰）
5. 蒸馏器：把 `session/*/candidates.md` 审阅后提炼进 `user/` / `project/`（目前靠人工编辑 MD）

---

## 许可

本项目采用 **MIT License**，详见 [LICENSE](LICENSE)。

上游参考项目（OpenHands / Gemini CLI / OpenManus）的许可证见 `references/` 与各调研文档。
