# Agent 网页端 + Windows 客户端 技术方案 v0.1（评审稿）

> 状态：**待评审**。依据：`docs/research/09-client-web-desktop-research.md`、`docs/architecture-v0.2.md`、现有代码（`internal/event`、`internal/policy`、`cmd/harness/wiring.go`）。
> 范围：给现有 `harness` CLI 增加常驻服务、Web 端与 Windows 客户端；**不改现有 CLI 行为**，CLI 继续可用。
> 原则：协议先行，壳后置。先让一个 Go 测试客户端能完整跑通会话，再做界面。

---

## 0. 一句话

在 WSL 里新增一个常驻进程 `harnessd`，把 `internal/loop` 包成**有状态的服务**：会话以 `Thread / Turn / Item` 建模，审批走**服务端反向请求**，事件日志作唯一事实源并用游标支持断线续传；Windows 客户端与 Web 端都只是它的远程视图，不持有 agent 逻辑、不持有 api_key。

---

## 1. 决策表（按推荐默认执行，可翻案）

| # | 决策点 | 推荐 | 理由 | 翻案条件 |
| --- | --- | --- | --- | --- |
| D1 | 客户端形态 | **常驻 daemon + 多客户端**，不做 `wsl.exe harness` 包装 | 包装方式拿不到会话状态、无法重连、审批无法跨端 | — 地基 |
| D2 | 会话模型 | **Thread / Turn / Item** 三原语（Codex 模式） | 已有 `run` 是单次任务，缺"可持续多轮的会话"容器 | 若确认永远单轮 |
| D3 | 传输 | WSL 内 **Unix socket + JSONL 帧**；Windows 走 `harnessd attach --stdio`；Web 走本地 **WebSocket** | 绕开 WSL2 localhost/IP 变化；stdio 中继在 Win10 也能用 | Win11 独占时可用 mirrored localhost |
| D4 | 桌面壳 | **Wails（Go + WebView2）**，独立 go.mod | 团队是 Go；Windows only；WebView2 系统自带；可与 daemon 共享协议类型；壳只渲染，生态弱不致命 | 若要做 macOS 或需要重度插件 → Tauri/Electron |
| D5 | Web 端 | daemon 内嵌静态页 + 本地网关，**只做本机遥控**；云执行后置 | 任务仍在 WSL，符合实际；不做云沙箱的大工程 | 明确要求关电脑也能跑 |
| D6 | 事件流 | **单条多路复用流** + thread 级游标 | 浏览器每 host 仅 6 条 HTTP/1.1 连接，按 thread 开流会占满 | — |
| D7 | 审批 | 反向请求 + 一次性 ticket + 重连重放 | 前端不能自己决定放行；等待中的审批不能因断线卡死 | — |
| D8 | 凭据 | api_key 只在 daemon 侧；客户端拿短期会话 token | Web/桌面不接触密钥 | — |
| D9 | 项目位置 | 迁到 WSL ext4（`~/code/...`），Windows 用 `\\wsl$\` 访问 | `/mnt/d` 走 9P，慢 5–15 倍且搜索静默漏结果 | 若决定 harness 原生跑 Windows，则整体换路线 |
| D10 | 协议版本 | `initialize` 握手 + `protocol_version`，主版本不兼容 fail fast | 多客户端必然版本漂移 | — |
| D11 | 多工作目录 | Thread 绑定**一组工作区**（多 root），相对路径只在 primary 解析、绝对路径可落任一工作区；**会话中途不增删工作区** | 单 root 不够用（多仓库 / monorepo 子目录）；动态改会让 system prompt 前缀失效，打穿缓存 | 若能接受缓存断裂，可开放 `workspace.add` |
| D12 | 工作目录外授权 | 运行时白名单外路径走**同一个反向审批通道**，批准后在**会话内临时加入 external scope**；不进 system prompt | 复用 `policy.Engine` 与 UI 审批卡片；不改 prompt 才能保住前缀缓存 | — |
| D13 | 仓库边界 | **全部放当前仓库**，多目录 + 多 `go.mod`（monorepo）；客户端不另起仓库 | 协议是原子契约，跨仓库要同时改两边 + 版本号对齐 + 发版顺序；`internal/protocol` 依赖 `internal/` 可见性（只能同 module 路径前缀 import）；现有 `go.mod` 已有 `replace ../zlog` 多模块先例 | 客户端要独立开源/独立贡献者/独立许可证时再拆 |

**D4 的 CGO 说明**：主仓库保持"零第三方依赖、无 CGO"；桌面壳放在 `client/desktop/` 独立 go.mod，CGO 只出现在那里，不污染 harness 构建。

**D13 的关键实现约束**：客户端独立 `go.mod` 的 **module 名必须保留 `github.com/zouyilin0911/agent-harness/` 前缀**（如 `github.com/zouyilin0911/agent-harness/client/desktop`），否则 Go 的 `internal/` 规则会让它无法 import 共享协议包。靠 `replace` 指向本地根目录，不需要发到远端。

**D11/D12 的共同前提**：工作区在 `thread.create` 时一次定死并写进 system prompt（稳定前缀）；运行时的外部授权只作为**工具层临时放行**，不触碰 prompt。这两件事的边界不能混。

---

## 2. 总体架构

```mermaid
flowchart TB
    subgraph Win["Windows 10/11"]
        Shell["client/desktop (Wails)<br/>会话列表 / 时间线 / diff / 审批卡片"]
        Attach["wsl.exe -d Ubuntu -e harnessd attach --stdio"]
    end
    subgraph Browser["浏览器"]
        Web["内嵌 Web UI<br/>会话 token"]
    end
    subgraph WSL["WSL2 · ext4"]
        Sock["Unix socket 0600<br/>/run/user/1000/harnessd.sock"]
        D["harnessd<br/>JSON-RPC 分发 / 序列化作用域<br/>ThreadStore / ApprovalBridge / EventBus"]
        P["Projector<br/>schema.Event → Item"]
        Core["internal/loop + tools + policy<br/>sandbox + memory + skills + MCP"]
        Store[("ThreadStore<br/>thread.jsonl · cursor")]
        EV[("events.jsonl<br/>run 内 seq，唯一事实源")]
        GW["Gateway 127.0.0.1:PORT<br/>WebSocket + 静态页"]
    end

    Shell --> Attach --> Sock --> D
    Web --> GW --> D
    D --> Core
    Core --> EV
    EV --> P --> Store
    D -.补拉/重放.-> Store
