# Go Agent Harness 代码执行沙箱选型调研

> 抓取/实测时间：**2026-11-22**（Asia/Shanghai）。所有 star 数来自 `api.github.com/repos/*` 当次返回；所有仓库存在性已逐个 HTTP 校验，**301 重定向的仓库按最终 canonical 名记录原委**。
> 环境：Windows 11 + WSL2（Ubuntu-22.04，kernel `5.15.146.1-microsoft-standard-WSL2`）。
> 标注约定：**实测**＝本机跑过；**官方口径**＝厂商/README 自述，本次未复现；**未验证**＝我没拿到一手证据。本文不含任何未注明来源的数字。

---

## 1. 需求画像

### 1.1 要隔离的四类资源

| 维度 | 具体威胁 | 本项目要求 | 备注 |
| --- | --- | --- | --- |
| 文件系统 | agent 误删/改写仓库外的文件；读取 `~/.ssh`、`~/.aws`、`.env` | **必须**：只能看到挂载进去的工作目录 + 少量只读系统路径 | 写路径白名单比读路径白名单更重要 |
| 网络 | 数据外传、拉取未知脚本、`curl \| sh`、挖矿 | **必须**：默认 deny，按任务开放域名/端口 | 出网白名单是成本最低、收益最高的一道墙 |
| 进程 | fork bomb、常驻后台进程、`kill` 宿主进程 | **必须**：PID/进程数上限、超时强杀、进程组一起杀 | Go 里 `exec.CommandContext` 只杀直接子进程，杀不干净进程组 |
| 资源 | CPU 打满、内存 OOM 拖垮宿主、磁盘写满 | **必须**：CPU/内存/磁盘配额 | 磁盘配额最容易被忽略 |

### 1.2 威胁模型：两档，别用一套打天下

| 档位 | 输入来源 | 攻击者能力 | 需要的隔离强度 |
| --- | --- | --- | --- |
| **A. agent 自写代码** | 你自己写的 harness + 大模型生成 | 模型幻觉、写错命令、删错目录；**没有**针对性越狱动机 | 进程 + 文件系统 + 网络边界够用；namespace 级足够 |
| **B. 用户上传不可信代码** | 第三方租户/同事的仓库、CI 里的 PR | 有动机、会主动找内核/Runtime 提权漏洞 | 需要**内核边界**：用户态内核（gVisor）或 microVM |

**关键判断**：个人项目阶段（用户当前状态）几乎全是 A 档；但 A 档方案必须能**平滑升级**到 B 档，否则将来换沙箱＝重写执行层。所以第 5 节的接口设计比第 4 节的选型更值钱。

### 1.3 性能预算

- 每任务冷启动目标 **< 3s**（含沙箱创建 + 首次 exec）。
- 实测口径定义：从 `Create()` 调用到第一条 `Exec()` 返回 `echo ok`，不含镜像首次 pull。
- 推论：**镜像 pull 必须走预热/缓存**，任何"每次任务新建容器并 pull 镜像"的设计都必然破 3s。

### 1.4 本机实测环境（直接决定选型）

| 探测项 | 命令 | 结果 | 影响 |
| --- | --- | --- | --- |
| WSL 里 docker | `wsl docker version --format '{{.Server.Version}}'` | ❌ **`The command 'docker' could not be found in this WSL 2 distro`**（Docker Desktop 的 WSL integration 没开，WSL 内只能看到 `/mnt/c/.../docker.exe`） | WSL 里**不能**直接跑容器 |
| Windows docker CLI | `docker.exe version` | ⚠️ CLI 存在（`C:\Program Files\Docker\Docker\resources\bin\docker.exe`），但 **daemon 未运行**：`open //./pipe/docker_engine: The system cannot find the file specified` | 装了 Docker Desktop ≠ 能用；需手动启动 |
| Docker Desktop | 进程探测 + `Test-Path` | 已安装，**进程未启动**；WSL 发行版列表有 `docker-desktop`（Stopped） | 属"一次性开关"成本，不是架构成本 |
| WSL 内工具 | `command -v` | `go`、`bwrap`、`nsjail`、`runc`、`crun`、`podman`、`firecracker`、`runsc` **全部 MISSING**；`unshare`、`gcc`、`make` 存在 | 纯 namespace 方案只剩 `unshare` 裸用 |
| user namespace | `unshare -Ur --mount true` | ✅ **OK** | bubblewrap/nsjail 类方案在 WSL 内可行（需自行安装） |
| KVM | `ls -l /dev/kvm` | ✅ `crw-rw---- root:kvm 10,232`；`/proc/cpuinfo` 里 `vmx` 出现 32 次 | microVM 有硬件基础（WSL 已开嵌套虚拟化） |
| cgroup | `stat -fc %T /sys/fs/cgroup` | `tmpfs`（**非** cgroup2 unified） | cgroup v2 风格的资源限制在 WSL 内不完全一致，容器内测资源配额要在真 Linux 上复核 |
| 宿主资源 | `nproc` / `free -m` | 16 vCPU / 15.9 GiB RAM / `D:\` 剩 84G | 够跑 1~3 个并发沙箱 |

**2026-11-29 追加实测**：`/dev/kvm` 在、但当前 uid 无写权限（`KVM_NOT_WRITABLE`，
用户不在 kvm 组），所以 microVM 路线在本机暂时跑不起来；`unshare -U -r -m -n -p -f` 可用，
但 userns 内 bind mount 宿主 `/usr` 报 EPERM（`remount /` 同样 permission denied），
因此落地实现选择了「userns + tmpfs 遮罩」而不是 chroot/bwrap 的 allowlist 挂载。
见 `internal/sandbox/jail.go`。

**一句话结论**：这台机器上"跑容器"当前是**关闭状态**（Docker daemon 没起），但**不是不可用**——Docker Desktop 一句话能拉起。而 **microVM 路线（KVM 在位）反而是开箱可用度更高的**。这个反直觉结论直接影响了第 4 节的推荐。

---

## 2. 候选方案逐个评估

### 2.1 Docker SDK for Go（容器 + 卷 + 网络 + cgroup 限额）

**先说一个 2026 年必须知道的变化**：老的 `github.com/docker/docker/client` 已经不是现在该 import 的路径了。`github.com/docker/docker` 现在 **301 重定向到 `moby/moby`**（72,302 stars，Apache-2.0，2026-11-20 仍在提交）。客户端拆成了独立 Go module：

客户端是独立 module：`github.com/moby/moby/client`（`client/go.mod`，go 1.24）；API 类型在 `github.com/moby/moby/api`；仓库根是 `module github.com/moby/moby/v2`（go 1.26.8）。

**真实 API 调用形态**（本次逐个读了 `client/container_create.go`、`container_start.go`、`container_exec.go`、`api/types/container/hostconfig.go` 源码后写成，**不是凭记忆**）：

```go
import (
    "context"
    "github.com/moby/moby/client"
    "github.com/moby/moby/api/types/container"
)

