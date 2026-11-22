#!/usr/bin/env bash
# 拉取三个参照项目的源码到 references/，供离线阅读。
# 用法： bash scripts/clone-refs.sh
set -u

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT" || exit 1
mkdir -p references
cd references || exit 1

# 本机 git 全局配置把 https 重写成了 ssh，这里临时隔离掉
export GIT_CONFIG_GLOBAL=/dev/null

clone_one() {
  repo="$1"
  dir="$2"
  if [ -d "$dir/.git" ]; then
    echo "=== skip $dir (already cloned)"
    return 0
  fi
  echo "=== cloning $repo -> $dir"
  timeout 900 git clone --depth 1 --single-branch "https://github.com/$repo.git" "$dir" 2>&1 | tail -5
}

clone_one google-gemini/gemini-cli      gemini-cli
clone_one FoundationAgents/OpenManus    OpenManus
clone_one OpenHands/software-agent-sdk  software-agent-sdk
# OpenHands 主仓是 TS 前端（Agent Canvas），体积大，按需再拉：
# clone_one OpenHands/OpenHands        OpenHands

echo "=== done"
du -sh */ 2>/dev/null