```

### 2.1 进程与入口

```
cmd/harnessd/
  main.go          # 子命令分发：start / attach / serve / status / stop
  serve.go         # 常驻：加载 config → 装配 ThreadStore → 监听 unix socket + gateway
  attach.go        # 短命：连 unix socket，把 stdin/stdout 桥接成 JSONL 帧
  lifecycle.go     # pidfile、socket 权限、幂等 start、优雅退出

cmd/harness/       # 原 CLI 不动，继续独立跑
```

生命周期约定：

- `harnessd start --if-needed`：幂等。检查 pidfile + socket；没有就后台拉起并写 pidfile。
- `harnessd attach --stdio`：连 socket 后进入桥接模式；daemon 不在时**明确报错**，不静默启动第二个实例。
- `harnessd status`：输出版本、协议版本、活跃 thread 数、socket 路径。
- 客户端每次启动先 `start --if-needed` 再 `attach`。

### 2.2 仓库与模块边界（D13 展开）

**结论：一个 git 仓库，四个模块目录。** 不新起客户端仓库，也不把协议拆成独立仓库。

```
agent-harness/                          ← 唯一 git 仓库，唯一 module 根
├─ go.mod                               ← module github.com/zouyilin0911/agent-harness (go 1.22)
│                                          主模块：内核 + harnessd，纯 Go、无 CGO
├─ cmd/
│  ├─ harness/                          ← 现有 CLI（不动）
│  └─ harnessd/                         ← 新增常驻服务
├─ internal/
│  ├─ protocol/                         ← 新增：协议类型 + JSONL 帧编解码（两端共享契约）
│  │                                      放在 internal/ 下，靠 module 路径前缀共享给客户端
│  ├─ thread/ appserver/ ...            ← 本次新增包
│  └─ (现有 schema/event/policy/tools 等不动)
├─ api/                                 ← 协议文档 + JSON Schema（给 TS 前端生成类型用）
│  └─ protocol.schema.json
├─ client/
│  ├─ desktop/                          ← 独立 go.mod（CGO only）
│  │  ├─ go.mod                         ←   module .../agent-harness/client/desktop
│  │  │                                 ←   require .../agent-harness v0.0.0
│  │  │                                 ←   replace .../agent-harness => ../..
│  │  ├─ main.go                        ←   Wails 入口：进程管理 + IPC 窄动词
│  │  └─ frontend/                      ←   TS 前端（从 api/protocol.schema.json 生成类型）
│  └─ web/                              ← 静态资源，go:embed 进 harnessd，无 go.mod
└─ docs/ scripts/ ...                   ← 保持原位
```

**为什么不分仓库**（按重要性排序）：

1. **协议是原子契约**。`protocol_version` + 字段改动必须两端同时生效。同仓库一次 commit 搞定；跨仓库要两次 PR、发版顺序（先 server 还是先 client）、老客户端兼容矩阵——为一个个人项目引入这些纯属自找麻烦。
2. **`internal/protocol` 的可见性规则**。Go 规定 `internal/` 只能被同 module 路径前缀的包 import。客户端如果另起 module 名（如 `agent-client`），就连协议类型都 import 不了，只能复制一份或公开成 `api/`——前者会漂移，后者把内部契约变成对外承诺。
3. **现有项目已经在用多模块**。`go.mod:11` 的 `replace github.com/zouyilin0911/zlog => ../zlog` 说明本地多模块协作是已验证的路径，不是新模式。
4. **发版节奏不同不等于仓库要分**。桌面壳独立 `go.mod` 已经给了它独立 tag / 独立构建的能力；daemon 跟内核走。同仓库完全可以两套版本线。

**两个必须写进 CI 的约束**：

- `bash scripts/verify.sh`（gofmt/vet/build/test）只在**主模块**跑；`client/desktop` 的 CGO 构建单独一条 job，在 Windows 上跑，**不能**因为 Wails 依赖拉慢或污染主模块的零依赖状态。
- 主模块 `go.mod` 里不得出现任何 `require` 指向 `client/desktop`——依赖方向单向：客户端 → 协议，反向禁止。

**什么时候才翻案拆仓库**：客户端要独立开源、有独立贡献者或不同许可证；或协议已冻结且要支持多套异构 server。当前两条都不成立。

**一个额外提醒**：D9 要求项目移到 WSL ext4，但 Windows 客户端的 Wails 构建在 Windows 侧。同仓库意味着两边看同一份代码——建议在 `~/code/agent-harness`（ext4）做主开发，Windows 侧只做壳的构建；不要把仓库同时放 `D:` 和 ext4 两份，否则 `/mnt/d` 的 9P 问题会在客户端构建时再次踩到（node_modules 小文件尤其慢）。

---

## 3. 协议 v1

### 3.1 帧格式

一行一个 JSON 对象，UTF-8，`\n` 结尾。使用标准 JSON-RPC 2.0 信封（`jsonrpc` 字段保留），便于将来换库。

```jsonc
// 请求
{"jsonrpc":"2.0","id":7,"method":"thread.resume","params":{"thread_id":"th_abc"}}
// 成功响应
{"jsonrpc":"2.0","id":7,"result":{"turn_id":"tu_01"}}
// 错误响应
{"jsonrpc":"2.0","id":7,"error":{"code":-32001,"message":"thread not found"}}
// 通知（无 id）
{"jsonrpc":"2.0","method":"item/delta","params":{...}}
// 服务端反向请求（带 id，期待客户端回 response）
{"jsonrpc":"2.0","id":42,"method":"server.request/approval","params":{...}}
{"jsonrpc":"2.0","id":43,"method":"server.request/scope","params":{...}}   // 目录外路径授权
```

**大 payload 处理**：工具结果原文不进协议帧，走 `blobs/` 并按 sha256 寻址，帧里只放 `blob_id + head + tail`（与现有 `read_blob` 一致）。

### 3.2 握手

```jsonc
// C → S
{"jsonrpc":"2.0","id":1,"method":"initialize","params":{
  "protocol_version":1,
  "client":{"name":"harness-desktop","version":"0.1.0","os":"windows"},
  "capabilities":["diff_view","file_tree"]
}}
// S → C
{"result":{
  "protocol_version":1,
  "server":{"version":"0.1.0","commit":"..."},
  "capabilities":["sandbox.namespaces","sandbox.microvm","mcp","skills"],
  "thread_id":null
}}
```

`initialize` 之前只允许 `initialize` 本身；之后才接受其他方法。主版本不一致返回 `-32000`，客户端必须提示升级，不静默降级。

### 3.3 方法表

| 方法 | 方向 | 说明 | 序列化作用域 |
| --- | --- | --- | --- |
| `initialize` | C→S | 握手、版本协商 | global |
| `thread.create` | C→S | 新建会话（绑定 **`workspaces[]`**、model、policy 快照） | global |
| `thread.resume` | C→S | 恢复已有会话，重建 live 状态（含持久 external grant） | thread |
| `thread.fork` | C→S | 从某 turn 分叉（工作区集合继承，可缩小） | thread |
| `thread.list` | C→S | 会话列表（只读） | 可并发 |
| `thread.archive` | C→S | 归档 | thread |
| `workspace.list` | C→S | 列出本 thread 的工作区（含 primary 标记、读写属性） | 可并发 |
| `scope/grant.list` | C→S | 列出已批准的 external grant（含剩余 TTL） | 可并发 |
| `scope/grant.revoke` | C→S | 撤销一条 external grant（按 path / key） | thread |
| `turn.start` | C→S | 提交用户输入；**响应只表示 accepted**，进度走通知 | thread |
| `turn.steer` | C→S | 运行中追加指令 | thread |
| `turn.cancel` | C→S | 显式取消（只有它才置 `cancelled`） | thread |
| `event.subscribe` | C→S | 从 `after_cursor` 订阅；先补历史再推实时 | thread |
| `event.history` | C→S | 按游标拉历史（只读） | 可并发 |
| `server.request/approval` | S→C | 动作审批请求，带 ticket | — |
| `server.request/scope` | S→C | **工作目录外路径授权请求**，带 ticket（复用同一审批 UI） | — |
| `approval.resolve` | C→S | 回 `allow/deny` + grant 粒度 + ticket（两种请求共用） | thread |
| `file.tree` / `file.read` | C→S | 文件浏览；**服务端按 Scopes 再校验，不信客户端路径** | 可并发 |
| `capabilities.list` | C→S | 工具 / 技能 / MCP / 沙箱能力 | 可并发 |

### 3.4 通知（Notification）

```
turn.started        { thread_id, turn_id, model, policy_digest }
turn.completed      { thread_id, turn_id, usage, finish_reason }
item/started        { thread_id, turn_id, item_id, item_type }
item/delta          { thread_id, turn_id, item_id, delta }      # 文本增量
item/completed      { thread_id, turn_id, item_id, payload }
approval.decision   { thread_id, turn_id, ticket, allow, decided_by }
scope.granted       { thread_id, path, grant, expires_at, ticket } # 目录外授权生效
scope.denied        { thread_id, path, reason }
scope.revoked       { thread_id, path, by }                       # 撤销也进时间线
thread.state        { thread_id, state, reason }
error               { thread_id?, message, recoverable }
heartbeat           {}                                          # 每 15s
```

`item_type` 枚举：`user_message` / `assistant_message` / `reasoning` / `tool_call` / `tool_result` / `file_change` / `approval` / `scope_grant` / `sub_agent` / `final`。

### 3.5 Thread 状态机

```
idle ──turn.start──> running ──need approval──> waiting_approval
                       │                              │
                       │                     resolve ──┘
                       │
                       ├──turn.cancel──> cancelled
                       ├──error────────> failed
                       └──done─────────> completed
