#!/usr/bin/env bash
# 从调用日志里出「每步缓存命中率」曲线，用于定位前缀在哪一步断掉。
#
# 用法：
#   bash scripts/cache-report.sh                     # 最近一次 run
#   bash scripts/cache-report.sh <run-id>            # 指定 run
#   bash scripts/cache-report.sh <run-id> --all      # 含未命中的步骤（默认也显示，只是标 0）
#
# 依赖：python3（只解析 JSON，不联网）。
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"

DATA_DIR="${DATA_DIR:-$REPO_ROOT/runlog/ai-agent/var}"
CALLS="${CALLS:-$DATA_DIR/logs/calls.jsonl}"

if [[ ! -f "$CALLS" ]]; then
  echo "cache-report: 找不到调用日志 $CALLS" >&2
  exit 1
fi

RUN_ID="${1:-}"
if [[ -z "$RUN_ID" ]]; then
  RUN_ID="$(python3 - "$CALLS" <<'PY'
import json, sys
last = ""
with open(sys.argv[1], encoding="utf-8") as f:
    for line in f:
        try:
            rec = json.loads(line)
        except Exception:
            continue
        if rec.get("run_id"):
            last = rec["run_id"]
print(last)
PY
)"
fi

if [[ -z "$RUN_ID" ]]; then
  echo "cache-report: 日志里没有任何 run" >&2
  exit 1
fi

python3 - "$CALLS" "$RUN_ID" <<'PY'
import json, sys

calls_path, run_id = sys.argv[1], sys.argv[2]
steps = []
with open(calls_path, encoding="utf-8") as f:
    for line in f:
        try:
            rec = json.loads(line)
        except Exception:
            continue
        if rec.get("run_id") != run_id:
            continue
        if rec.get("kind") != "llm.response":
            continue
        usage = rec.get("usage") or {}
        prompt = usage.get("prompt_tokens") or 0
        cached = usage.get("cached_tokens") or 0
        rate = usage.get("cache_hit_percent")
        if rate is None:
            rate = (cached / prompt * 100) if prompt else 0
        steps.append((rec.get("step") or 0, prompt, cached, max(prompt - cached, 0), rate))

if not steps:
    print(f"cache-report: run {run_id} 没有 llm.response 记录（可能 provider 未上报 usage）")
    sys.exit(0)

print(f"run: {run_id}")
print(f"{'step':>4} {'prompt':>9} {'cached':>9} {'miss':>9} {'hit%':>7}")
for step, prompt, cached, miss, rate in steps:
    bar = "#" * int(rate / 5)
    print(f"{step:>4} {prompt:>9} {cached:>9} {miss:>9} {rate:>6.1f}%  {bar}")

total_prompt = sum(s[1] for s in steps)
total_cached = sum(s[2] for s in steps)
overall = (total_cached / total_prompt * 100) if total_prompt else 0
print(f"\n累计: {total_cached}/{total_prompt} = {overall:.1f}%")

first = steps[0][4] if steps else 0
best = max(s[4] for s in steps)
print(f"首步 {first:.1f}% · 峰值 {best:.1f}% · 步数 {len(steps)}")

breaks = []
for i in range(1, len(steps)):
    prev, cur = steps[i - 1], steps[i]
    if prev[2] >= 2000 and prev[2] - cur[2] > max(2000, prev[2] * 0.05):
        breaks.append((cur[0], prev[2], cur[2]))
if breaks:
    print("疑似缓存断裂:")
    for step, before, after in breaks:
        print(f"  step {step}: cached {before} -> {after}")
else:
    print("未发现断裂（cached 单调增长）")
PY