cli, _ := client.New(client.FromEnv) // 支持 DOCKER_HOST / DOCKER_API_VERSION + 版本协商
pids := int64(64)
mem  := int64(512 << 20)

created, err := cli.ContainerCreate(ctx, client.ContainerCreateOptions{
    Name:  "agent-" + taskID,
    Image: "agent-runner:latest",          // 预热好的本地镜像，绝不现场 pull
    Config: &container.Config{
        Cmd:        []string{"sleep", "infinity"}, // 常驻，后续用 Exec 复用
        WorkingDir: "/work",
        Env:        []string{"HOME=/work"},
    },
    HostConfig: &container.HostConfig{
        Binds:         []string{hostWorkDir + ":/work"}, // 只挂工作目录
        NetworkMode:   "none",                            // 默认断网；要网时切自定义 bridge
        ReadonlyRootfs: true,
        AutoRemove:    true,
        Resources: container.Resources{                   // HostConfig 内嵌 Resources 字段（源码 L411/L463）
            NanoCPUs:  int64(1_000_000_000),              // 1 vCPU = 1e9
            Memory:    mem,                               // 512 MiB
            PidsLimit: &pids,                             // 防 fork bomb
        },
    },
})
if err != nil { return err }
if _, err := cli.ContainerStart(ctx, created.ID, client.ContainerStartOptions{}); err != nil { return err }

