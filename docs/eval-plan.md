# 评测方案：回放驱动的回归评测

> 状态：P0 已落地（2026-12-01）。实现见 `internal/eval/`、`cmd/harness/eval_cmd.go`，
> 用例在 `cases/`，命令入口 `harness -eval ./cases`。
> 相关文档：[acceptance-tasks.md](acceptance-tasks.md)（人工验收）、
> [cache-hit-rate-plan.md](cache-hit-rate-plan.md)（缓存命中率）、[token-budget.md](token-budget.md)。

---

## 1. 目标与边界

改一个 prompt、调一次循环、换一种压缩策略之后，要能回答一个问题：

> **这次改动让 agent 变好还是变坏？**

评测集只负责这件事，且必须满足三条：

| 要求 | 含义 |
| --- | --- |
| 可重复 | 同一份代码跑两次结果一致；不一致只可能来自代码，不来自模型抽样 |
| 可归因 | 失败项能指到具体指标（步数 / 工具序列 / 产物 / 错误），不是"感觉变差了" |
| 不花钱 | 日常回归不调模型；真实模型调用只在"录制新用例"时发生一次 |

明确**不**负责：

- 模型能力评测（换模型后的效果对比）——重放把模型输出固定了，天然测不出；
- 人工验收（"任务是否真的完成"）——见 `acceptance-tasks.md` 的 C 档任务；
- 多轮交互/人在环场景——当前只覆盖单次任务执行。

---

## 2. 为什么是重放

三条候选路线的取舍：

| 方案 | 做法 | 问题 |
| --- | --- | --- |
| A 真跑对照 | 改动前后各跑一遍真实模型 | 模型每次输出不同，差异无法归因；每次都要 token 预算；无法进 CI |
| **B 录制重放** | 把模型输出录下来，之后固定回放 | 无法发现"模型本来能做到但被 prompt 改坏了"这类变化——但这不是回归，是能力问题 |
| C 纯静态断言 | 只对最终文件/命令结果断言 | 覆盖面窄；看不到"过程退化"（多绕三步才做完） |

选 **B**，并用**过程指标**（步数、工具序列、缓存、压缩）补上 C 的视野。

代价要说清：重放时模型输出是死的，所以评测**测不出"换个说法模型会不会更聪明"**。
这类问题只能靠真实 run（`docs/TODO.md` #16 的基线验证）回答。

---

## 3. 数据流

```
一次真实 run（-record）
        │  事件流 events.jsonl（llm.request/response、tool.call/result、memory.compacted…）
        ▼
   录制层：llm.response 里带上 assistant 原文 + usage
        │
        ▼
   指标层：TraceFromEvents → Trace（步数/工具/用量/缓存/错误/结束原因）
        │                                  │
        │ 首次：-eval -eval-update          │ 日常：-eval
        ▼                                  ▼
   金标准 golden.json  ──────►  重放（相同任务 + 固定模型输出）
                                          │
                                          ▼
                                 Compare(golden, replay, tolerance)
                                          │
                                    PASS / SKIP / FAIL（退出码 0/0/1）
```

关键设计：**录制与重放共用同一个 `TraceFromEvents`**。两套转换器一定会漂移，
到时你分不清是代码退化还是统计口径变了。

---

## 4. 录制层

### 4.1 开关

`llm.response` 默认只记 `content_len` / `tool_calls` **计数**，不记模型原文——
因为 tool 参数里可能有整段文件内容，常态开启会把事件日志撑大几个量级。

```bash
bin/harness -task "..." -record        # 打开 loop.Options.RecordAssistant
```

开启后 `llm.response` 多一个字段：

```json
{
  "seq": 6,
  "kind": "llm.response",
  "data": {
    "step": 1,
    "usage": {"prompt_tokens": 1200, "completion_tokens": 40, "total_tokens": 1240, "cached_tokens": 1100},
    "tool_calls": 1,
    "content_len": 0,
    "assistant": {
      "role": "assistant",
      "tool_calls": [{"id": "c1", "name": "write", "arguments": {"path": "out.txt", "content": "hello"}}]
    },
    "cache_break": false
  }
}
```

### 4.2 敏感信息（**尚未实现，必须先解决**）

`assistant.tool_calls.arguments` 与 `tool.result.content` 都是原文落盘。如果录制时
agent 读过 `.env`、`~/.ssh/config`、或者执行过带 token 的 curl，**这些内容会进
`cases/**/events.jsonl` 并被提交到仓库**。

