# 自学习工具（Self-Learning Tools）设计

> 目标：让 harness 在运行中**发现缺能力 → 自己写工具 → 验证 → 注册 → 复用**，并且这些能力是**人可审阅的文件**，不是黑盒权重。
> 状态：设计稿。C 档不做，B 档落地（PoC 见第 8 节）。

---

## 1. 三个学习来源

| 来源 | 触发 | 产出 |
| --- | --- | --- |
| **授权式编写**（authoring） | 模型在任务中反复用 `exec` 拼同样的命令，或明确缺某个能力 | 新工具：脚本 + 清单 |
| **轨迹蒸馏**（distillation） | 一次成功 run 结束，命令序列可复用 | 把"验证过的一组命令"固化成工具 |
| **失败修复**（repair） | 已有工具连续失败 ≥ N 次 | 该工具的新版本（v+1），旧版降级 |

三者共用同一套"工具工件"与同一条晋升流水线。

---

## 2. 工件格式：一个目录就是一个工具

```
skills/<name>/
├─ tool.json      # 机器读：名字、描述、参数 schema、入口、状态、版本
├─ main.py        # 实现（任意语言，只要能被执行）
└─ SKILL.md       # 人读 / 模型读：什么时候用、注意事项、示例
```

`tool.json`：

```json
{
  "name": "word_count",
  "version": 1,
  "status": "draft",
  "description": "count words, lines and bytes of a UTF-8 text file",
  "parameters": {
    "type": "object",
    "properties": { "path": { "type": "string", "description": "file path relative to workspace" } },
    "required": ["path"]
  },
  "entry": ["python3", "main.py"],
  "timeout_seconds": 20,
  "created_by": "run:20261122-072346-749739"
}
```

**设计要点**：

1. **`tool.json` 是唯一事实源**，`SKILL.md` 只是文档（模型可读，人工可改）。
2. **参数通过 stdin 传 JSON**，不做 shell 拼接——这是防注入的关键（见第 5 节）。
3. `entry` 是 argv 数组，不是 shell 字符串。
4. `status` 决定它是否对模型可见：`draft`（刚写完，不可见）→ `validated`（冒烟通过，可见）→ `trusted`（人工批准，默认可见）→ `deprecated`（失败过多，隐藏）。

---

## 3. 晋升流水线（核心）

```
[1] 编写          模型调用 create_tool(name, description, parameters, source)
                    → 写到 skills/<name>/，status=draft，**不进工具列表**
[2] 静态检查      名字合法 / schema 可解析 / 入口文件存在 / 不含危险命令
[3] 冒烟测试      用模型给的 sample_args 跑一次，要求 exit=0 且 stdout 非空
                    → 通过则 status=validated
[4] 试用观察      前 3 次真实调用记录成功率
[5] 人工批准      `harness promote <name>` → trusted（或自动，若成功率 100% 且调用 < 阈值）
[6] 衰退治理      连续失败 3 次 → deprecated，并在事件日志留痕
```

**每一步都写事件**：`tool.created` / `tool.validated` / `tool.promoted` / `tool.deprecated`。这样"agent 自己长出了什么能力"是可审计、可回放的。

---

## 4. 注册与可见性

- 启动时扫描**两个根目录**：项目 `skills/`（开发期覆盖）→ `~/.ai_agent/skills`（`-skills-install` 的落点）。
  同名技能先到先得，被遮蔽的记日志；单个坏技能只跳过，不阻塞启动。
- 只加载 `validated` 与 `trusted`。
- 工具描述进系统提示的"可用工具"清单；`draft` 完全不出现，避免模型调用半成品。
- 运行期新增：`create_tool` 之后需要显式 `reload_skills`（或下一次 run 生效），**不做文件监听热加载**——热加载会让一次 run 的工具集不确定，破坏可复现。

### 4.1 分发：安装到软件内部目录

技能是**人可打包、可分发**的工件，所以安装不绑定任何工作目录：

| 入口 | 说明 |
| --- | --- |
| `-skills-install <dir>` | 目录里直接有 `tool.json` 就装一个；有多层子目录就**整批导入**（递归两层，隐藏目录跳过） |
| `-skills-install <zip/tar.gz>` | 解压到 staging，校验后原子 rename；批内单个失败只跳过自己 |
| `-skills-install <http(s)>` | 仅接受归档，有超时、大小上限（64MB），无后缀时按魔数识别 |
| `-skills-install git+<url>` | `git clone --depth 1`，禁用交互式凭据提示，装完删 `.git` |

装完之后模型怎么"读到"：

1. 启动时加载到的技能进 system prompt 的 `## installed skills` 索引（名字 + 一句话 + 版本/状态）；
2. 注册 `read_skill` 工具，按名字读 `SKILL.md`（默认）或技能目录内的其它文件，
   路径限定在技能目录内、限 256KB、拒绝二进制与非 UTF-8；