// 复用同一容器跑多条命令
execRes, err := cli.ExecCreate(ctx, created.ID, client.ExecCreateOptions{
    Cmd: []string{"sh", "-lc", userCmd}, WorkingDir: "/work",
    AttachStdout: true, AttachStderr: true,
})
_ = execRes.ID // 再用 ExecAttach 拿输出、ExecInspect 拿 ExitCode
```

- **隔离强度**：中。共享宿主内核，靠 namespace + cgroup + capability 收敛。默认 seccomp/AppArmor 能挡大部分"手滑"，挡不住有动机的内核提权。
- **冷启动**：官方口径/未实测。经验区间是"本地镜像已存在时百毫秒级，含 pull 则是秒到分钟级"。**本机未能实测——daemon 没起**（见 1.4）。
- **Go 集成**：成熟度最高的一档。上面那套 API 就是官方维护的 module，文档齐、类型全、`FromEnv` 直接吃环境变量。
- **文件/网络/配额**：三样全支持。文件靠 `Binds`/`Mounts`；网络靠 `NetworkMode: none` 或自建 `bridge` + iptables/`--network` 策略；配额靠 `Resources`（CPU/内存/PIDs），磁盘配额的 `StorageOpt` 依赖 storage driver，**不保证可用**。
- **运维**：需要 Docker daemon。这一条在 Windows+WSL 上就是"必须先开 Docker Desktop"，且 WSL 内要开 integration。
- **适用**：本地开发主力 + 有 daemon 的生产机。**最省心的通用解**。

### 2.2 gVisor（`runsc` 作为 OCI runtime 接入）

- 仓库：`gvisor/gvisor`，**20,075 stars**，Apache-2.0，Go，2026-11-21 仍在提交（`github.com/google/gvisor` 现 **301 → `gvisor/gvisor`**，org 迁移了）。
- 定位（README 原文）：Go 写的**用户态应用内核**，实现 Linux 系统调用接口；提供 OCI runtime `runsc`，可插进 Docker 和 Kubernetes。**它既不等于 seccomp 过滤器，也不等于 VM**。
- **集成方式**：不写 Go 代码接 gVisor，而是 `runsc` 装到 PATH + `daemon.json` 配 `"runtimes": {"runsc": {"path": "/usr/local/bin/runsc"}}`，然后**仍然用 2.1 的 Docker SDK**，只在 `HostConfig.Runtime = "runsc"`。集成成本几乎为零，收益是系统调用面收窄到用户态内核。
- **隔离强度**：高（比裸容器高一个数量级）。适合 B 档威胁模型。
- **冷启动**：官方口径/未实测；比 runc 略慢（多一层 ptrace/KVM 平台），通常仍在亚秒~秒级。
- **配额/文件/网络**：完全沿用 Docker 那套，无缝继承。
- **运维**：多装一个二进制 + 改一行 daemon 配置；`runsc` 的兼容性坑（部分 syscall 未实现、`io_uring`/GPU/特殊 netlink 不支持）是真实成本。
- **适用**：**想在容器方案上加隔离、又不想改架构**的最优增量选项。

### 2.3 Firecracker（microVM）

- 仓库：`firecracker-microvm/firecracker`，**38,158 stars**，Rust，Apache-2.0，2026-11-20 仍在提交。
- **⚠️ 重要发现：`firecracker-microvm/firecracker-go-sdk` 已归档（archived=true），679 stars，2026-11-10 停止维护。** README 原文："As of November 10 2026, this project is no longer maintained... The original intention for this project revolved around firecracker-containerd. As that project is being sunsetted... **There are no alternative solutions to this project**." —— 官方明确表示**没有替代品**。
- **所以 2026 年用 Firecracker 的正确姿势**：不依赖 Go SDK，直接对它的 **REST API over Unix socket** 用 `net/http` 手搓（`PUT /boot-source`、`PUT /drives/rootfs`、`PUT /machine-config`、`PUT /actions {"action_type":"InstanceStart"}`）。这不是"降级"，Firecracker 的 API 本来就是这么设计的；但那 SDK 里帮你做好的 jailer 配置、vsock、网络 tap 编排，现在得自己写。
- **隔离强度**：最高一档（硬件虚拟化边界，每条 microVM 独立内核）。
- **冷启动**：官方口径/未实测。Firecracker 的公开卖点是"亚秒级启动"，但**到达可用 shell 的端到端时间取决于你自建的 rootfs 与网络初始化**，这部分是本方案真正的工作量。
- **Go 集成**：中偏低。API 好调，但**镜像/rootfs 构建、jailer、网络（tap 设备）三件套要自己搭**，这是几百到上千行 + 大量运维知识。
- **配额**：CPU/内存天然按 VM 分配（最干净）；磁盘就是一块块 img 文件；网络要自己做 tap/NAT。
- **运维**：最高。需要 KVM、root、cgroup、网络设备管理。
- **适用**：多租户、跑不可信代码、愿意投基础设施团队。个人项目当前阶段**不建议**。

### 2.4 nsjail / bubblewrap（Linux namespace 轻隔离）

| | nsjail | bubblewrap |
| --- | --- | --- |
| 仓库 / Stars（2026-11-22） | `google/nsjail` / **4,199** | `containers/bubblewrap` / **9,583** |
| 语言/许可/状态 | C++ / Apache-2.0 / 2026-11-20 | C / NOASSERTION（实为 LGPL-2.0-or-later）/ 2026-10-14 |
| 强项 | 声明式 protobuf 配置：namespace + cgroup + rlimit + seccomp + 挂载，**一条命令一个沙箱** | Flatpak 的底座，setuid 最小化，`--ro-bind`/`--unshare-all`/`--die-with-parent` 极简可靠 |

- **Go 集成**：两者都是**外部可执行文件**，Go 侧就是 `exec.Command` 拼参数 + 解析退出码，没有也不需要 SDK。nsjail 可生成 `.cfg`（protobuf text format），bubblewrap 只能命令行拼。
- **冷启动**：官方口径/未实测，但这是**进程级**启动，理论上是所有方案里最快的（几十毫秒量级）——没有镜像、没有 daemon、没有内核引导。
- **隔离强度**：低-中。共享内核 + namespace，**和 Docker 同一档但少了 cgroup 默认配额和 seccomp 默认策略**。bubblewrap 明确声明自己"不是安全边界"（假定你再套一层）。
- **配额/文件**：nsjail 有 cgroup/rlimit，bubblewrap **没有资源限制**（要自己配 cgroup 或 systemd-run）；两者都靠 bind mount，粒度比 Docker 更细（bubblewrap 能给单文件只读挂载）。
- **运维**：最低，两个静态二进制、无 daemon。**本机现状**：WSL 里两个都没装，但 `unshare -Ur` 实测可用，说明装上是能跑的。
- **适用**：单机快速验证、"本机进程 + 白名单 + 超时"的加固版。**不解决网络隔离**（要自己配 netns + iptables）。

### 2.5 WebAssembly（`wazero` / `wasmtime-go`）

| | wazero | wasmtime-go |
| --- | --- | --- |
| 仓库 / Stars（2026-11-22） | `wazero/wazero`（`tetratelabs/wazero` **301** 过来） / **6,477** | `bytecodealliance/wasmtime-go` / **922** |
| 形态 | **纯 Go，零 CGO**，Apache-2.0 | Go 绑定 + Rust 内核，Apache-2.0，需 CGO |

- **隔离强度**：对"纯计算"极高——WASM 默认没有文件、没有网络、没有时钟，能力全靠显式 host function 注入，比任何 namespace 都干净。
- **但致命限制**：**这是工具沙箱，不是 shell 沙箱**。用户的需求是"跑 shell、读写文件、跑测试"——`cargo test`、`npm install`、`pytest` 全都依赖完整 POSIX 语义（fork/exec、信号、动态链接、`/proc`）。WASI preview2 的 filesystem/network 还在补齐，**跑不了真实工具链**。
- **唯一适用场景**：把 agent 要调用的**单个纯函数工具**（JSON 转换、正则、模板渲染）编成 WASM 隔离执行，防止工具本身被投毒——**不能替代 shell 沙箱**。真要用，选 wazero（纯 Go、无 CGO、交叉编译友好）。

### 2.6 `kubernetes-sigs/agent-sandbox`（**已核实：真实存在**）

之前我对这个仓库存疑，本次核实：**存在，且相当活跃**。

| 项 | 值 |
| --- | --- |
| 全名 | `kubernetes-sigs/agent-sandbox` |
| Stars（2026-11-22） | **4,676** |
| 语言/许可 | Go / Apache-2.0 |
| 最近提交 | 2026-11-21 |
| Go module | `module sigs.k8s.io/agent-sandbox`（go 1.26.0） |
| Go SDK | `go get sigs.k8s.io/agent-sandbox/clients/go/sandbox@latest`（版本号跟仓库 release tag 走，README 举例 `v0.1.0`、`v1.0.2`） |

**设计（README 原文要点）**：它不是沙箱本身，而是**沙箱编排器**——在 K8s 里定义 `Sandbox` CRD + controller，管理"有稳定身份 + 持久存储 + 单例有状态"的 Pod。README 明确写：*"It delegates low-level container isolation to secure Sandbox Runtimes (like gVisor or Kata Containers) by managing Pods configured to use these runtimes (via RuntimeClass)"*。

- 核心 CRD `Sandbox`（稳定 hostname、持久卷、生命周期含 pause/resume）；扩展 CRD：`SandboxTemplate`（模板）、`SandboxClaim`（从池子里领）、`SandboxWarmPool`（**预热池**——把冷启动从架构上消掉的关键，等价于"沙箱预建、任务来了只做 claim"）；可选 `sandbox-router`（HTTP 反向代理，解决 Kata/gVisor 下无法直接 port-forward 的流量接入）。
- 要求 Kubernetes **≥1.25**（推荐 ≥1.29），`kubectl apply` 装 CRD + controller。
- **隔离强度**：取决于你挂的 RuntimeClass（gVisor/Kata）。**Go 集成**：中（先有 K8s 集群，再用 Go SDK 造/取 Sandbox）。**运维**：最高（一个 K8s 集群）。
- **适用**：生产多租户。**个人项目别碰**——为了跑一个 shell 引入 K8s，收益/成本比极差。

### 2.7 microsandbox（**用户记忆里那个"现成的沙箱包"——真实存在，且有官方 Go SDK**）

这是本次调研最有价值的发现，直接命中用户原话"沙箱我记得有现成的沙箱包"。

| 项 | 值 |
| --- | --- |
| 全名 | `superradcompany/microsandbox`（原 `microsandbox/microsandbox`，现 **301** 到新 org） |
| Stars（2026-11-22） | **9,167** |
| 语言/许可 | Rust 内核 / **Apache-2.0** |
| 最近提交 | 2026-11-22（当天） |
| 当前版本 | **v0.8.1**（2026-11-20 bump） |
| 官方 Go SDK | `go get github.com/superradcompany/microsandbox/sdk/go` |

**从 README 抓到的硬信息**：
- 定位："fast, local microVMs for untrusted workloads"，**硬件级隔离**、OCI 兼容（直接跑 Docker Hub/GHCR 镜像）、支持 fork/snapshot、跨平台（Linux/macOS/Windows）。
- **启动官方口径：平均 boot < 100ms**（脚注注明是 M1 上 guest boot），本次**未实测**。
- 形态："Embeddable: Spawn VMs right within your code. **No setup server. No long-running daemon.**" —— 对个人项目极关键：**不需要 Docker daemon**。平台要求：Linux 需 **KVM**，Windows 需 **WHP**，macOS 需 Apple Silicon。
- **README 自己挂了黄牌**："Microsandbox is still **beta software**. Expect breaking changes." —— 0.8.x，API 会变。

**真实 Go 调用形态**（照 README 的 Go 示例，未改动语义）：

```go
import microsandbox "github.com/superradcompany/microsandbox/sdk/go"

