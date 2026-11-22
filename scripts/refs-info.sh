#!/usr/bin/env bash
# 打印 references/ 下各仓库的 HEAD 与顶层结构
set -u
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT/references" || exit 1
for d in gemini-cli OpenManus software-agent-sdk; do
  if [ -d "$d/.git" ]; then
    printf '%-20s %s\n' "$d" "$(git -C "$d" rev-parse --short HEAD)"
  else
    printf '%-20s MISSING\n' "$d"
  fi
done
echo '--- top level ---'
for d in gemini-cli OpenManus software-agent-sdk; do
  echo "## $d"
  ls "$d" 2>/dev/null | head -12
done