3. 文件类内置工具本身也放行了技能目录（见第 5 节），但索引 + `read_skill` 才是稳定入口——
   模型不需要知道 `~/.ai_agent/skills` 的绝对路径。

安装期的四条硬规矩，与第 5 节一致：

1. **先 staging 后 rename**：失败不留半成品；覆盖前把旧目录挪成 `*.old-*`，rename 失败自动还原。
2. **不信任包内路径**：绝对路径、`..`、符号链接一律拒绝；文件数 ≤ 2000、解压总量 ≤ 64MB（防 zip 炸弹）。
3. **状态不能靠包自称**：默认沿用 `tool.json` 的 `status`，但 `draft` 想转 `validated` 必须冒烟通过
   （`-skills-smoke '<json>'`）；`trusted` 只能由人显式 `-skills-status trusted` 给。
4. **可追溯**：每个技能目录写 `.install.json`（来源、时间、是否冒烟），加载时忽略。

安装/卸载/列举都是纯本地动作，不拉起 LLM、事件总线或记忆索引：

```bash
harness -skills-install ./dist/word_count.tar.gz -skills-force
harness -skills-list
harness -skills-remove word_count
```

---

## 5. 安全边界（这是最容易出事的地方）

agent 写的代码 = **不可信代码**，四条硬规矩：

| 规矩 | 做法 |
| --- | --- |
| 不吃 shell | 参数走 stdin JSON，`exec.Command(argv...)` 不经 `sh -c` |
| 跑在沙箱 | 复用 `sandbox.Runner`，且对 learned tool 用更严策略（无网络、只读工作区、超时更短） |
| 不能自批准 | `create_tool` 最多产出 `validated`；升 `trusted` 必须人或显式命令 |
| 可回滚 | 每次写入保留 `v<n>`，旧版不删，`deprecated` 只是隐藏 |

另外两条**静态拒绝**：`entry` 里出现 `rm/curl/wget/sh -c` 等；`source` 里出现明显的凭据读取路径（`~/.ssh`、`.env`）。

### 5.1 文件工具的访问范围

技能装在软件目录里，所以文件工具不能只认工作区。当前的范围划分（`internal/tools.Scope`）：

| 范围 | 权限 | 为什么 |
| --- | --- | --- |
| 工作区（`-dir`） | 读写 | 相对路径的基准，语义不变 |
| `~/.ai_agent/skills` | 读写 + 敏感 | 让 agent 能装/改技能；覆盖、移动、删除要 Approver |
| 记忆目录 | 读写 + 敏感 | agent 可以整理自己的 Markdown 记忆 |
| 数据目录（日志 / 事件） | 只读 | 审计轨迹不允许被改写 |

约束：相对路径只在工作区解析；绝对路径必须落在上表某一行里，且 symlink 展开后仍须在内；
范围外直接拒绝并在错误里列出可用目录。敏感目录的操作在没有 Approver（非交互 run）时 **fail closed**。

---

## 6. 与"skill"的关系

- **skill** = 给模型看的说明书（`SKILL.md`），解决"怎么想、怎么做"；
- **learned tool** = 给模型调的入口（`tool.json` + 脚本），解决"能做什么"；
- 同一个目录里两者可以共存：`SKILL.md` 写清楚何时用，`tool.json` 让它可调用。

这也回答上一个问题：**不需要用 Python 才能"直接调 skill 的函数"**——把 skill 里那段逻辑包成 `tool.json` 指向的脚本，Go 内核照样一行 `exec` 调起来，而且比 import 更安全、更可移植。

---

## 7. 它不该做什么

- ❌ 不做"工具自动上线"（无人工/指标门槛），否则一次幻觉就能污染工具库；
- ❌ 不做运行时动态改图/改 prompt 的"自我进化"（不可复现，调试地狱）；
- ❌ 不把 learned tool 写进 `internal/`（代码与数据分离，见 README 目录约定）；
- ❌ 不追求"工具越多越好"——工具列表进 prompt 是要花 token 的，超过 ~40 个就该做检索式选择。

---

## 8. PoC 范围（B 档第一步，约半天）

只做四件事，验证"这条路走得通"：

1. `internal/skills`：扫描 + 解析 `tool.json` + 校验 + 包装成 `tools.Tool`（参数走 stdin）。
2. `create_tool` 内置工具：写目录 + 静态检查 + 冒烟测试，产出 `status=draft|validated`。
3. CLI：`-skills-dir`（默认 `skills`）、`-learn`（开启 create_tool）。
4. 示例工具 `skills/word_count/`（Python 20 行）+ 单测：创建 → 冒烟 → 注册 → 调用 → 卸载。

**PoC 的验收**：给 fake provider 写一轮脚本，让它「创建一个统计词数的工具 → 调用它 → 得到结果」，全程 `events.jsonl` 里能看到 `tool.created` / `tool.validated` / `tool.call`。