// 首次运行会把 microsandbox runtime 下到 ~/.microsandbox/
_, err := microsandbox.EnsureRuntime(ctx, microsandbox.RuntimeConfig{}, microsandbox.InstallOptions{})

sandbox, err := microsandbox.CreateSandbox(ctx, "my-sandbox",
    microsandbox.WithImage("python"),
    microsandbox.WithCPUs(1),
    microsandbox.WithMemory(512),
)
defer sandbox.Stop(ctx)

output, err := sandbox.Exec(ctx, "python", []string{"-c", "print('hello')"})
fmt.Println(output.Stdout())
```

- **隔离强度**：高（microVM，硬件虚拟化边界，和 Firecracker 同档但**不用自己搭**）。
- **冷启动**：官方口径 <100ms（未实测）。
- **Go 集成**：**这是所有方案里"Go 直接 go get 一个库就有沙箱"的唯一选项**，不需要 daemon、不需要 K8s、不需要自己写 rootfs。
- **文件/网络/配额**：`WithCPUs`/`WithMemory` 有；网络有 `allowed_hosts`/`allowed_ports` 白名单（README 的 Ruby 示例可见，Go 侧同类选项）；Sandboxfile YAML 里可写 `network.allow: [api.github.com]`。
- **风险**：beta、0.8.x、Rust 内核 + 每平台预编译 runtime 下载（首次 `EnsureRuntime` 依赖网络）、国内下载可能慢。
- **适用**：**A 档威胁模型下、想要真隔离又不想要 daemon 的个人项目**——非常有吸引力。

### 2.8 云沙箱：E2B / Daytona / Modal

| | E2B | Daytona | Modal |
| --- | --- | --- | --- |
| 仓库 | `e2b-dev/E2B` | `daytonaio/daytona` | `modal-labs/modal-client` |
| Stars（2026-11-22） | **14,961** | **71,296** | **539** |
| 归档？ | 否（活跃 2026-11-21） | ⚠️ **YES，archived=true** | 否（2026-11-21） |
| 语言/许可 | Python / Apache-2.0 | （归档后 language/license 字段为 null） | Python / Apache-2.0 |
| Go 官方 SDK | ❌ 只有 JS/Python；**Go 走 REST** | ❌ 未提供（开源已死） | ✅ **有官方 Go SDK** |

**E2B — 可用，Go 走 REST（已核实 API 形态）**
- 另有自托管运行时 `e2b-dev/runtime`（原 `e2b-dev/infra`，**1868 stars，Go 写**，2026-11-21），想自托管可以读这套 Go 代码。
- 官方 OpenAPI（`docs.e2b.dev`）：servers `https://api.e2b.app`；鉴权 `X-API-Key`；`POST /sandboxes` **已标 deprecated，文档要求用 `POST /v2/sandboxes`**。请求体字段：`templateID`（必填）、`timeout`（默认 15s）、`cpuCount`、`autoPause`、`autoResume`、`allow_internet_access`、`network.{allowOut,denyOut,dnsServers,egressProxy}`、`envVars`、`volumeMounts`。
- Go 侧：`net/http` + `json`，30~80 行能封完 create/connect/exec/destroy。**出口白名单（allowOut/denyOut）是它最值钱的能力**。成本/依赖：按 vCPU·秒计费，**必须联网**，内地访问延迟未实测。

