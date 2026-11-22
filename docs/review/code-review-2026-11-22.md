# 代码审查报告（2026-11-22）

> 范围：`cmd/` + `internal/`（不含 references/var/skills/docs）。
> 工具：`go vet`、`go test -count=1`、`go test -race -count=1` 全绿；以下为人工逐文件走查结论。
> 严重度：Critical / High / Medium / Low / Nit。

## 总评

结构分层清晰、命名一致、事件与状态机建模认真，**竞态检测全绿**，沙箱的"双白名单 + 元字符拦截 + 进程组强杀"这条安全主线立住了。当前没有 Critical。主要问题集中在两块：**B2 之前必须解决的调度取消语义**（High），以及**事件失败被静默吞掉**（High），其余是 Medium/Nit 的收尾。

| 严重度 | 数量 |
| --- | --- |
| High | 2 |
| Medium | 4 |
| Low / Nit | 5 |

---

## High

### H1 · JoinAny 取消前驱只改状态、不杀执行 ctx（B2 会烧钱）

`internal/board/board.go:286-305`：`Complete` 命中 JoinAny 后，对其它 `Pending/Running` 前驱调用 `cancelTask`，把它改成 `Cancelled` 并阻塞下游——但**没有任何渠道去取消那个仍在运行的 goroutine**。`sched.go:247-252` 有一小段补偿（发现 `Status==Cancelled` 就 `running.cancel()`），可它只在**收到下一个 worker 结果**时才执行，且 board 内部无从主动通知。

- B1 里 runner 是 sleep，无害；
- B2 换成真子 agent 后，JoinAny 的落败分支会继续把 token 烧完，违背"先到先得取消其余"的初衷。

**建议**：给 Board 加回调 `OnCancel func(TaskID)`（或让 `Complete/Fail/Cancel` 返回"被取消的 ID 列表"），Scheduler 据此立即 `cancel()` 对应 goroutine。

### H2 · 事件写失败被吞，违背"事件是事实源"的架构约定

`internal/loop/loop.go:288-301`：`emit()` 里 `bus.Emit` 失败只 `logx.Errorf`。而架构文档明确写了"事件日志写不进必须中止"。磁盘满 / 权限错时，run 会**带着不完整的轨迹成功返回**，评测与回放因此失真，且无人能察觉。

**建议**：`Engine.Run` 维护一个 `emitErr`，首次 Emit 失败即终止 run（`e.fail(result, "event store failed", err)`）。至少对 `run.finished/run.error` 这种关键事件必须 fail。

---

## Medium

### M1 · `board.indegree` 是死代码，两套真相

`isReady()`（board.go:226）已经完全用 `in` 边 + 前驱 Status 重算就绪，不再读 `indegree`；但 `addEdge` 还在 `indegree[to]++`、`Complete` 还在 `indegree[to]--`。留着一个没人消费的字段，后续必然被误用。**删掉它**，或删掉 isReady 的"按状态重算"改为纯计数（二选一）。

### M2 · 取消用 `task.failed` 事件表达，语义错位

`sched.go:133-138` 与 `226-232`：ctx 取消时任务被 `b.Cancel` 置为 `Cancelled`，但发的是 `task.failed` 事件、detail 写 "canceled"。状态与事件名不一致，回放时无法区分"真失败"和"被取消"。

**建议**：加 `task.cancelled` 事件；`Cancelled` 状态一律发它，`Failed` 才发 `task.failed`。

### M3 · 预算检查晚于工具执行

`loop.go:256-258`：token 预算只在**一个 step 的所有工具都跑完之后**才检查。若某次 response 已经超预算，本步的工具调用仍会执行（可能还带副作用）。**把预算检查移进工具循环内**（每次 `Usage.Add` 后判断）。

### M4 · 卡死检测的"连续"语义偏弱

`loop.go:128-129,208-216`：`repeats` 按 `key==lastKey` 累加、key 一变就重置为 1。模型如果在 A/B/A/B 里夹着重复调用，会被漏判。目前可接受，但至少加注释说明这是"严格连续"检测；若想更稳，可改为"最近 N 步内同 key 出现次数"。

---

## Low / Nit

| # | 位置 | 说明 |
| --- | --- | --- |
| L1 | loop.go:299 | `emit` 失败日志用 `context.Background()`，丢失 run_id 关联，应传 run ctx |
| L2 | loop.go:191-197 | assistant 无 tool_calls 且 content 为空时直接 success（output=""），应视为异常或记 warn |
| L3 | sched.go:146-188 | `dispatch` 外层 `for len(active)<maxParallel` + 内层 `started` 双循环可读性差，建议重构为一次扫描 + 显式退出条件 |
| L4 | board.go:349-358 | `blockDownstream` 对 `Running` 子节点不处理（保持 Running），语义需要注释明确 |
| L5 | sched.go:195-200 | `board.settled` 事件的 `duration_ms` 恒为 0，未传真实耗时 |

---

## 做得好的地方（保留）

1. `go test -race ./internal/...` **全绿**，并发模型（单主循环 + worker goroutine + buffered results channel）经得起竞态检测。
2. 沙箱 `Run`/`RunArgv` 双白名单分离、shell 硬禁、`-c/-e` 拒绝、`Setpgid` 整组强杀——这条安全主线我之前修过注入洞后现在是闭环的。
3. `toolCallKey` 用 `json.Marshal(map)` 天然排序，卡死检测对参数顺序不敏感。
4. board 的 DFS 环检测、`Snapshot`、`ReadySet` 确定性排序、`Fail` 的递归 Blocked 传播都写得很规矩。
5. dotenv 只解析 `export KEY=VALUE`、不执行 shell 代码，规避了 source 的注入面。

---

## Top 5 必须修（按优先级）

1. **H1**：JoinAny 取消要真正杀执行 ctx（B2 前必做，否则并行子 agent 会烧钱）
2. **H2**：事件写失败要 fail run（否则"可回放/可评测"是句空话）
3. **M1**：删掉 board.indegree 死代码，避免两套真相
4. **M2**：区分 `task.cancelled` 与 `task.failed`
5. **M3**：预算检查移进工具循环

H1/H2 建议在进 B2 前修掉；M1/M2 顺路一起改；M3-M4 与 Low 项可以攒一批收尾。
