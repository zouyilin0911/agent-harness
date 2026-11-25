# MCP 客户端接入

> 目标：把外部 MCP 服务器上的工具，变成和内置工具一样可调用的 `tools.Tool`，
> 但隔离方式与 skills 不同——MCP 服务器是**独立进程**，能力边界由它自己决定。
> 状态：stdio 已实现（2026-11-24）；远程 HTTP/SSE 未实现。

---

## 1. 为什么按 skills 的形状做

skills 的经验是：**能力是文件、可列举、可审阅、装进软件目录**。
MCP 复用同一套形状，只是"文件"从脚本换成了启动配置：

```
~/.ai_agent/mcp/servers/<name>/        # 或项目 .mcp/<name>/
├─ server.json      # command / args / env / timeout / enabled
└─ （可选）启动脚本、requirements 等伴随文件
```

差别在**信任模型**：

| | skills | MCP |
| --- | --- | --- |
| 执行体 | 我们 exec 的脚本，参数走 stdin JSON | 服务器自己的进程，协议是 JSON-RPC |
| 沙箱 | 复用 `sandbox.ArgvRunner`（白名单 + 超时） | 无（进程用自己全部权限） |
| 安装 | 目录 / 归档 / URL / git | 目录 / 单个 `.json` / 内联 JSON |
| 验证 | 静态检查 + 可选冒烟 | `-mcp-test` 真连一次 |

所以 MCP 的安装只走人工 CLI，不在 run 中自动进行：`command` 会被直接 `exec`，
装一个服务器等价于信任它的代码。

---

## 2. 协议实现（stdio）

一轮生命周期：

```
Start(command, args, env, cwd)
  → initialize {protocolVersion:"2024-11-05", capabilities:{}, clientInfo}
  ← {serverInfo, capabilities, instructions?}
  → notifications/initialized
  → tools/list（支持 cursor 翻页，最多 20 页）
  → tools/call {name, arguments}
  ← {content:[{type:"text"|"image"|"resource"}], isError?}
Close(): 关 stdin → 等 2s → 强杀
```

实现要点：

1. **换行分隔的 JSON-RPC**（MCP stdio 的规定，不是 LSP 的 Content-Length）；
2. **单读协程 + pending map**：请求/响应按 id 配对，`ctx` 超时只影响这一次调用；
3. **stdout 噪声容忍**：解析失败的行直接跳过（很多服务器会往 stdout 打日志）；
4. **stderr 留尾 2KB**：进程崩溃时把 stderr 拼进错误信息，否则只有"exited"没法排查；
5. **进程退出**：`cmd.Wait` 关闭 `done`，所有挂起请求立刻失败，不会卡住整个 run。

---

## 3. 工具适配

- 名字：`mcp_<server>_<tool>` → 小写、非 `[a-z0-9_]` 归一化成 `_`、最长 64 字符；
  归一化后撞名（同一服务器里 `a.b` 与 `a-b`）保留先注册的，另一个记日志跳过。
- 描述：服务器给的 `description` + `(external tool from mcp server "x")`，
  让模型知道这是外部能力、失败要换路。
- schema：原样透传 `inputSchema`，只补 `type: object` / `properties: {}` 兜底。
- 结果：`text` 块拼接；`image` 只留 `[image/png omitted, N base64 chars]`（避免把 base64 灌进上下文）；
  `resource` 留 URI；超过 8KB 截断并标 `Truncated`。
- 失败：JSON-RPC error 与 `isError: true` 都变成 `Result.IsError`，模型自己决定重试或换路。

---

## 4. 生命周期与失败策略

- 启动时逐个连接，**单点失败不阻塞启动**：哪个服务器起不来就只少那几个工具；
- `enabled: false` 的服务器只登记不启动，方便先把配置放进去；
- 服务器进程在 run 期间常驻（避免每次调用都冷启动 npx），run 结束统一关闭；
- `-mcp-list` 只读配置（不起进程），`-mcp-test` 才真连——排查"装了但没出现"先跑 test。

---

## 5. 没做的事

- 远程传输（Streamable HTTP / SSE）与会话恢复；
- MCP resources / prompts / sampling（当前只用 `tools/*`）；
- 每个服务器的工具白名单与 policy 分层（现在全量注册）；
  MCP 工具调用尚未接入授权链（`internal/tools/auth.go`），见 TODO #12 d；
- 服务器进程的资源限制（内存 / CPU），需要沙箱化时再补。
