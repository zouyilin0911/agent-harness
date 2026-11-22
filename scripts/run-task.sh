#!/usr/bin/env bash
# 用真实模型跑一个验收任务。
# 用法: bash scripts/run-task.sh <case> [max-steps]
#   case: bugfix（默认） | rename | logs
set -uo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT" || exit 1

set +u
# shellcheck disable=SC1090
. "$HOME/.zsh_profile" >/dev/null 2>&1
set -u

CASE="${1:-bugfix}"
STEPS="${2:-10}"
export PATH="$PATH:/usr/local/go/bin"

export LLM_BASE_URL="${TOKEN_HUB_BASE_URL:-https://cn-api.tokenhub.com/v1}"
export LLM_API_KEY="${TOKEN_HUB_APIKEY:-}"
export LLM_MODEL="${LLM_MODEL:-deepseek-v4.1-flash}"

if [ -z "$LLM_API_KEY" ]; then echo "KEY_MISSING"; exit 1; fi

WORK="var/sandboxes/acc-$CASE"
rm -rf "$WORK"
mkdir -p "$WORK"

case "$CASE" in
  bugfix)
    cp fixtures/bugfix/* "$WORK"/
    TASK="Read main.go in the current directory. It has a bug in Sum. Fix it, then run: go test ./... . Do not modify main_test.go. When tests pass, call finish with a one-line summary."
    ;;
  rename)
    cp fixtures/rename/*.md "$WORK"/
    TASK="Rename every .md file in the current directory to lowercase kebab-case (spaces and underscores become -). Do not change file contents. Then list the directory and call finish with a summary."
    ;;
  logs)
    cp fixtures/logs/app.log "$WORK"/
    TASK="Read app.log in the current directory, find the root cause of the startup failure, and write the conclusion to root-cause.md (include the error line number, the direct cause, and a suggested fix). Then call finish."
    ;;
  *)
    echo "unknown case: $CASE"; exit 2;;
esac

echo "=== case=$CASE model=$LLM_MODEL workdir=$WORK ==="
go run ./cmd/harness -task "$TASK" -dir "$WORK" -data-dir var -max-steps "$STEPS" -verbose
code=$?
echo "=== harness exit=$code ==="

echo "--- workdir ---"
ls -la "$WORK"
echo "--- events tail ---"
RUN_DIR="$(ls -1dt var/runs/*/ | head -1)"
tail -3 "$RUN_DIR/events.jsonl" 2>/dev/null
exit "$code"
