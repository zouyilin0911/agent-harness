#!/usr/bin/env bash
# 停止本地 Langfuse（保留数据卷）
# 用法： bash scripts/langfuse-down.sh [--purge]
#   --purge  连数据卷一起删（慎用，轨迹全丢）
set -uo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT/deploy/langfuse" || exit 1

docker compose down "$@"
echo "[i] 已停止。数据卷保留在 docker volume 中；如需彻底清理加 --purge 并用 -v"