**Daytona — 开源路已断（重要）**
- 仓库 archived，README 原文："**As of June 2026, Daytona's core development has moved to a private codebase.** This repository will receive no further updates, fixes, or releases." 资源迁到 `github.com/daytona`（另一 org）。README 自述 snapshot 启动 "under 90ms"（官方口径/未实测），沙箱有独立内核/文件系统/网络栈。
- **结论**：想自托管 = 没戏（代码停在 v0.190.0 归档快照）；只能用它的商业云 + 文档里的 API。**不建议把它写进长期架构**。

**Modal — 有官方 Go SDK（修正了一个常见误解）**
- 很多人以为 Modal 只有 Python。**实际官方文档有 JS/Go SDK 页面**，Go 包路径：`github.com/modal-labs/modal-client/go`（注意：它和 Python 包在同一个 repo，`modal-labs/modal-client` 的 stars 539 是整仓的）。
- README 级示例（官方文档）：`modal.NewClient()` → `mc.Apps.FromName(...)` → `mc.Images.FromName(...)` → `mc.Sandboxes.Create(ctx, app, image, &modal.SandboxCreateParams{...})` → `sb.Exec(ctx, []string{...}, nil)` → `sb.Terminate(...)`。
- **注意**：第三方资料称"Modal 没有 Sandboxes 的 REST API，SDK 走的是未公开的 gRPC"——若你要 Go 里做纯 HTTP 集成会撞墙，**必须用它的官方 Go SDK**。定位差异：Modal 强在 GPU/Serverless 函数，沙箱只是附带，跑 CPU shell 任务性价比一般。

### 2.9 参考实现（本地已克隆，直接读源码）

**OpenHands `BaseWorkspace`（`references/software-agent-sdk/.../workspace/base.py`，282 行）**
ABC，**5 个 @abstractmethod**：`execute_command(command, cwd, timeout=30.0) -> CommandResult`（唯一执行入口，timeout 默认 30s）、`file_upload`、`file_download`、`git_changes(path) -> list[GitChange]`、`git_diff(path) -> GitDiff`。外加 `__enter__`/`__exit__` 管生命周期、`pause()`/`resume()` 默认 `raise NotImplementedError`。**它把 git 单独抽成两个抽象方法**——很实用的取舍：agent 场景里"看 diff"是高频刚需，用 `execute_command("git diff")` 做既慢又要解析文本，不如让实现方直接给结构化结果。

**Gemini CLI（`references/gemini-cli`）**
- macOS：`packages/cli/src/utils/sandbox.ts` 走 **seatbelt**（`sandbox-exec` + SBPL profile），profile 是 6 个 `.sb` 文件：`sandbox-macos-{permissive,restrictive,strict}-{open,proxied}.sb` —— **两维矩阵：严格度 × 是否允许出网**（`SEATBELT_PROFILE` 环境变量可覆盖，也支持用户在 `~/.gemini` 放自定义 profile）。这个"严格度 × 网络"的二维命名法值得直接抄。
- Linux：`config.command === 'runsc' ? 'docker' : config.command`（L477-478）——**它把 `runsc` 当 docker 的 runtime 别名来用**，和 2.2 的结论完全一致；容器参数里还有 `--add-host host.docker.internal:host-gateway`。
- Windows：`packages/core/src/sandbox/windows/commandSafety.ts` 里 `icacls` **不是**用来建沙箱的，而是被列进 **dangerous 命令黑名单**（和 `del`/`reg`/`sc`/`format`/`mklink`/`takeown`/`powershell`/`pwsh`/`cmd` 一起）。即 **Windows 上它不隔离文件系统，只做命令级黑名单**。这个事实很重要——**不要以为"Gemini CLI 在 Windows 有沙箱"**。真正的跨平台隔离它靠的是 Docker/Podman。

---

## 3. 横向对比表（star 数抓取日期 **2026-11-22**）

