#!/usr/bin/env bash
# 跑一次离线 demo（不需要模型/密钥），并打印产物位置
set -uo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT" || exit 1
export PATH="$PATH:/usr/local/go/bin"

TASK="${1:-list the workspace and write hello.txt}"

go run ./cmd/harness \
  -fake \
  -task "$TASK" \
  -dir var/sandboxes/demo \
  -data-dir var
code=$?

RUN_DIR="$(ls -1dt var/runs/*/ 2>/dev/null | head -1)"
echo "--- exit code: $code"
echo "--- latest run: ${RUN_DIR:-none}"
if [ -n "${RUN_DIR:-}" ]; then
  echo "--- events (head) ---"
  head -5 "$RUN_DIR/events.jsonl" 2>/dev/null
  echo "--- files ---"
  ls -l "$RUN_DIR"
fi
exit "$code"
