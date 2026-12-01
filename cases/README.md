# 重放评测用例

每个子目录是一个用例：

```
cases/<name>/
  case.json      # name / task / tolerance / 可选的 loop 覆盖项
  events.jsonl   # 录制的事件流（带 assistant 原文）
  golden.json    # 金标准指标（-eval-update 生成）
  seed/          # 可选：重放前复制进临时工作区的初始文件
```

## 录制一个用例

```bash
# 1) 真跑一次，带上 -record（llm.response 里才会存模型原文）
bin/harness -task "list the workspace then write hello.txt" \
  -record -data-dir var -dir var/sandboxes/rec

# 2) 把事件搬进用例目录
mkdir -p cases/<name>
cp var/runs/<runID>/events.jsonl cases/<name>/
printf '{"name":"<name>","task":"list the workspace then write hello.txt"}\n' > cases/<name>/case.json

# 3) 生成金标准
bin/harness -eval ./cases -eval-update
```

## 日常使用

```bash
bin/harness -eval ./cases   # 有回归时退出码 1
```

比对项与默认容差（`case.json` 的 `tolerance` 可覆盖）：

| 项 | 默认 | 说明 |
| --- | --- | --- |
| `steps` | 0 | 允许的步数差 |
| `tools` | 严格 | 工具名序列 + 参数逐项一致（`allow_tool_sequence_change` 可放开） |
| `total_tokens` | +10% | 只拦"变贵"，变便宜不算回归 |
| `cache_hit%` | 掉 5 个百分点内 | 缓存命中率下降过快要拦 |
| `errors` / `finish_reason` / `compacted` | 严格 | 新增错误、结束原因变化、压缩行为变化都算回归 |

完整方案（指标口径、容差理由、CI 集成、已知缺口）见 [../docs/eval-plan.md](../docs/eval-plan.md)。

## 注意

- 重放在**临时工作区**里跑，不碰真实目录；用例目录里的 `seed/` 可以提供初始文件。
- 重放时模型输出是固定的，所以差异只可能来自代码改动（prompt、循环、工具、压缩策略）。
- `fake-smoke` 是用 `-fake` 录的冒烟用例：验证链路通，不验证效果（fake 永远命中 0% 缓存）。
