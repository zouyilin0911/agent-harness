#!/usr/bin/env bash
# 生成 config.local.json（含真实 key，已被 .gitignore 忽略），输出脱敏
set -uo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT" || exit 1

set +u
# shellcheck disable=SC1090
. "$HOME/.zsh_profile" >/dev/null 2>&1
set -u

if [ ! -f config.example.json ]; then
  echo "config.example.json not found"; exit 1
fi

python3 - "$ROOT" <<'PY'
import json, os, sys
root = sys.argv[1]
cfg = json.load(open(os.path.join(root, "config.example.json")))
key = os.environ.get("TOKEN_HUB_APIKEY", "")
cfg.setdefault("llm", {})["api_key"] = key
cfg["llm"]["api_key_env"] = "TOKEN_HUB_APIKEY"
out = os.path.join(root, "config.local.json")
with open(out, "w") as f:
    json.dump(cfg, f, indent=2)
    f.write("\n")
print("wrote config.local.json")
print("  base_url =", cfg["llm"].get("base_url"))
print("  model    =", cfg["llm"].get("model"))
print("  api_key  =", ("set, len=%d" % len(key)) if key else "MISSING")
PY
