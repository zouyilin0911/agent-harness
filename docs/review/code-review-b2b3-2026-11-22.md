# 代码审查报告 · B2/B3（super agent 增量）

> 范围：`internal/sub`、`internal/super`、`internal/tools/spawn.go`、`cmd/harness/planner.go`、`cmd/harness/dag.go`，以及 `internal/sched` 为 JoinInput 新增的部分。
> 工具：`go vet`、`go test -count=1`、`go test -race` 全绿（本次复跑确认）。
> 结论：**没有 Critical**，4 个 Medium、若干 Low/Nit。整体比 B1 稳，隔离与事件树都有测试锁住。

## 总评

子 agent 隔离（独立 MemStore + `parent_agent_id` 事件树）、确定性汇总、递归兜底都做对了，而且这次把"上下文不共享、结果才共享"用集成测试钉死了——这是 super agent 设计里最容易翻车的地方。剩余问题集中在**一致性/健壮性**，不是正确性。

| 严重度 | 数量 |
| --- | --- |
| Critical / High | 0 |
| Medium | 4 |
| Low / Nit | 4 |

---

## Medium

### M1 · sched 的 emit 同样吞掉事件写失败（H2 的姊妹问题）

`internal/sched/sched.go:78-88,89-100`：`emit` 里 `_ = s.Bus.Emit(...)`，`emitTask` 也忽略错误。之前 `loop` 的 H2 修了（`emitErr` 上抛），但调度器还留着同样的问题——**DAG 的事件轨迹写失败会静默丢 task.* 事件**，而调度器自己不知道。

**建议**：和 loop 一致，Scheduler.Run 维护 `emitErr`，首个 Emit 错误后返回 error（至少 `board.settled` 和 `task.finished/failed` 必须成功才返回 nil）。

### M2 · `sub.subFinishReason` 用子串匹配判断结束原因，脆弱

`internal/sub/sub.go:132-144`：`strings.Contains(reason, "max steps")` / `"token budget"` / `"canceled"`。一旦 loop 改了错误文案，子 agent 的结束原因就会被误标成 `failed`。

**建议**：loop.Result 里加类型化的 `FinishReason`（常量/枚举），或让 loop 返回 sentinel error（`loop.ErrMaxSteps`、`loop.ErrBudget`），sub 用 `errors.Is` 判断。

### M3 · orchestrator 不校验 `blocked_by` 引用，错误暴露太晚

`internal/super/super.go:58-82`：`Add` 允许前向声明，所以 step 引用不存在的依赖时不会立刻报错，一直拖到 `sched.Run → b.Validate()` 才报 `edge source %q does not exist`，且错误里没有"是第几步写错了"的上下文。

**建议**：orchestrator 建板后、跑调度前，先对 `blocked_by` 做一次引用完整性校验，报错带 step.id。

### M4 · `sched.loadPredecessors` 通过重新 Marshal+Unmarshal `Snapshot` 还原前驱

`internal/sched/sched.go:273-298`：每跑一次调度，就把整个 board 序列化成 JSON 再反解出 edges。功能对，但既浪费又绕——board 明明有 `in`/`out` 邻接表。

**建议**：给 `board` 加只读 `Predecessors(id) []TaskID`，sched 直接调；顺带把 M1 需要的"边查询"也一并解决。

---

## Low / Nit

