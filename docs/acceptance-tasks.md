# C 档验收任务（D+10 判定用）

> 判定规则：**3 类任务至少成功 2 类**，且每个成功任务都有可回放的 `events.jsonl`。
> "成功"= 任务目标达成 **且** 全程无人干预 **且** 耗时 < 5 分钟。
>
> 说明（2026-11-26）：文件工具已改名为 `read` / `write` / `list` / `move` / `delete`
> （原 `read_file` / `write_file` / `list_dir` / `rename_file` / `delete_file`）。
> 下文是当时的验收记录，保留旧名以对应 `events.jsonl` 里的历史事件。

---

## 使用方式

```bash
# 离线跑（不需要模型，验证链路）
wsl.exe -e bash -lc 'export PATH=$PATH:/usr/local/go/bin; cd /mnt/d/workspace/project/go/src/github.com/zouyilin0911/agent-harness && \
  go run ./cmd/harness -fake -dir var/sandboxes/t1 -task "读 main.go，修掉 sum 的 bug，然后跑 go test"'
```

真实模型：

```bash
export LLM_BASE_URL=http://127.0.0.1:8000/v1   # vLLM，或 https://api.deepseek.com/v1
export LLM_API_KEY=xxx
export LLM_MODEL=deepseek-chat
```

---

## 任务 1：修一个真实 bug 并跑通测试

**初始状态**：把 `fixtures/bugfix/` 复制到 `var/sandboxes/t1/`。里面是一个 Go 小包，`go test ./...` 失败。

**给 agent 的任务**：
> 读 main.go，修掉 sum 函数的 bug，然后跑 go test 确认通过。

**通过判定**（脚本检查）：
1. `go test ./...` 退出码 0；
2. `git diff`（或文件哈希）显示只改了 `main.go`，没动测试文件；
3. `events.jsonl` 里至少有 1 次 `tool.call` = `exec`（跑过测试）。

**考察点**：读代码 → 定位 → 编辑 → 执行 → 读结果 → 收尾。这是最小闭环。

---

## 任务 2：批量重命名 + 校验

**初始状态**：`fixtures/rename/` 下 8 个 `.md` 文件，命名混乱（含空格、大写、下划线）。

**给 agent 的任务**：
> 把当前目录下所有 .md 文件名改成小写 kebab-case（空格与下划线换成 -），不能改内容，改完列出结果。

**通过判定**：
1. 目录下 8 个文件全部符合 `^[a-z0-9]+(-[a-z0-9]+)*\.md$`；
2. 文件数量仍为 8，内容哈希与原始一致（按内容排序比对）；
3. 至少 1 次 `exec`（用 `ls` 或 `mv`）。

**考察点**：多步工具调用 + 自我校验。容易失败在"改了一半就宣布完成"。

---

## 任务 3：读日志定位报错

**初始状态**：`fixtures/logs/app.log`（约 200 行，混了 INFO/WARN/ERROR 和一个堆栈）。

**给 agent 的任务**：
> 读 app.log，找到导致服务启动失败的根因，把结论写到 root-cause.md（包含：错误行号、直接原因、建议修法）。

**通过判定**：
1. `root-cause.md` 存在且非空；
2. 文件里出现正确的错误关键字（由 fixture 决定，例如 `connection refused` 与端口号）；
3. `events.jsonl` 里有 `read_file` 调用记录。

**考察点**：大文件读取 + 归纳 + 写报告。容易失败在"把整个日志塞进上下文"（token 爆）或"只读前 20 行"。

---

## 记录表（每次跑完填）

### 2026-11-22 · 第一轮（model=deepseek-v4.1-flash，TokenHub）

| # | 任务 | 成功? | 耗时 | 步数 | token | 失败原因 | runID |
| --- | --- | --- | --- | --- | --- | --- | --- |
| 1 | 修 bug | ✅ | ~4s | 5 | 5,572 | — | `20261122-080529-344808` |
| 2 | 批量重命名 | ❌ | ~51s | 10（超限） | 31,997 | 缺 rename/mv 原语，Agent 改写成"自己写 Go 程序"，在冲突处理上耗尽步数 | `20261122-080557-328493` |
| 3 | 读日志定位 | ✅ | ~17s | 6 | 15,477 | — | `20261122-080539-899764` |

**结论**：3 类成功 2 类 → **C 档验收达标**。

### 2026-11-22 · 第二轮（修完 A1/A2/A3 后复跑，模型配置来自 `config.local.json`）

| # | 任务 | 成功? | 步数 | token | 说明 |
| --- | --- | --- | --- | --- | --- |
| 2 | 批量重命名 | ✅ | 11 | 34,246 | 新增 `rename_file` 后 8 个文件全部改对，内容字节数不变；`config.local.json` 生效（`key_source=config`），无需 source 环境 |

**3/3 通过。** 一个有意思的细节：`ChangeLog.md → changelog.md` 首次失败，模型自己判断出"文件系统大小写不敏感"，改用两步改名（先改成临时名再改目标名），并在总结里写清了原因。

任务 1 的事件序列（可回放）：`read_file(main.go) → list_dir → read_file(main_test.go) → write_file(main.go) → exec(go test ./...) → finish`，`go test` 退出码 0，测试文件未被改动。
任务 3 的关键点：先用 `word_count` 想统计行数（因下面的 cwd bug 失败），改用 `read_file` + `cat -n` 拿到行号，写出 `root-cause.md`（3.3KB），定位到 `app.log:9` 的 `connection refused`。

**这轮暴露的三个真问题**（按严重度）：

1. **learned tool 的工作目录错了**：skill 执行时 `cwd` 是 skill 目录，导致 `word_count path=app.log` 找不到文件。正确做法是 `cwd` = 当前 run 的工作目录，入口脚本用绝对路径。
2. **缺 rename 原语**：沙箱白名单没有 `mv`，Agent 只能"写个 Go 程序再跑"，虽然聪明但把一次简单操作变成 10 步。应在工具层加 `rename_file`（不要放开 `mv` 到字符串入口）。
3. **工作目录在仓库内**：`var/sandboxes/*` 位于 git 仓库里，Agent 跑 `git status` 会看到仓库的 untracked 文件（本次看到了 `scripts/*.sh`）。建议给沙箱进程加 `GIT_CEILING_DIRECTORIES`，或把 sandbox 根挪到仓库外。

---

## 已知的"不算成功"

- 任务完成但需要人手动补一步；
- 用了 5 分钟以上（说明卡死检测或预算没生效）；
- 成功了但 `events.jsonl` 不完整（无法回放，等于不可评测）；
- 改对了但把测试文件也改了。