建议的处理顺序：

1. 录制后先跑一遍脱敏：正则替换 `sk-[A-Za-z0-9]{16,}`、`hf_[A-Za-z0-9]{20,}`、
   `AKIA[0-9A-Z]{16}`、`gh[pousr]_[A-Za-z0-9]{30,}`、`-----BEGIN [A-Z ]+PRIVATE KEY-----` 块；
2. 脱敏会破坏"逐字重放"——写类工具的参数一旦被打码，重放出来的文件内容就变了；
   所以**脱敏只能对"只读用例"做**，对写类用例要在录制时就避开敏感路径；
3. 兜底：`cases/**/events.jsonl` 提交前人工过一遍 `git diff`，并在
   `.githooks/pre-commit` 加一条正则扫描（现状：无）。

在脱敏落地之前，**录制只允许在干净的沙箱工作区里进行**（`-dir var/sandboxes/rec`），
不要在工作区之外的真实目录录。

---

## 5. 指标层（Trace）

`Trace` 是一次 run 的可比对快照，字段与口径：

| 字段 | 来源 | 受 prompt 影响 | 抖动 | 说明 |
| --- | --- | --- | --- | --- |
| `steps` | `run.finished.steps` | 间接 | 低 | 循环实际走了几步 |
| `tools[]` | `tool.call` / `tool.result` | 间接 | 低 | 顺序、名称、参数（JSON 键序归一化）、是否报错 |
| `usage` | `run.finished.usage` | **否（照抄录制）** | 无 | 重放时固定，见下 |
| `context_tokens` | `run.finished.context_tokens` | **是** | 低 | 最后一次请求的上下文估算 |
| `cache_breaks` | `llm.response.cache_break` | 间接 | 中 | 前缀断裂次数 |
| `compacted` | `memory.compacted` 是否存在 | 间接 | 低 | 本次是否触发压缩 |
| `finish_reason` | `run.finished` | 间接 | 低 | finish / max steps / budget / llm error… |
| `errors[]` | `run.error` | 间接 | 低 | run 级错误（工具报错记在 `tools[].is_error`） |

### 5.1 为什么 `usage` 不能用来判断 prompt 变长

重放 provider 返回的是**录制时的 usage**（预算与压缩都依赖它，改写会让步数也漂），
所以 `total_tokens` 在重放里几乎是常数——它只能反映"轮次变少/压缩变了"。

要判断 prompt/system 自身变长了，看 `context_tokens`：它是 loop 按真实消息重算的。
但它**只在重放环境与录制时一致时才有意义**（同样的 system prompt、同样的工具集），
所以默认只观测不判定，用例里显式写 `"context_percent": 10` 才当回归拦。

---

## 6. 重放层

`Case.Run` 做的事：

1. 读 `events.jsonl` → `RecordedTurns`（要求每轮都有 `assistant`，否则报错并提示 `-record`）；
2. 建**临时工作区**，把 `seed/` 复制进去（用例的初始状态）；
3. 用内置工具集 + `sandbox.LocalRunner` 装配一个真实 loop（工具是真跑，不是 mock）；
4. `ReplayProvider` 按序喂模型输出；
5. 授权用 `policy.Engine{Auto: true}`——重放的是已经跑过的动作，不该弹窗；
6. 跑完把**内存事件**压成 `Trace`（与录制同一转换器）。

三条硬约束：

| 约束 | 原因 |
| --- | --- |
| 必须用临时工作区 | 写类用例会产出文件；写回用例目录会导致"第二次跑依赖第一次残留" |
| 轮次用尽即失败 | 说明循环比录制时多走了步，这本身就是行为变化，不能静默返回空回复 |
| 不碰网络与真实目录 | 重放要可重复，也要防止评测把自己项目的文件改了 |

### 6.1 环境一致性（当前最大不确定性）

重放只固定了"模型说了什么"，以下仍由宿主环境决定，会带来假 diff：

| 因素 | 影响 | 缓解 |
| --- | --- | --- |
| system prompt | `context_tokens`；间接影响工具选择 | 用例里 `system_prompt` 钉住 |
| 工具集 | 少了工具 → 某一步直接报错 | 评测固定用内置工具集，不含 skills/MCP |
| `exec` 依赖的二进制 | `go`/`git` 版本不同 → 输出不同 | 用例尽量少用 exec；必要时在 seed 里放固定脚本 |
| 时间/随机数 | 时间戳进内容 → 参数不一致 | 用例避开；或容差放开 `allow_tool_sequence_change` |
| 网络 | 现状：内置工具无网络 | 保持 |