```

- 断线**不改状态**：连接断了只存 checkpoint，thread 保持 `running` / `waiting_approval`。
- `waiting_approval` 不占 runner 名额，其他 thread 继续推进。
- 只有 `turn.cancel` 才置 `cancelled`。

---

## 4. 数据模型与持久化

### 4.1 新增对象（放在 `internal/thread`，不改 `schema.Event`）

```go
// Workspace 是一个用户工作目录（不是软件运行目录）。
// 对应现有 tools.Scope，但显式区分 Kind，避免 policy 用 Label 猜语义。
type Workspace struct {
    ID        string `json:"id"`         // ws_main / ws_1 ...
    Path      string `json:"path"`       // WSL Linux 绝对路径，已 EvalSymlinks
    Label     string `json:"label"`      // 显示名；也用于 @label/path 显式定位
    Primary   bool   `json:"primary"`    // 相对路径基准，全 thread 唯一
    Writable  bool   `json:"writable"`
    Sensitive bool   `json:"sensitive"`  // 覆盖/移动/删除要确认
}

// ExternalGrant 是一次"工作目录外授权"的结果（D12）。
type ExternalGrant struct {
    Key       string    `json:"key"`        // 对齐 policy.grantKey
    Path      string    `json:"path"`       // 授权的真实绝对路径
    Label     string    `json:"label"`      // external:<hash> 或用户自定义
    Writable  bool      `json:"writable"`   // 授权时决定，默认只读
    Grant     string    `json:"grant"`      // once / session / always
    Ticket    string    `json:"ticket"`     // 来自反向请求
    DecidedBy string    `json:"decided_by"` // human(remote)
    ExpiresAt time.Time `json:"expires_at,omitempty"`
}

