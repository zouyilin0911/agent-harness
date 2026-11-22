#!/usr/bin/env bash
# 本地验收：格式、vet、构建、测试（WSL 内运行）
# 说明：
#   - references/ 与 var/ 各自有 go.mod 作为模块边界，不会被 ./... 递归扫描；
#   - 仍显式列出包，避免以后新增目录误入。
set -uo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT" || exit 1
export PATH="$PATH:/usr/local/go/bin"

PKGS="./cmd/... ./internal/..."

echo "=== gofmt (应为空) ==="
gofmt -l cmd internal 2>/dev/null | head -20

echo "=== go vet ==="
go vet $PKGS 2>&1 | head -30
echo "VET_EXIT=${PIPESTATUS[0]}"

echo "=== go build ==="
go build $PKGS 2>&1 | head -30
echo "BUILD_EXIT=${PIPESTATUS[0]}"

echo "=== go test ==="
go test $PKGS -count=1 2>&1 | tail -30
echo "TEST_EXIT=${PIPESTATUS[0]}"
