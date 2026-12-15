---
subject: env/wsl-launch
tags: [环境, WSL, 启动]
updated: 2026-11-24
sources: [run-manual]
---

## 事实
本项目只在 WSL（Linux 用户态）下构建与运行，Windows 原生 Go 编译不过：`internal/sandbox` 使用了 `syscall.SysProcAttr.Setpgid` 与 `syscall.Kill` 等 Unix-only API。

标准启动方式（在 WSL 终端里）：
`cd /mnt/d/workspace/project/go/src/github.com/zouyilin0911/agent-harness && bash scripts/run-wsl.sh -interactive`

脚本会 `exec go run ./cmd/harness "$@"`，并预建 `runlog/ai-agent/` 下的 memory 与 var 目录。Go 工具链用 `/usr/local/go/bin/go`（1.22）。

## 证据
2026-11-24 交叉编译 `GOOS=windows go build ./...` 报 `unknown field Setpgid in syscall.SysProcAttr` 与 `undefined: syscall.Kill`；同一份代码在 WSL 下 `go build ./...` + `go test ./...` 全绿。

## 影响
- 验证必须在 WSL 里跑；Windows 侧只用于编辑、查看文件和读 `app.log`。
- 路径对应：Windows `D:\workspace\...` ↔ WSL `/mnt/d/workspace/...`；仓库内统一用相对路径（`runlog/ai-agent/...`），避免两边绝对路径不一致导致索引全量重建。
- 从 Windows（Git Bash / `wsl.exe`）间接调用时，Linux 侧 stdout 可能是管道而非 TTY；颜色检测以 `TERM` 兜底，必要时用 `-color=always`。