type Thread struct {
    ID           string          `json:"id"`
    Workspaces   []Workspace     `json:"workspaces"`     // 至少 1 个，恰好 1 个 Primary
    Model        string          `json:"model"`
    PolicyDigest string          `json:"policy_digest"`  // 启动时快照
    State        string          `json:"state"`
    CreatedAt    time.Time       `json:"created_at"`
    UpdatedAt    time.Time       `json:"updated_at"`
}

type Turn struct {
    ID       string    `json:"id"`
    ThreadID string    `json:"thread_id"`
    RunID    string    `json:"run_id"`       // 复用现有 run 概念
    Input    string    `json:"input"`
    State    string    `json:"state"`
    Started  time.Time `json:"started"`
}

type Item struct {
    ID       string          `json:"id"`
    Cursor   int64           `json:"cursor"`   // thread 内单调，重连游标
    ThreadID string          `json:"thread_id"`
    TurnID   string          `json:"turn_id"`
    RunID    string          `json:"run_id"`
    Seq      int64           `json:"seq"`      // 原 run 内 seq，可定位 events.jsonl
    Type     string          `json:"type"`
    Status   string          `json:"status"`   // in_progress / completed / failed
    Payload  json.RawMessage `json:"payload"`
}
```

落盘：`var/threads/<threadID>/thread.json`、`turns.jsonl`、`items.jsonl`、`grants.jsonl`（external grant 追加流）。**原始 `events.jsonl` 仍是唯一事实源**；`items.jsonl` 是投影产物，删掉可由事件重建（与现有 `var/index` 的定位一致）。`grants.jsonl` 的 `always` 档同时写进现有 `~/.ai_agent/approvals.json`，与 CLI 共用撤销入口。

### 4.2 投影器

```go
// internal/appserver/projector.go
type Projector interface {
    Apply(ev schema.Event) error   // 由 event.Bus 的 Sink 调用
    Cursor(threadID string) int64
    Since(threadID string, after int64) ([]Item, error)
}
```

映射表（复用现有 `schema.EventKind`）：

| `schema.Event` | `Item.Type` |
| --- | --- |
| `run.started` | —（只更新 thread.state） |
| `llm.request` / `llm.response` | `reasoning` / `assistant_message`（`reasoning_content` 单列） |
| `tool.call` / `tool.result` | `tool_call` / `tool_result`（大结果转 blob 指针） |
| `approval.decision` | `approval` |
| `scope.granted` / `scope.denied` / `scope.revoked` | `scope_grant`（新增 EventKind，鉴权流事实源） |
| `agent.spawned` / `agent.finished` | `sub_agent` |
| `run.finished` / `run.error` | `final` + `thread.state` |

`event.Bus` 已在锁内分配 `Seq` 并同步分发，投影器作为新 Sink 加入即可（`wiring.go:openRuntime` 里 `bus.AddSink(...)` 的位置），**不改事件总线**。

### 4.3 断线续传的顺序（必须严格遵守）

1. 校验 `initialize` / 订阅权限；
2. 回放 `items.jsonl` 中 `cursor > after_cursor` 的历史；
3. 重放该 thread 所有**未过期、未解决**的 `server.request/approval`（同一 ticket，幂等）；
4. 发送 thread 当前状态快照 + token 用量；
5. 注册实时订阅。

顺序错了就会出现"审批卡片消失"或"final 重复"。

---

## 5. 关键机制

### 5.1 审批反向请求

现有 `policy.Engine.Ask` 是同步函数签名 `func(Request) Decision`（`internal/policy/auth.go:137`），天然适合接协议：

```go
// internal/appserver/remote_authorizer.go
type RemoteAuthorizer struct {
    mu      sync.Mutex
    pending map[string]*pendingApproval   // ticket -> 等待中的决策
    sender  RequestSender
    timeout time.Duration                 // 默认 10min
}
type pendingApproval struct {
    req       policy.Request
    threadID  string
    turnID    string
    itemID    string
    expiresAt time.Time
    ch        chan policy.Decision
}

func (a *RemoteAuthorizer) Authorize(ctx context.Context, req policy.Request) (policy.Decision, error) {
    ticket := newSignedTicket()           // 一次性、短期、HMAC 签名
    ch := make(chan policy.Decision, 1)
    // ...登记 pending...
    if err := a.sender.SendRequest(ctx, "server.request/approval", payload{ticket, req}); err != nil {
        return policy.Decision{Allow: false, DecidedBy: "system"}, err
    }
    select {
    case d := <-ch:            return d, nil
    case <-ctx.Done():         return deny(), ctx.Err()
    case <-time.After(a.timeout): return deny(), ErrApprovalTimeout   // fail closed
    }
}

func (a *RemoteAuthorizer) Resolve(ticket string, d policy.Decision) error {
    // 校验签名/owner/未过期/未用过 → 一次性消费 → 关闭 channel
}
```

- 响应中的 `grant` 映射到现有 `policy.GrantOnce / GrantSession / GrantAlways`，复用 `GrantStore`，不重写授权链。
- `policy.Engine.Audit` 继续写 `calls.jsonl`，UI 上的审批决策只是多一个来源标识 `human(remote)`。
- ticket **不进 URL、不进日志**，只走请求体；重放同一 ticket 返回同一结果（幂等）。
- 重连时遍历 `pending` 重新发送——这是"断线不卡死"的关键。

### 5.2 序列化作用域与租约

照 Codex 的做法，按资源串行而不是全局一把锁：

```go
type ScopeKey string
const (
    ScopeGlobal ScopeKey = "global"
)
func ThreadKey(id string) ScopeKey { return ScopeKey("thread:" + id) }
func PathKey(abs string) ScopeKey  { return ScopeKey("path:" + abs) }

