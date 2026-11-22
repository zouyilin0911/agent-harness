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
    "timeout_seconds": 120
  },
  "harness": { "max_steps": 12, "max_tokens": 200000, "data_dir": "var", "skills_dir": "skills" }
}
```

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
| `-data-dir` | `var` | 运行时数据根目录（事件、日志） |
| `-max-steps` | 16 | 最大轮次 |
| `-max-tokens` | 500000 | token 预算 |
| `-dag` | false | 用 planner 拆任务、并行子 agent、汇总（super agent） |
| `-interactive` / `-i` | false | 进入交互式对话循环 |
| `-verbose` | false | 每步事件摘要打到 stderr |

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

内置命令：`/help`、`/exit`、`/quit`。空行跳过。`Ctrl+C` 或 `Ctrl+D` 退出。

> 已知限制：交互会话没有上下文压缩，多轮后 token 会一直涨（压缩是 B 档记忆那一项，尚未接）。

---

## 目录约定（代码 / 运行时 / 调试 严格分开）

```
cmd/ internal/ scripts/ docs/ fixtures/   ← 代码与文档（入 git）
memory/                                   ← 长期记忆（B 档落地，人可改，入 git）
var/                                      ← 运行时数据（gitignore，可整删）
├─ runs/<runID>/events.jsonl              ← 事件日志：唯一事实源，可回放
├─ runs/<runID>/messages.jsonl            ← 消息快照：便于人读
└─ logs/app.log · app.jsonl               ← zlog 人读日志 + 结构化镜像
tmp/                                      ← 调试产物（gitignore）
references/                               ← 上游源码副本（gitignore，175MB）
```

规则：`-data-dir` 不得指向 `internal/` 或 `memory/`（启动时会拒绝）。

---

## 事件类型

| Kind | 含义 |
| --- | --- |
| `run.started` | 一次 run 开始（task / model / 预算） |
| `llm.request` | 即将调用模型（步号、消息数、工具数） |
| `llm.response` | 模型返回（内容长度、tool_calls 数、usage） |
| `tool.call` | 工具调用（名字、参数、call_id） |
| `tool.result` | 工具结果（内容、是否错误、是否截断） |
| `context.condensed` | 上下文被压缩（B 档启用） |
| `run.finished` | 正常结束（含摘要与统计） |
| `run.error` | 异常结束（超步数 / 卡死 / 取消 / 超预算） |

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
| `internal/tools` | 工具注册表与内置工具（read_file / write_file / list_dir / exec / finish） |
| `cmd/harness` | 命令行入口 |

---

## 安全边界（v0 的已知限制）

- 沙箱是**本机进程 + 白名单 + 元字符拦截**，不是容器隔离。不可信代码不要交给它。
- 命令只允许单条简单命令（禁止 `; & | < > $ \` ( ) { }` 与换行），需要写文件请用 `write_file`。
- 文件工具限制在工作目录内，`..` 与绝对路径逃逸会被拒绝。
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

1. DAG 任务板：并行子 agent + 依赖 + fan-in（设计见架构文档第 7 章）
2. 记忆：Markdown 真源 + 派生索引
3. 上下文压缩与断点恢复
4. 沙箱切 microsandbox / Docker
5. 可观测：Langfuse（OTLP）接入

---

## 许可

个人项目，未定。上游参考项目（OpenHands / Gemini CLI / OpenManus）的许可证见 `references/` 与各调研文档。