| # | 位置 | 说明 |
| --- | --- | --- |
| L1 | planner.go:82-95 | `stripJSONFence` 只剥 ``` 围栏，模型在数组前加一句 "here is the plan:" 就解析失败。建议加"定位第一个 `[` 到最后一个 `]`"的兜底。 |
| L2 | super.go:104-127 | `summarize` 把子 agent 摘要原样塞进 markdown，若摘要含 HTML/反引号会污染展示（非执行，低危）。可在拼装时做最小转义。 |
| L3 | dag.go | 子 agent 预算 = 父 max-tokens / 计划任务数，任务很多时每个子 agent 分到极小预算；`MaxSteps = 父/2` 若父=1 则落到 loop 默认 12，语义不一致。建议显式设下限。 |
| L4 | sub.go:51-57 | `NextAgentID` 用全局原子计数，跨进程唯一没问题，但 ID 里没有 run 信息，跨 run 看事件树时 `main/sub-3` 会撞名（同 run 内唯一，够用，仅提示）。 |

---

## 做得好的地方（保留）

1. **递归兜底进了 sub 内部**（`sub.Run` 检测 child tools 含 `spawn_agent` 直接 `config error`），不再只靠调用方 `Registry.Without`——防御纵深。
2. **隔离有测试钉死**：父 memory 只收到摘要，子 agent 的工具正文不回流父上下文。
3. 摘要按 **rune** 截断（不是字节），不会切坏中文。
4. orchestrator 结束后逐个校验 task 状态，失败的子任务会被正确暴露为 error。
5. JoinInput 按前驱命名（`map[TaskID]any`），没有用共享 transcript。

---

## Top 必须修

1. **M1**：sched/super 的事件写失败要上抛（对齐 loop 的 H2 修法）
2. **M2**：loop 提供类型化 FinishReason / sentinel error，sub 用 `errors.Is`
3. **M3**：orchestrator 提前校验 `blocked_by` 引用
4. **M4**：给 board 加 `Predecessors` API，去掉 Snapshot 反解

其中 M4 是之前就登记的 B4 债，这次顺带修掉最划算。

---

## 独立 subagent 深挖补充（合并后）

独立审查（同批代码）确认上述结论无 Critical/High，并额外挖出 3 个我漏掉的：

### 新增 M5 · sched 取消路径不 join worker → goroutine 泄漏 + 返回后乱序写

`sched.go:140-155,197-231`：ctx 取消走 `handleCancel` 只 `info.cancel()` + `delete(active,id)` 就 return，**从不等待 worker goroutine 真正退出**。CLI 里被 os.Exit 掩盖，但内嵌复用时 Run 返回后 worker 仍可能继续 emit 事件/写文件。修法：所有返回路径用 `sync.WaitGroup` join 完在飞任务。

### 新增 M6 · 任务失败根因被吞

`super.go:96-100`：runner 失败时 scheduler 返回 nil error，super 只报笼统的 `status failed`，子 agent 真实错误只在事件里。修法：scheduler 返回 `map[TaskID]error` 或 board 记录 error，super 拼进返回。

### 新增（board，越界但重要）· JoinAny 混合 fan-in 会误取消 JoinAll 前驱

`board.go:282-298`：JoinAny 赢家完成时，`for from := range b.in[to]` 会取消 `to` 的**全部**其它前驱，**不看那条边是 JoinAll 还是 JoinAny**。混合 fan-in（1 个 JoinAll + 1 个 JoinAny）时会把必需的 JoinAll 前驱也取消 → `isReady` 永假 → 「board did not settle」死锁。当前 planner 只产 JoinAll，不可达；一旦开放 JoinAny 规划即触发。修法：取消前先判 `b.in[to][from] == JoinAny`。

### 其余 Low 补

- `spawn.go` `positiveInt` 无上界，极大 float64 → int 溢出未定义。
- `sub.Run` 对 `MaxSteps/MaxTokens<=0` 静默兜成 12/200000，`0` 意图「无预算」会得到 200000（footgun）。
- `sub` 递归守卫的 `config error` 分支没像 `fail` 那样填 Summary/截断，返回体不一致。

### 合并后的 Top 6 必修

1. sched：WaitGroup join worker（M5）
2. super/sched：失败根因进返回 error（M6）
3. board：JoinAny 混合 fan-in 只取消 JoinAny 前驱（越界项，一起修）
4. board：加 `Predecessors()`，去 Snapshot 反解（M4）
5. planner：健壮 JSON 提取 + `blocked_by`/自环/非法字符校验（M3/M4）
6. loop：类型化 FinishReason / sentinel error（M2）
