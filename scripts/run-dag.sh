#!/usr/bin/env bash
# 跑一次真实模型的 -dag 任务（super agent 端到端），可复现。
set -uo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT" || exit 1
export PATH="$PATH:/usr/local/go/bin"

WORK="var/sandboxes/dag-e2e"
rm -rf "$WORK"
mkdir -p "$WORK"
# 预置 go.mod，让 go test ./... 能在模块模式下运行（不依赖 agent 自己写）
cat > "$WORK/go.mod" <<'EOF'
module example.com/dagdemo

go 1.22
EOF

TASK="Create a small Go program in the working directory: write main.go with a Greet() function returning \"hello\", write main_test.go that tests Greet, then run 'go test ./...' and write the passing result into result.md. Steps that do not depend on each other may run in parallel."

MODEL="$(python3 -c 'import json;print(json.load(open("config.local.json"))["llm"]["model"])' 2>/dev/null || echo unknown)"
echo "=== -dag real model=$MODEL workdir=$WORK ==="

go run ./cmd/harness -task "$TASK" -dag -dir "$WORK" -data-dir var -max-steps 14 -verbose 2>&1

code=$?
echo "=== harness exit=$code ==="
echo "--- workdir ---"
ls -la "$WORK"
echo "--- result.md (if any) ---"
cat "$WORK/result.md" 2>/dev/null || echo "(no result.md)"
echo "--- events: task.* and agent.* ---"
RUN_DIR="$(ls -1dt var/runs/*/ | head -1)"
grep -E '"(task\.(started|finished|failed)|agent\.(spawned|finished)|board\.settled)"' "$RUN_DIR/events.jsonl" 2>/dev/null | tail -20
exit "$code"