---

## 7. 判定层

### 7.1 结果状态

| 状态 | 退出码 | 含义 |
| --- | --- | --- |
| `PASS` | 0 | 所有比对项通过 |
| `SKIP` | 0 | 没有 `golden.json`（新用例尚未建立基线） |
| `FAIL` | 1 | 有 diff，或重放本身失败（轮次耗尽/工具缺失/断言错） |
| `ERROR`（待做） | 2 | 环境问题（读不到用例、seed 缺失），应与"代码退化"区分开 |

当前实现把"重放失败"归到 `FAIL`。真实使用时建议区分：否则 CI 上分不清
"我改坏了"和"这台机器没装 python3"。

### 7.2 比对项与默认容差

| 项 | 默认 | 判定逻辑 | 为什么这样定 |
| --- | --- | --- | --- |
| `steps` | 0 | 绝对差 ≤ 容差 | 多绕三步就是退化，不该放过 |
| `tools` | 严格 | 名称序列 + 参数逐项（键序归一化） | 参数变了意味着写错内容，必须拦 |
| `total_tokens` | +10% | 只拦**增长** | 变便宜不算回归；抖动来自压缩/裁剪策略 |
| `cache_hit%` | -5pp | 命中率下降超过 5 个百分点 | 掉点通常意味着前缀被破坏 |
| `context_tokens` | 观测 | 默认不判定，`context_percent` 显式开启 | 需要钉住 prompt 才有意义 |
| `errors` | +0 | 新增 run 级错误即失败 | 错误不该被"平均"掉 |
| `finish_reason` | 严格 | 必须一致 | `max steps` vs `finish` 是质变 |
| `compacted` | 严格 | 是否触发压缩必须一致 | 压缩会改前缀，行为差异大 |

容差写在用例的 `case.json`，**不要改全局默认来让用例过**——那等于把回归标准整体放松。

### 7.3 三层断言（当前只有第 1 层）

| 层 | 断言什么 | 状态 |
| --- | --- | --- |
| 1 过程指标 | 步数、工具序列、token、缓存、错误 | ✅ 已实现 |
| 2 产物 | 最终文件的 sha256 / 包含文本、关键命令退出码 | ⬜ 待做（设计见下） |
| 3 模型打分 | 用另一个模型判断"任务完成度" | ❌ 不做（不可重复、要花钱，与目标冲突） |

第 2 层的设计（`case.json` 扩展，向后兼容）：

```json
{
  "expect": {
    "files": [
      {"path": "out.txt", "sha256": "…", "contains": "hello"},
      {"path": "main.go", "not_contains": "TODO"}
    ],
    "absent": ["tmp/"]
  }
}
```

重放结束后在临时工作区里校验 `files` / `absent`，失败计入 `FAIL` 并打印路径。
`sha256` 与 `contains` 二选一即可：前者严格但脆弱（换行/权限都会变），
后者宽松但够用于"内容方向对不对"。

---

## 8. 用例组织

### 8.1 目录与命名

```
cases/
  <area>/              # 维度：files / exec / memory / tools / dag
    <name>/
      case.json
      events.jsonl
      golden.json
      seed/            # 可选：初始文件
```

命名取"意图"而不是"实现"：`write-then-read`、`patch-function`、`compact-midway`。

### 8.2 分层

| 层 | 内容 | 跑的频率 | 时长预算 |
| --- | --- | --- | --- |
| smoke | `-fake` 录的链路用例（如 `cases/fake-smoke`） | 每次提交 | <1s |
| regression | 真实模型录的典型任务（修 bug、多文件改动、压缩边界） | 每次改 prompt/循环 | 数秒/条 |
| cost | 长任务、大上下文，专门看 token 与压缩 | 发版前 | 数十秒/条 |

### 8.3 用例生命周期

```
选一个真实任务 → -record 跑一次（在干净沙箱里）
      → 事件搬进 cases/<area>/<name>/ → -eval -eval-update 生成 golden
      → 人工 review：golden 里的步数/工具序列是否符合预期（这一步不能省）
      → 提交
```

**review 金标准是唯一能防止"把 bug 录成期望"的环节。** 生成命令是自动的，
但"这次跑得对不对"必须人看。

### 8.4 金标准更新纪律

