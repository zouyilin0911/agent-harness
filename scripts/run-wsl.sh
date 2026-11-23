#!/usr/bin/env bash
# 在 WSL 中运行 harness。数据与记忆用仓库内的相对路径
# （runlog/ai-agent/var、runlog/ai-agent/memory），Windows 与 WSL 下都可直接解析，
# 无需再做 F: → /mnt/f 的映射。
#
# 用法（在 WSL 终端里）：
#   bash scripts/run-wsl.sh -fake -task "list files and finish"
#   bash scripts/run-wsl.sh -interactive
#   bash scripts/run-wsl.sh -reindex
#
# 说明：
#   - 额外参数原样传给 harness；你仍然可以用 -data-dir / -memory-dir 自己覆盖。
#   - 本脚本不调用 wsl.exe，请在 WSL 的 bash 里执行它。

set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"

if ! command -v go >/dev/null 2>&1; then
  echo "run-wsl.sh: go toolchain not found in WSL (go 1.22+ required)" >&2
  exit 1
fi

mkdir -p "$REPO_ROOT/runlog/ai-agent/memory/user" \
         "$REPO_ROOT/runlog/ai-agent/memory/project" \
         "$REPO_ROOT/runlog/ai-agent/memory/session" \
         "$REPO_ROOT/runlog/ai-agent/var/runs" \
         "$REPO_ROOT/runlog/ai-agent/var/logs" \
         "$REPO_ROOT/runlog/ai-agent/var/index"

cd "$REPO_ROOT"
exec go run ./cmd/harness "$@"