// 同一 key FIFO；不同 key 可并行；读方法声明 ReadOnly 跳过排队
type Serializer struct { /* per-key goroutine + channel */ }
```

`turn.start` 前拿 thread lease（带 owner ID + version，默认 5min，每 60s 续租）；状态变更必须匹配当前 owner + version。进程崩溃后租约过期，新实例可接管；没有租约会出现两个 runner 写同一会话。

### 5.3 路径规范（WSL ↔ Windows）

- 协议层**只传 WSL Linux 绝对路径**（`/home/...`），永不传 `D:\...` 或 `/mnt/d/...` 作为工作区。
- Windows 壳负责展示转换：`\\wsl$\Ubuntu\home\<user>\...` ↔ Linux 路径；用 `wslpath -u/-w` 或等价规则。
- 服务端**再次**用现有 `tools.Scopes` 校验所有路径（`wiring.go:buildToolset` 已建好），不信任客户端。
- 命令 `exec` 仍走白名单 + 元字符拦截；Windows 侧不做任何本地命令执行，全部发 RPC。

### 5.4 幂等

- 每个客户端请求带 `client_message_id`，在 thread 内唯一；重复提交返回同一 `turn_id`，不重复执行。
- 工具执行前落 checkpoint（tool.call 的 id + 参数），执行后落结果；恢复时按"下一个待分发工具索引"继续，跳过已完成工具。
- 这与现有 `event.Replay` 的 seq 连续性校验衔接：`Replay` 负责验，`checkpoint` 负责跳。

---

## 6. 多工作目录与工作目录外授权

这两件事看起来像，其实是完全不同的两道闸：

| | 多工作目录（D11） | 工作目录外授权（D12） |
| --- | --- | --- |
| 语义 | 会话开始前声明的**稳定工作区集合** | 运行中遇到白名单外路径的**临时放行** |
| 时机 | `thread.create` 一次定死 | 工具调用触发，人工批准 |
| 是否进 system prompt | **进**（稳定前缀，参与缓存命中） | **不进**（否则前缀失效，详见 6.4 节） |
| 生命周期 | 整个 thread | once / session / always(30d) |
| 风险档 | 按动作类型判（低/中） | 一律 high，逐次确认 |
| 撤销 | 只能 fork 新 thread 时缩小 | `scope/grant.revoke` 或 `-approvals-revoke` |

### 6.1 现状与缺口

现有代码已经做了大半，但有三处必须改：

1. `tools.Scopes`（`internal/tools/scope.go:34`）已经是「primary + extra []Scope」结构，`Resolve` 也支持绝对路径落任一 Scope——**多工作目录的数据结构是现成的**，只是 `wiring.go:buildToolset` 目前只塞了 skills/memory/data 三个软件目录，没有把用户工作区数组传进去。
2. `policy.autoAllowed`（`internal/policy/auth.go:213`）写死了 `req.Scope == ScopeWorkspace`（字面量 `"workspace"`）。一旦多个工作区用不同 Label（`repo-a`、`repo-b`），**自动放行会全部失效**，每个写操作都弹确认。必须把「类别」和「显示名」拆开。
3. `Scopes.Resolve` 对白名单外路径是硬拒绝（返回 error），没有任何运行时授权通道——这是 D12 要补的。

### 6.2 多工作目录设计

**引入 Kind 标注**（放 `internal/policy`，不放 `tools`，延续 `policy.Target` 的反向依赖纪律）：

```go
type ScopeKind string
const (
    ScopeKindUser     ScopeKind = "workspace"  // 用户工作区：可读写
    ScopeKindSoftware ScopeKind = "software"   // skills/memory/data：Sensitive
    ScopeKindExternal ScopeKind = "external"   // 运行时授权：默认只读
)

// policy.Target 增加 Kind（可选字段，空值按 User 处理，保持 CLI 行为不变）
type Target struct {
    Kind      ScopeKind
    Dir       string
    Label     string
    Writable  bool
    Sensitive bool
}

// tools.Scope 增加 Kind 字段，Target() 原样透传
```

`autoAllowed` 改为按 Kind 判断，不再按 Label 字符串：

```go
func autoAllowed(req Request) bool {
    if req.Kind != ScopeKindUser {   // 软件目录与目录外授权永不自动放行
        return false
    }
    if req.Level == RiskLow { return true }
    return req.Level == RiskMedium && req.Reversible   // Scope 条件由 Kind 取代
}
```

**路径解析规则**（保持现有行为 + 一个显式增强）：

- 相对路径 → **只在 primary 工作区**解析（与现有 `Scopes.Resolve` 一致，避免歧义）。
- 绝对路径 → 落在任一工作区即可，返回它实际命中的那个 Scope（决定 Writable/Sensitive/Kind）。
- 可选增强 `@label/path`：显式指向某个工作区，便于模型在多 root 下消歧；v1 先靠 system prompt 里的绝对路径清单，不引入新语法。
- 两道 symlink 闸（`resolvePath` 的 `filepath.Rel` + `EvalSymlinks`）对每个工作区都生效，不因多 root 放宽。

**装配改动**（`cmd/harness/wiring.go`）：

```go
// thread.create 的 workspaces[] 转成 tools.Scope：
userScopes := make([]tools.Scope, 0, len(thread.Workspaces))
for _, ws := range thread.Workspaces[1:] {   // [0] 是 primary，NewScopes 已收
    userScopes = append(userScopes, tools.Scope{
        Dir: ws.Path, Label: ws.Label, Kind: policy.ScopeKindUser,
        Writable: ws.Writable, Sensitive: ws.Sensitive,
    })
}
appScopes := []tools.Scope{ /* 现有 skills / memory / data，Kind=Software */ }
scopes, _ := tools.NewScopes(thread.Workspaces[0].Path, append(userScopes, appScopes...)...)
```

`Scopes.Prompt()` 已经会把所有目录列成 `## accessible directories` 段——**这正是稳定前缀的一部分**，所以工作区必须在 `thread.create` 时定死。会话中途 `workspace.add` 会重写这条 prompt、打断缓存，v1 明确禁止，改为引导用户走 D12 的外部授权。

**exec 的工作目录**：多工作区下 `exec` 默认在 primary 执行；`turn.start` 可带 `cwd_workspace_id` 指定哪一个。沙箱的 `Spec.WorkDir` 按此设置；`namespaces` 后端要把所有工作区 bind mount 进去，`microVM` 同理多挂——**注意现有 microVM 的遮罩规则：若工作区在用默认遮罩路径的祖先下会自动让路，多挂时这条要逐个校验**。

