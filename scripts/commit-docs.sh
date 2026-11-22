#!/usr/bin/env bash
# 清理调研期间产生的临时脚本（移到 tmp/scratch，不入库），然后提交文档基线
set -uo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT" || exit 1

mkdir -p tmp/scratch
for f in anth-part2.sh anth-part3.sh check-doc.sh check-doc2.sh clone-oai.sh \
         extract-anth.py.sh probe-orchestration.sh trim-doc.sh trim-doc2.sh trim-doc3.sh; do
  [ -f "scripts/$f" ] && mv "scripts/$f" tmp/scratch/ && echo "[i] 移走 scripts/$f"
done

if [ ! -d .git ]; then
  git init -q
  echo "[i] git init"
fi
if ! git config user.email >/dev/null 2>&1; then
  git config user.name "zouyilin"
  git config user.email "zouyilin0911@users.noreply.github.com"
  echo "[i] 已设置仓库级 git 身份"
fi

git add -A
echo "--- 本次提交文件 ---"
git diff --cached --name-only
echo "--- 统计 ---"
git diff --cached --shortstat