| 方案 | 仓库（canonical） | Stars | 归档 | 隔离强度 | 冷启动 | Go 集成 | 文件 | 网络 | 配额 | 运维 | 适用 |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| Docker SDK for Go | `moby/moby` | 72,302 | 否 | 中 | 官方口径/未实测 | ★★★★★ | ✅ Bind/Volume | ✅ none/bridge | ✅ cgroup | 中（需 daemon） | **本地主力** |
| gVisor | `gvisor/gvisor` | 20,075 | 否 | **高** | 官方口径/未实测 | ★★★★★（复用 Docker，改 `Runtime`） | ✅ 继承 | ✅ 继承 | ✅ 继承 | 中+ | 容器方案加隔离 |
| Firecracker | `firecracker-microvm/firecracker` | 38,158 | 否 | **最高** | 官方口径/未实测 | ★★☆☆☆（**SDK 已归档**，只能手搓 REST） | 自建 rootfs | 自建 tap | ✅ 天然 | **最高** | 多租户平台 |
| ~~firecracker-go-sdk~~ | `firecracker-microvm/firecracker-go-sdk` | 679 | **是（2026-11-10）** | — | — | — | — | — | — | — | **勿用** |
| nsjail | `google/nsjail` | 4,199 | 否 | 低-中 | 官方口径/未实测（进程级，最快档） | ★★★☆☆（exec 外部命令） | ✅ bind | ❌ 需自配 netns | ✅ cgroup/rlimit | **低** | 单机快速 |
| bubblewrap | `containers/bubblewrap` | 9,583 | 否 | 低-中 | 官方口径/未实测 | ★★★☆☆（exec 外部命令） | ✅ 细粒度 bind | ❌ 需自配 | ❌ 无 | **低** | 单机快速 |
| wazero | `wazero/wazero` | 6,477 | 否 | 高（仅计算） | 官方口径/未实测（进程内） | ★★★★★（纯 Go） | ❌ 需 host 注入 | ❌ | ❌ | 低 | **仅纯函数工具** |
| wasmtime-go | `bytecodealliance/wasmtime-go` | 922 | 否 | 高（仅计算） | 同上 | ★★★★☆（CGO） | ❌ | ❌ | ❌ | 低 | 仅纯函数工具 |
| agent-sandbox | `kubernetes-sigs/agent-sandbox` | 4,676 | 否 | 取决于 RuntimeClass | 官方口径/未实测（有 WarmPool） | ★★★☆☆（`sigs.k8s.io/agent-sandbox/clients/go/sandbox`） | ✅ PVC | ✅ K8s NetworkPolicy | ✅ K8s | **最高** | 生产多租户 |
| **microsandbox** | `superradcompany/microsandbox` | **9,167** | 否 | **高**（microVM） | **官方口径 <100ms**/未实测 | ★★★★★（`.../sdk/go`，无 daemon） | ✅ 卷挂载 | ✅ hosts/ports 白名单 | ✅ CPU/内存 | **低** | **A 档首选** |
| E2B | `e2b-dev/E2B` | 14,961 | 否 | 高（云） | 官方口径/未实测 | ★★☆☆☆（REST 手写） | ✅ volumeMounts | ✅ allowOut/denyOut | ✅ cpuCount | 低（托管） | 不想运维 |
| E2B 自托管 | `e2b-dev/runtime` | 1,868 | 否 | 高 | 同上 | ★★★☆☆（Go 代码可读） | — | — | — | 高 | 想自建云沙箱 |
| Daytona | `daytonaio/daytona` | 71,296 | **是（2026-06）** | 高 | 官方口径 <90ms/未实测 | ❌ | — | — | — | — | **开源路已断** |
| Modal | `modal-labs/modal-client` | 539 | 否 | 高（云） | 官方口径/未实测 | ★★★★☆（官方 Go SDK） | ✅ Volumes | ✅ | ✅ | 低（托管） | GPU 场景 |
| OpenHands（参考） | `OpenHands/OpenHands` | 93,980 | 否 | — | — | 参考设计 | — | — | — | — | 抄接口 |
| Gemini CLI（参考） | `google-gemini/gemini-cli` | 108,977 | 否 | — | — | 参考设计 | — | — | — | — | 抄 profile 矩阵 |

> 补充核实：`kata-containers/kata-containers` **9,199 stars**（活跃，Rust）——如果你已经上了 K8s，它是 gVisor 之外另一个 RuntimeClass 选项。`containers/podman` 现 301 到 **`podman-container-tools/podman`**（33,350 stars）。

---

## 4. 推荐：两档方案

### 4.1 本地开发档 → **microsandbox（Go SDK）为主，Docker 为备**

**为什么不是"Docker 优先"**：本机实测 Docker daemon 没跑（1.4），WSL 内连 docker 命令都找不到；而 `/dev/kvm` 在位、`unshare -Ur` 可用。在这个具体环境下，"起 Docker"是一个需要用户手动开 Docker Desktop + 开 WSL integration 的**前置任务**，而 microsandbox 是 `go get` 一个库、runtime 自己下、**不需要 daemon**。

**三方案取舍（本机实测约束下）**：

| 方案 | 优点 | 缺点 | 本机可行性 |
| --- | --- | --- | --- |
| **本机进程 + 白名单 + 超时** | 0 依赖、0 冷启动、调试最爽 | **零隔离**：一个 `rm -rf ~` 就完了；网络全开 | ✅ 立刻可用 |
| **Docker** | 生态最熟、文件/网络/配额最全、Go SDK 最成熟 | 需 daemon（本机当前未起）；WSL 内需 integration | ⚠️ 需一次性配置 |
| **microsandbox** | 有官方 Go SDK、无 daemon、microVM 真隔离、<100ms 启动 | **beta**（0.8.1）、首次要下 runtime、国内网速未知 | ✅ KVM 在位 |

**结论（明确一个）**：**本地开发档选 microsandbox**，理由是它同时满足"Go 里 `go get` 就能用"、"不需要 daemon"、"真隔离（microVM）"、"启动 <3s 有富余"四条，而这四条恰好是当前环境最缺的。
**配套纪律**（这条比选型更重要）：
1. 所有沙箱操作走第 5 节的 `Sandbox` 接口，**不允许业务代码直接调 microsandbox**，以便随时换实现。
2. **保留一个 `LocalProcess` 实现**（本机进程 + 命令白名单 + `context.WithTimeout` + 进程组强杀），用于沙箱自身出 bug 时的 fallback 和单测提速。它是"逃生舱"，不是主力。
3. Docker 实现照写不误（2.1 的代码已经给出），它是 CI 与生产的同构目标；本机跑不跑得起来不影响它存在的价值。