**子 agent 与并行**：`spawn_agent` 的 `WriteScope` 必须按工作区裁剪，子 agent 默认只能写父 task 声明的那个工作区，不能继承全部 root。`Serializer` 的 `PathKey` 按绝对路径排队，跨工作区的并行写仍受 `WriteScope` 冲突检测约束。

### 6.3 工作目录外授权设计

**双闸模型**（务必分清，否则会出现"授权了却还是不能做"的困惑）：

```
第一闸：路径闸 —— 这个路径能不能碰？   tools.Scopes.Resolve
第二闸：动作闸 —— 碰了之后能不能写/删/执行？ policy.AssessFile → Engine
```

外部授权**只开第一闸**，第二闸照常走。例如批准了 `/tmp/x` 只读，随后 `delete /tmp/x` 仍会被 `AssessFile` 判 needs-approval（或只读硬拒）。UI 文案要说清这一点。

**触发与批准时序**：

```mermaid
sequenceDiagram
    participant M as 模型(tools)
    participant S as Scopes
    participant A as appserver/ScopeApprover
    participant U as 客户端用户
    M->>S: ResolveWithApproval(ctx, "/etc/hosts")
    S->>S: 不在任何 Scope → 词法/symlink 校验
    S->>A: Approve(path, op=read, want=once)
    A->>U: server.request/scope {ticket, path, op, risk, suggest}
    U-->>A: approval.resolve {ticket, allow, grant=session}
    A-->>S: Decision{Allow, Grant}
    S->>S: 临时加入 session external Scope
    S-->>M: 返回绝对路径 + Scope(Kind=External, Writable=false)
    Note over S,M: 工具结果里附一句"该路径已授权，可用绝对路径重试"
```

**接口设计**（不改 CLI 路径的 `Resolve` 签名，新增一个方法，CLI 行为完全不变）：

```go
// tools/scope.go
type PathApprover interface {
    Approve(ctx context.Context, path string, op string, want policy.Grant) (policy.Decision, error)
}

func (s *Scopes) WithApprover(a PathApprover) *Scopes   // 返回副本；CLI 不装，daemon 装
func (s *Scopes) ResolveWithApproval(ctx context.Context, p string) (string, Scope, error)
```

`ScopeApprover`（`internal/appserver/scope_approver.go`）复用 `RemoteAuthorizer` 的 `pending` 表和 ticket 机制，只换 method 名与 payload；**重连时与审批一起重放**，否则等待中的路径授权会卡死（同 5.1 节）。

**授权粒度与安全约束**：

- **默认授权到文件本身**，UI 可让用户升级到其父目录（明确显示路径与影响面）；禁止授权 `/`、`/home`、`/mnt`（范围过大，直接拒绝，不给"是"按钮）。
- 敏感路径清单（复用沙箱的 `mask_paths` 判定：`~/.ssh`、`~/.aws`、`~/.gnupg`、`/etc/shadow`、docker socket、`/proc`、`/dev`）**即使批准也只给只读**，写/删/执行一律 hard deny。
- `Writable=true` 必须用户在卡片上单独勾选，默认只读；`always` 档写 30 天到期（复用现有 `defaultGrantTTL`），不允许"永久"。
- external scope **不进 system prompt**：批准后在工具结果文本里追加一句"该路径已获授权，可用绝对路径继续"，模型下一次调用自然能解析——这样前缀缓存不受影响。
- 授权决策写 `calls.jsonl`（`kind: approval.decision`，`category=external-scope`）+ `grants.jsonl` + `scope.granted` 事件（进 UI 时间线，可追溯"谁在什么时候开了哪个路径"）。
- 撤销：`scope/grant.revoke` 走 `GrantStore.Revoke(path)`，`always` 档同步落盘；session 档仅内存，daemon 重启即失效——**UI 必须显示"重启后失效"**，不能让用户误以为是持久的。
- 被拒绝的路径在同一 thread 内持续有效（现有 `GrantStore` 已有"拒绝后不再重复问"的语义），不反复弹卡片。

**与沙箱的边界**：外部授权只放开**文件工具**的路径闸，不改变 `exec` 沙箱的隔离。若当前 `backend=namespaces` 且目标路径被 tmpfs 遮罩，授权后仍然访问不到——`scope.granted` 通知里要附带 `sandbox_visible: true/false`，UI 如实提示，不能让用户误以为授权即等于可用。

### 6.4 system prompt 的稳定性约束（关键）

现有项目在做缓存命中率治理（[cache-hit-rate-plan.md](cache-hit-rate-plan.md)），system prompt 是第一段前缀，任何改动都会让命中点前移。因此：

1. `workspaces[]` 在 `thread.create` 时冻结，`thread.fork` 可以**缩小**但不可新增（缩小同样会改 prompt，fork 本身是新会话，可接受）。
2. 外部授权**绝不**改写 `Scopes.Prompt()` 的输出；只通过工具结果通知模型。
3. `thread.resume` 恢复时，持久 external grant 从 `grants.jsonl` 读回并装进 Scopes，但**不写回 prompt**——恢复后的 prompt 必须与首次逐字节一致。

违反这三条的后果不是"功能不对"，而是"每次授权都打穿前缀缓存、token 成本悄悄上涨"。

---

## 7. Windows 客户端（`client/desktop/`）

### 6.1 边界

**壳里不放任何 agent 逻辑**。Wails 主进程只做三件事：

1. 调 `harnessd start --if-needed` / `attach`（启动子进程，接 stdio）；
2. 把 JSON-RPC 帧转成前端可消费的事件；
3. 提供本机文件选择、通知、窗口管理等 OS 能力。

前端（React/Vue 均可，建议简单起见用原生 TS + Vite）负责：

