#!/usr/bin/env bash
# 并发竞态检测（go test -race）
set -uo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT" || exit 1
export PATH="$PATH:/usr/local/go/bin"
go test -race ./internal/... -count=1 2>&1 | tail -40
echo "RACE_EXIT=${PIPESTATUS[0]}"