- 只有**改动本身是预期行为变化**时才 `-eval -eval-update`，并在 commit message 写明原因；
- 一次更新不要夹带多个用例（否则 review 看不出哪条变了）；
- 出现 diff 时先问"这是不是我想让 agent 变的行为"，答不上来就不要 update。

---

## 9. CI 集成

```yaml
# .github/workflows/eval.yml（示例）
- name: replay eval
  run: |
    go build -o bin/harness ./cmd/harness
    bin/harness -eval ./cases
```

| 退出码 | CI 处理 |
| --- | --- |
| 0 | 通过（含 SKIP） |
| 1 | 失败，打印 diff 行（`field want got note`） |
| 2 | 配置错误（用例目录不存在/没有 case.json），先修 CI 再谈回归 |

耗时：当前 1 条 smoke 用例 ≈ 20ms（不含编译）；真实用例单条约 1–3s（工具真跑）。
建议 regression 层控制在 20 条以内、总时长 <60s，否则没人愿意在提交前跑。

---

## 10. 已知缺口与路线图

| 优先级 | 缺口 | 现状 | 验收标准 |
| --- | --- | --- | --- |
| **P0** | 录制内容脱敏 | 无，原文进仓库 | 提交前正则扫描；只读用例可自动打码，写类用例在沙箱录制 |
| **P0** | `ERROR` 与 `FAIL` 分离 | 重放失败算 FAIL | 环境类错误退出码 2，并打印"这是环境不是代码" |
| **P1** | 子 agent 录制 | 只录主 agent | `sub.Config` 透传 `RecordAssistant`；DAG 用例可重放 |
| **P1** | 产物断言 | 无 | `case.json.expect.files` 生效，sha256/contains 都能拦 |
| **P1** | 用例覆盖 | 只有 1 条 fake smoke | 至少 5 条真实用例：单文件修 bug、多文件重构、需要压缩的长任务、工具报错恢复、exec 跑测试 |
| **P2** | 失败最小化 | 无 | 给 diff 自动二分"哪一步开始偏离"（用 `tools[]` 前缀对齐） |
| **P2** | 金标准自检 | 无 | 定期把 golden 与"当前代码重放"的偏差做成趋势图，提前发现缓慢漂移 |
| **P2** | 与 #16 基线联动 | 无 | 真实 run 的 H1–H4 结论能引用具体用例编号 |

### 与 #16（真实基线 H1–H4）的关系

评测集回答"相对昨天有没有退化"，#16 回答"相对改造前绝对值是多少"。
前者不需要模型，后者必须真跑。正确顺序：**先把评测集铺开（本次），
再挑 2–3 条用例做真实基线对照**——这样两次真实 run 的差异才有稳定判据。

---

## 11. 附录

### A. `case.json` 完整示例

```json
{
  "name": "patch-function",
  "task": "读 main.go，修掉 sum 的 bug，然后跑 go test",
  "events": "events.jsonl",
  "golden": "golden.json",
  "system_prompt": "…（录制时的原文，用于让 context_tokens 可比）…",
  "tolerance": {
    "steps": 0,
    "tokens_percent": 10,
    "cache_hit_drop": 5,
    "extra_errors": 0,
    "allow_tool_sequence_change": false,
    "context_percent": 0
  },
  "max_steps": 12,
  "context_limit": 120000,
  "compact_at_tokens": 96000,
  "tool_result_chars": 6000
}
```

### B. `golden.json` 片段

```json
{
  "run_id": "20261201-101500-123456",
  "steps": 6,
  "tools": [
    {"step": 1, "name": "read", "arguments": {"path": "main.go"}},
    {"step": 2, "name": "edit", "arguments": {"path": "main.go", "old": "return a - b", "new": "return a + b"}},
    {"step": 3, "name": "exec", "arguments": {"command": "go test ./..."}}
  ],
  "usage": {"prompt_tokens": 21000, "completion_tokens": 800, "total_tokens": 21800, "cached_tokens": 17000},
  "context_tokens": 5200,
  "cache_breaks": 0,
  "compacted": false,
  "finish_reason": "finish"
}
```

### C. CLI 输出

```text
$ bin/harness -eval ./cases
PASS fake-smoke               steps=3 tools=3 tokens=480 cache=0% ctx=48
FAIL patch-function           steps          want=6  got=9  differs by 3 (tolerance 0)
           tools           read→edit→exec  read→list→read→edit→exec  call 2: edit -> list

2 cases, 1 passed, 1 failed
```
