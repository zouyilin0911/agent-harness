# ai_agent — Go Agent Harness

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
tool calls: list_dir, write_file, finish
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
    "compact_at_tokens": 40000,
    "compact_keep_recent": 10,
    "tool_result_chars": 6000,
    "data_dir": "runlog/ai-agent/var",
    "memory_dir": "runlog/ai-agent/memory",
    "memory_budget_chars": 6000,
    "skills_dir": "skills"
  }
}
```

> **两个预算别混用**：`max_tokens` 是整轮 run 的**累计**成本闸（每一步都要重发全量历史，
> 累计用量通常是单次上下文的十几倍）；`context_limit` 才是**单次请求**的上下文闸，
> 达到 `compact_at_tokens`（默认 40K）时会自动压缩历史。详见
> [docs/token-budget.md](docs/token-budget.md)。

### 方式二：环境变量

```bash
export LLM_BASE_URL=https://api.deepseek.com/v1
export LLM_API_KEY=sk-xxx
export LLM_MODEL=deepseek-chat
```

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
| `-context-limit` | 120000 | **单次请求**上下文估算上限（模型窗口闸，超了直接报错） |
| `-compact-tokens` | 40000 | 单次请求估算超过该值就压缩历史（成本闸） |
| `-tool-result-chars` | 6000 | 单条工具结果写入 memory 前的裁剪长度 |
| `-web-search` | `deepseek` | 服务端联网工具：`deepseek`（免费）或 `off` |
| `-dag` | false | 用 planner 拆任务、并行子 agent、汇总（super agent） |
| `-interactive` / `-i` | false | 进入交互式对话循环 |
| `-verbose` | false | 每步事件摘要打到 stderr |
| `-color` | `auto` | 终端颜色：`auto`（按 TTY / NO_COLOR）/ `always` / `never` |

---

## 交互模式

```bash
export PATH="$PATH:/usr/local/go/bin"
cd /mnt/d/workspace/project/go/src/github.com/zouyilin0911/ai_agent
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

终端输出默认按 TTY 着色（工具调用青 / LLM 蓝 / 错误红 / 思考灰 / 次要信息暗），
`NO_COLOR` 或 `-color=never` 可关闭；着色只作用于终端，`app.log` 与 `calls.jsonl` 永远是纯文本。

> 上下文满了会自动压缩：单次请求估算达到 `compact_at_tokens`（默认 40K）就丢弃最老的一段历史、
> 换成一条摘要，详见 [docs/token-budget.md](docs/token-budget.md)。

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
| `memory.compacted` | 历史被压缩（丢弃条数、压缩前后 token） |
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
| `internal/tools` | 工具注册表与内置工具（read_file / write_file / list_dir / rename_file / delete_file / exec / finish）；危险工具需 Approver |
| `cmd/harness` | 命令行入口 |

---

## 安全边界（v0 的已知限制）

- 沙箱是**本机进程 + 白名单 + 元字符拦截**，不是容器隔离。不可信代码不要交给它。
- 命令只允许单条简单命令（禁止 `; & | < > $ \` ( ) { }` 与换行），需要写文件请用 `write_file`。
- 文件工具限制在工作目录内，`..` 与绝对路径逃逸会被拒绝。
- **删除需要人工确认**：`delete_file` 只允许删 `-dir` 内的文件 / 空目录，拒绝 symlink 与递归删除；
  交互模式里弹 `delete xxx? [y/N]`，非交互 run 没有确认通道，**一律拒绝**（fail closed）。
  被拒绝过的路径在**整个会话内持续有效**：agent 再请求时直接挡掉且不再弹确认，
  不会每轮拿同一个文件来烦用户；只有用户自己明确再次提到该路径才恢复询问。
- **运行 agent 自己写出的程序需要确认**：本轮经 `write_file` 写出的文件，若被执行命令引用
  （`go run wxcheck/main.go`、`go run ./wxcheck` 等），会弹 `execute self-written program: ...? [y/N]`；
  非交互 run 没有确认通道时一律拒绝。拒绝后同轮不再重试，下一轮需重新写出并重新确认。
- `zlog.Fatal` 在整个 harness 内禁用（它会 `os.Exit(1)`）。

---

## 自学习工具（PoC）

`skills/<name>/` 下有 `tool.json` + 脚本就是"一个学到的工具"，启动时自动加载（只加载 `validated` / `trusted`）：

```bash
go run ./cmd/harness -fake -task "..." -learn     # -learn 才会暴露 create_tool
```

- 参数**通过 stdin JSON** 传给脚本，入口走 argv（不经 shell），所以不存在拼接注入；
- `create_tool` 写文件 → 静态检查 → 用 `sample_args` 冒烟 → 通过才标 `validated`；
- `draft` 状态的工具**不会**出现在模型可见的工具列表里。

设计与"自己更新工具"的版本化方案见 [docs/self-learning-tools.md](docs/self-learning-tools.md)。

---

## 下一步（B 档，尚未实现）

1. 断点恢复：事件回放 + checkpoint
2. 沙箱切 microsandbox / Docker
3. 可观测：Langfuse（OTLP）接入
4. 交互模式彩色输出（工具=青色 / LLM=蓝 / 错误=红 / reasoning=灰）
5. 蒸馏器：把 `session/*/candidates.md` 审阅后提炼进 `user/` / `project/`（目前靠人工编辑 MD）

---

## 许可

个人项目，未定。上游参考项目（OpenHands / Gemini CLI / OpenManus）的许可证见 `references/` 与各调研文档。
