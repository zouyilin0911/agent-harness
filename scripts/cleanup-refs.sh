#!/usr/bin/env bash
# 清理 filter-branch 遗留的 refs/original，并做一次构建校验
set -uo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT" || exit 1

for r in $(git for-each-ref --format='%(refname)' refs/original 2>/dev/null); do
  git update-ref -d "$r"
done
echo "=== branches ==="
git branch -a
echo "=== status ==="
git status --short | head
echo "=== verify ==="
bash scripts/verify.sh | tail -3
