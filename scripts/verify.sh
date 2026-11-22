#!/usr/bin/env bash
# 本地验收：格式、vet、构建、测试（WSL 内运行）
# 说明：references/ 是上游源码副本，已用 references/go.mod 建立模块边界，不会被 ./... 扫描。
set -uo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT" || exit 1
export PATH="$PATH:/usr/local/go/bin"

echo "=== gofmt (应为空) ==="
gofmt -l cmd internal 2>/dev/null | head -20

echo "=== go vet ==="
go vet ./... 2>&1 | head -30
echo "VET_EXIT=${PIPESTATUS[0]}"

echo "=== go build ==="
go build ./... 2>&1 | head -30
echo "BUILD_EXIT=${PIPESTATUS[0]}"

echo "=== go test ==="
go test ./... -count=1 2>&1 | tail -30
echo "TEST_EXIT=${PIPESTATUS[0]}"