> 如果你不想引入 beta 依赖：退而求其次选 **Docker**，但要接受"必须先开 Docker Desktop"这个前置。**不建议**选 nsjail/bubblewrap 做主力——WSL 里没装、没有网络隔离、bubblewrap 自己声明不是安全边界，省下的安装成本会在补网络隔离时全部还回去。

### 4.2 生产档 → **Docker/runc + gVisor（`runsc`）**；规模上去了再上 agent-sandbox

**分层推荐，按规模拐点切换**：

| 规模 | 推荐 | 理由 |
| --- | --- | --- |
| 单机 / 单租户，跑 A 档代码 | **Docker + runsc** | 2.1 的 SDK 代码一行不改，只加 `HostConfig.Runtime = "runsc"`；控制面简单，出问题好查 |
| 单机 / 多租户，跑 B 档不可信代码 | **Docker + runsc**（最低配）或 **microsandbox/Firecracker** | runsc 把系统调用面收进用户态内核，挡住了绝大多数内核提权 |
| 多机 / 需要横向扩容与预热池 | **K8s + agent-sandbox + RuntimeClass(gVisor/Kata)** | `SandboxWarmPool` 是唯一能把"冷启动"从架构上消掉的机制；`SandboxClaim` 提供租户隔离语义 |

**明确不推荐的两条路**：
- **Firecracker 自建**：SDK 已归档（2.3），官方说"没有替代品"，意味着 jailer/网络/rootfs 全要自己维护。个人项目投入产出比不成立。
- **Daytona 开源**：已归档、核心转私有，把它写进架构等于给自己埋一个死依赖。要用就用商业云 API，并做好随时替换的准备。

**一条硬建议**：生产档的隔离强度**不要靠"多租户自觉"**。如果哪天要接用户上传的代码，`runsc` 是成本最低的那一步升级（改一行配置 vs 重写执行层）。

---

## 5. Go 接口设计建议

### 5.1 设计原则

1. **只有 5+1 个动词**：`Create`/`Exec`/`Upload`/`Download`/`Destroy` + `Stat`。抄 `BaseWorkspace`，但把 `git_changes`/`git_diff` **从接口里拿掉**——它们能用 `Exec` 组合出来（OpenHands 需要它是因为要跨语言 RPC）。
2. **`Spec` 而不是构造函数参数**：纯数据、可序列化，同一份 spec 能喂给 Docker / microsandbox / 远程 HTTP，这是"本地与容器同构"的关键。
3. **能力探测而非类型断言**：`Capabilities()` 暴露"支不支持 pause / 网络白名单 / 磁盘配额"，上层据此降级，别写 `switch impl.(type)`。
4. **生命周期显式**：`Destroy` 必须幂等（重复调用返回 nil），配 `defer Destroy` + `context` 控超时。
5. **错误分类**：`Exec` 的"命令返回非 0"**不是 error**（放 `Result.ExitCode`），只有"沙箱坏了/超时/连不上"才是 error——这决定 agent 能否正确自我纠错。

### 5.2 接口草案（约 25 行）

```go
package sandbox

import ("context"; "io"; "time")

// Spec 是纯数据：同一份 Spec 可喂给 LocalProcess / Docker / microVM / 远程 HTTP。
type Spec struct {
	Image     string        // 容器/microVM 镜像；LocalProcess 忽略
	WorkDir   string        // 宿主侧工作目录（唯一可读写挂载点）
	Env       map[string]string
	CPUs      float64       // 0 = 不限
	MemoryMB  int64         // 0 = 不限
	PidsLimit int64         // 0 = 不限（防 fork bomb）
	Net       NetworkPolicy // 默认零出网
	MaxLife   time.Duration // 硬性存活上限，到点强制回收
}

type NetworkPolicy struct {
	Mode       string   // "none" | "allowlist" | "open"
	AllowHosts []string // Mode=allowlist 时生效
	AllowPorts []int
}

// Sandbox 是唯一抽象。实现：localproc / docker / microsandbox / e2b(http)。
type Sandbox interface {
	Create(ctx context.Context, spec Spec) (Handle, error) // 冷启动目标 < 3s
	Exec(ctx context.Context, h Handle, cmd []string, opt ExecOpt) (*Result, error)
	Upload(ctx context.Context, h Handle, dst string, r io.Reader, mode uint32) error
	Download(ctx context.Context, h Handle, src string, w io.Writer) error
	Stat(ctx context.Context, h Handle, path string) (*FileInfo, error)
	Destroy(ctx context.Context, h Handle) error // 必须幂等
	Capabilities() Caps                         // 能力探测，上层据此降级
}

type ExecOpt struct {
	Dir     string
	Env     map[string]string
	Stdin   io.Reader
	Timeout time.Duration
}
type Result struct {
	ExitCode  int
	Stdout    []byte
	Stderr    []byte
	Duration  time.Duration
	Truncated bool // 输出被截断（防 agent 把 1GB 日志灌进上下文）
}
type Caps struct{ Pause, Resume, NetAllowlist, DiskQuota, Snapshot bool }
```

**如何做到本地与容器同构**（这是本节的核心答案）：