- 会话列表（thread.list + thread.state 实时更新）
- 事件时间线（item/delta 增量渲染，reasoning 与 tool 分区）
- 审批卡片（显示 `policy.Request.Summary / Details / Preview`，四个按钮：once / session / always / deny）
- **工作区面板**（`workspace.list`）：显示每个 root 的 label / 路径 / 读写属性 / primary 标记；路径用 `\\wsl$\` 展示，点击在资源管理器打开
- **目录外授权卡片**（`server.request/scope`）：显示目标路径、操作类型、风险档、"默认只读"勾选框，以及 `sandbox_visible` 提示；与动作审批复用同一个卡片组件，只换文案
- **授权管理**（`scope/grant.list` / `scope/grant.revoke`）：列出已批准路径、TTL 倒计时、撤销按钮；session 档明确标注"daemon 重启后失效"
- diff 与文件树（file.tree / file.read，内容从服务端取；文件树根是工作区列表，不写死单 root）
- 连接状态指示（heartbeat 超时 45s 显示"daemon 失联"）

### 6.2 安全约束（Wails/WebView2）

- WebView 加载本地资源，不加载远程 URL；任何远程内容必须在无 IPC 的独立视图。
- 暴露给前端的命令用**窄动词**：`approve(ticket, grant)`、`sendTurn(text)`、`openFile(path)`、`revokeScope(key)`；绝不暴露 `exec(command)` 或 `writeFile(path, data)` 这类通用能力。
- **目录外授权不得由前端自行放行**：前端只能把用户选择回传，`Scopes` 的临时加入只发生在 daemon 侧校验之后。
- 每个 IPC handler 校验来源与参数；签名 + 自动更新做成 release-blocking（Win10/11 SmartScreen 会拦未签名包）。

---

## 8. Web 端（`client/web/`）

- daemon 内嵌静态资源（Go `embed`），由 Gateway 在 `127.0.0.1:<port>` 提供，页面加载时从 `location` 旁边的 `/api/token` 拿短期会话 token（首次需在本机确认一次，产生 24h token）。
- 一条 WebSocket 承载所有 thread：`?thread=<id>` 订阅，事件带 `event: thread:<id>` 前缀。
- 浏览器断线用 `Last-Event-ID` 等价的 `after_cursor` 重连；服务端按第 4.3 节顺序补。
- 多标签页共享同一 thread 时，审批只能有一方 resolve（ticket 一次性）；其他标签收到 `approval.decision` 后移除卡片。
- 远端访问（手机/外出）后置：用出站中继，token 绑定用户身份，且必须有发送者白名单——不重演 WorkBuddy「拿到 Bot Token 就能驱动你电脑」的坑。

---

## 9. 安全设计清单

| 项 | 做法 |
| --- | --- |
| api_key | 只在 daemon 侧，沿用现有 `config.local.json` / env 文件（600 权限）；客户端永不接收 |
| 会话 token | 短期（24h）、可撤销、绑定 clientId；仅用于 TCP/WebSocket，unix socket 靠 0600 权限 |
| socket | `/run/user/<uid>/harnessd.sock`，0600；启动校验，权限不对就拒绝 |
| 审批 | 反向请求 + HMAC 签名 ticket + 一次性 + 超时 fail closed；动作审批与目录外授权共用此机制 |
| 路径 | 服务端 Scopes 二次校验；协议只传 Linux 绝对路径；多工作区逐 root 做 symlink 逃逸校验 |
| 工作区 | 相对路径只落 primary；子 agent 的 WriteScope 是父的子集；跨区并行写按绝对路径排队 |
| 目录外授权 | 默认只读、默认到文件级、禁授权 `/`、`/home`、`/mnt`；敏感路径只读 hard deny；always 档 30 天到期；可撤销且进审计 |
| 前缀缓存 | 工作区在 create 时冻结、external grant 不进 system prompt、resume 的 prompt 逐字节一致 |
| 沙箱 | UI 显式展示 `backend=local (fallback: ...)`；不允许通过界面静默降级 |
| 模式 | 提供 Ask / Plan / Craft 三档，默认 **Ask**（对齐 WorkBuddy 的坑） |
| 脚本 | 不在后台生成并执行脚本；所有执行仍走现有 `exec` 白名单 |
| 脱敏 | Web 展示工具结果时复用 `-record` 的脱敏规则，密钥正则剔除 |

---

## 10. 实施计划

| 阶段 | 交付 | 涉及文件 | 验收 |
| --- | --- | --- | --- |
| **M0 契约** | `docs/protocol-v1.md`（从本方案第 3 节抽出）+ `api/protocol.schema.json`；工作区与 external grant 字段一并签字 | `docs/`、`api/` | 协议字段签字，不改字段就能写代码；仓库/模块边界按 2.2 节落地 |
| **M1 内核服务化** | `internal/thread`、`internal/appserver`（projector / serializer / lease / remote_authorizer）、`cmd/harnessd serve` 骨架；**含 ScopeKind 改造** | 新增 3 包 + 1 cmd；`wiring.go` 加一个 Sink；`policy/risk.go`、`policy/auth.go`、`tools/scope.go` 小改 | Go 测试客户端跑通 fake run；**两工作区下 `write` 不再逐次弹确认**（验 autoAllowed 按 Kind 生效） |
| **M2 重连与审批** | `event.subscribe` 游标补拉、pending 重放、ticket、lease | `internal/appserver` | 断线重连不丢审批；重复 `client_message_id` 不重复执行；多标签只有一个能批 |
| **M2.5 目录外授权** | `PathApprover`、`ResolveWithApproval`、`scope_approver.go`、grants.jsonl、敏感路径清单 | `internal/tools/scope.go`、`internal/appserver/scope_approver.go` | 相对/绝对/越界三路径各一用例；越界经 UI 批准后可读写、拒绝后本 thread 不再问；system prompt 逐字节不变（缓存断言） |
| **M3 WSL↔Windows 通道** | `harnessd start/attach/status`、Windows 启动脚本、路径转换 | `cmd/harnessd/lifecycle.go`、`scripts/` | Win10/11 上 `wsl.exe` 方式连上；daemon 重启后自动重连；多工作区路径在壳里能正确显示/打开 |
| **M4 桌面薄壳** | Wails 壳 + 会话列表/时间线/审批卡片/**工作区面板**/**授权管理**/文件树 | `client/desktop/`（独立 go.mod） | 用 UI 完整审批一次 `delete`；用 UI 批准一次工作区外只读访问并可在时间线看到 `scope.granted`；日志有 `decided_by=human(remote)` |
| **M5 Web 遥控** | Gateway + 内嵌 Web UI + 单流多路复用 | `internal/appserver/gateway.go`、`client/web/` | 多标签看同一 thread 不重复 final；关标签任务继续跑 |
| **M6 发布硬化** | 签名、自动更新、灰度、会话 token 撤销 | `client/desktop/`、`deploy/` | 模拟 token 泄露无法驱动 agent；升级失败可回滚 |

**M1 之前不写 UI 代码。**

---

## 11. 测试策略

- **协议层**：golden JSONL 帧对比（请求/响应/通知各一组），加 `protocol_version` 不兼容测试。
- **投影器**：用 `cases/` 里已录制的事件回放，断言 `Item` 序列与 cursor 连续。
- **审批**：三态覆盖——resolve allow / resolve deny / 超时 fail closed；重放同一 ticket 幂等。
- **多工作区**：①相对路径落 primary；②绝对路径落第二个 root 且 `autoAllowed` 生效（不再逐次问）；③symlink 从 A 指向 B 之外被拒；④`~/.ai_agent` 软件目录写仍要人批；⑤exec 的 cwd 跟随 `cwd_workspace_id`；⑥子 agent 写越出 WriteScope 被拒。
- **目录外授权**：三态（批准 / 拒绝 / 超时）+ 三种粒度（once/session/always）；批准后同路径不再问、拒绝后同 thread 不再问；试授权 `/` 与 `~/.ssh` 必须 hard deny；`scope/grant.revoke` 后再次访问重新弹卡片。
- **缓存不变量**：授权前后取 system prompt 的 sha256，断言逐字节相同；`thread.resume` 后同样断言（防止有人"顺手"把 grant 写进 prompt）。
- **重连**：随机断流注入，断言 `items` 无重复 `final`、未决审批**与未决 scope 请求**都能收到。
- **并发**：两个客户端同时 `turn.start` 同一 thread，断言只有一个被执行（lease + serializer）；两个客户端同时批同一 ticket，只有一个成功。
- **端到端**：在 WSL 里跑 `bash scripts/verify.sh`（现有 gofmt/vet/build/test），Windows 侧单独跑壳的构建脚本。

---

## 12. 风险与未决

| 风险/未决 | 处理 |
| --- | --- |
| Wails 需要 CGO，与"纯 Go"约束冲突 | 客户端独立 go.mod + build tag 隔离；daemon 保持纯 Go |
| WSL2 项目当前在 `/mnt/d`，性能坑未解决 | M1 前先迁到 `~/code/`，否则所有联调都会被 9P 拖慢；**多工作区联调只会放大 9P 问题** |
| Go 不读 Windows 系统代理 | daemon 配置里显式支持 `HTTP_PROXY`/`HTTPS_PROXY`，启动时打印实际值 |
| microVM / namespaces 在客户端不可用 | capabilities 在 `initialize` 里如实上报；UI 禁用不可用选项，不隐藏差异 |
| daemon 长期驻留的内存/日志增长 | 日志沿用 100MB×7 轮转；thread 归档后 items 可压缩；加空闲退出开关 |
| 协议一旦发布就难改 | M0 把字段定死；新增能力走 capabilities 协商，不改既有字段语义 |
| **多工作区 × 沙箱**：namespaces/microVM 需要多挂目录，遮罩规则可能与工作区冲突 | 工作区祖先让路规则逐个校验；某工作区挂不进去时 thread 启动失败并列出原因，不静默少挂 |
| **外部授权 × 沙箱**：授权了但路径被 tmpfs 遮罩，用户以为授权失效 | `scope.granted` 带 `sandbox_visible`，UI 明示；不把"授权"伪装成"一定能访问" |
| **外部授权的 prompt 纪律靠自觉** | 写成单测（system prompt sha256 断言），不靠 code review；这是最容易被"顺手改一下"破坏的不变量 |
| `ScopeKind` 改动影响现有 CLI | 新字段留空按 `ScopeKindUser` 处理；`ResolveWithApproval` 是新增方法，原 `Resolve` 不动；`scripts/verify.sh` 全绿才算过 |
| **客户端 module 名写错导致 `internal/protocol` import 失败** | module 名必须保留 `github.com/zouyilin0911/agent-harness/` 前缀 + `replace => ../..`；CI 加一条 import 检查，别等本地跑才发现问题 |
| 同仓库但 Wails 依赖污染主模块 | 独立 go.mod + CI 两条 job；主模块 go.mod 禁止反向 require 客户端 |
| 仓库同时存在 ext4 与 `/mnt/d` 两份 checkout | 明确 ext4 为真源；Windows 侧只构建壳，不做第二份完整 clone |

---

## 附：与调研报告的对应

| 借鉴对象 | 本方案落点 |
| --- | --- |
| Codex App Server | 第 2 节整体架构、第 3 节三原语、第 5.1/5.2/4.3 节反向请求与 rejoin |
| DeepSeek Harness | 第 7.1 节"壳只做壳"、第 4.1 节事件日志即事实源 |
| Gemini CLI | 第 3.3 节 capabilities 协商、第 9 节策略优先级显式化 |
| Claude Desktop WSL | 第 5.3 节路径规范、第 10 节 WSL 一等支持 |
| WorkBuddy | 第 9 节模式三档、发送者白名单、不静默执行脚本 |
| Antigravity | 第 5.3 节代理环境变量；第 9 节沙箱能力不静默失效 |
| 多工作区设计 | 现有 `tools.Scopes` 多 root 结构 + `policy.ScopeKind` 类型化标注（第 6.2 节） |
| 目录外授权 | Codex 反向请求模式 + 现有 `GrantStore` / `defaultGrantTTL`，双闸模型（第 6.3 节） |