1. **路径全部用沙箱内视角的相对路径**（`/work/...`），`Spec.WorkDir` 只负责把宿主目录映射进去。`LocalProcess` 用 `cmd.Dir` 实现，Docker 用 `Binds` 实现，microVM 用卷挂载实现——上层代码看不到差别。
2. **`Exec` 的语义统一为"非登录 shell 执行一条命令串"**：本地 `sh -c`、Docker `ExecCreate{Cmd: []string{"sh","-lc",...}}`、microVM `sandbox.Exec(ctx,"sh",[])`。**统一走 shell 而不是解析 argv**，否则各实现的分词规则会让你疯掉。
3. **`Upload`/`Download` 定为流式**。Docker 有 `CopyToContainer`/`CopyFromContainer`，本地是 `io.Copy`，远程是 HTTP body——流式是三者唯一的公共子集。**不要**在接口里用"读整个文件到 []byte"（大文件必爆）。
4. **网络策略在 `Create` 时定型**，不做事后修改。Docker 用 `NetworkMode`，microVM 用 hosts 白名单，本地进程用 proxy 环境变量 + `LD_PRELOAD` 拒绝（或者诚实地说"本地不做网络隔离，只用于可信场景"）。
5. **`Capabilities()` 让降级显式**：`LocalProcess` 返回 `NetAllowlist=false`，上层看到就知道"这个环境下网络隔离不存在"，可以在 UI/日志里明确告知，而不是静默假装安全。

---

## 6. 选型决策图

```mermaid
flowchart TD
    A[需要给 agent 执行 shell/文件/测试] --> B{代码来源可信吗?}
    B -->|A 档: 自己和模型生成<br/>无越狱动机| C{本机有可用 Docker daemon?}
    B -->|B 档: 用户上传/多租户<br/>主动攻击| D{有 K8s 集群吗?}

    C -->|有, 且接受 daemon| C1[Docker SDK for Go<br/>moby/moby client<br/>镜像预热 + NetworkMode=none]
    C -->|没有 / 不想开 daemon| C2{本机有 KVM?}
    C2 -->|Windows WHP / Linux KVM / Apple Silicon| C3[microsandbox<br/>官方 Go SDK, 无 daemon<br/>microVM, 官方口径约 100ms]
    C2 -->|没有| C4[LocalProcess 逃生舱<br/>白名单 + 超时 + 进程组强杀<br/>零隔离, 仅可信场景]

    D -->|有| D1[K8s + agent-sandbox<br/>SandboxWarmPool 消冷启动<br/>RuntimeClass 决定隔离强度]
    D -->|没有, 单机多租户| D2[同机 Docker + runsc<br/>只改 HostConfig.Runtime<br/>零代码改动升隔离]

    C1 -.升级隔离.-> E1[gVisor runsc<br/>Docker 方案改一行配置]
    D1 --> D3{RuntimeClass 选谁?}
    D3 -->|成熟稳妥| D4[gVisor]
    D3 -->|要独立内核| D5[Kata Containers]
    D3 -->|自建最硬边界| D6[Firecracker<br/>注意: Go SDK 已归档]

    F[纯计算型工具函数<br/>JSON/正则/模板] --> G[wazero 纯 Go<br/>不适合 shell]
    H[不想自运维] --> I{平台偏好}
    I -->|通用 REST| I1[E2B<br/>POST /v2/sandboxes + X-API-Key]
    I -->|GPU 场景| I2[Modal<br/>官方 Go SDK]
    I -->|不要选| I3[Daytona 开源<br/>已归档, 核心转私有]

    style C3 fill:#d4f4dd
    style C1 fill:#d4f4dd
    style I3 fill:#ffd6d6
```

---

## 7. 本次核查清单（防我自己以后被骗）

**被证伪/被修正的常见说法**：

| 说法 | 核查结果 |
| --- | --- |
| `github.com/docker/docker/client` 是 Docker Go SDK | ⚠️ 过时。`docker/docker` 已 **301 → `moby/moby`**；客户端拆成独立 module `github.com/moby/moby/client`，类型在 `github.com/moby/moby/api` |
| `github.com/google/gvisor` | ⚠️ **301 → `gvisor/gvisor`**（org 迁移），20,075 stars |
| `github.com/tetratelabs/wazero` | ⚠️ **301 → `wazero/wazero`**，6,477 stars |
| Firecracker 用 `firecracker-go-sdk` | ❌ **该 SDK 2026-11-10 已归档**，官方声明无替代品。要么手搓 REST，要么别用 Firecracker |
| Daytona 是开源可自托管的生产沙箱 | ❌ **仓库 2026-06 归档**，核心开发转私有仓库，只剩商业云 |
| Modal 只有 Python SDK | ❌ 有官方 **Go SDK**：`github.com/modal-labs/modal-client/go` |
| E2B 用 `POST /sandboxes` | ⚠️ 官方 OpenAPI 已标 `deprecated: true`，要求用 **`POST /v2/sandboxes`** |
| `kubernetes-sigs/agent-sandbox` 可能不存在 | ✅ **真实存在**，4,676 stars，Go module `sigs.k8s.io/agent-sandbox`，Go SDK `.../clients/go/sandbox` |
| Gemini CLI 在 Windows 有沙箱 | ❌ `icacls` 只是**危险命令黑名单**里的一项，Windows 侧**没有文件系统隔离**；真隔离靠 Docker/Podman |
| 本机 Docker 可用 | ❌ 实测 daemon 未运行；WSL 内无 docker 命令（integration 未开） |

**本次未能实测的项目（文档中已标"官方口径/未实测"）**：所有冷启动数字、firecracker/microsandbox/runsc 的真实启动耗时、E2B/Modal 的网络延迟与计费、microsandbox 在国内的 runtime 下载速度。**这些都需要一个真实 PoC 才能落定**，建议下一步就做一个：同一份 `Spec`、三个实现（localproc / docker / microsandbox）、跑 20 次取 P50/P95，数据回来再定档。
