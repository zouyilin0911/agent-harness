#!/usr/bin/env bash
# 生成 config.local.json（不含密钥；key 只来自环境变量或 ~/.zsh_profile）
set -uo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT" || exit 1

if [ ! -f config.example.json ]; then
  echo "config.example.json not found"; exit 1
fi

python3 - "$ROOT" <<'PY'
import json, os, sys
root = sys.argv[1]
cfg = json.load(open(os.path.join(root, "config.example.json")))
cfg.setdefault("llm", {})["api_key"] = ""            # 密钥不落配置
cfg["llm"]["api_key_env"] = "TOKEN_HUB_APIKEY"
out = os.path.join(root, "config.local.json")
with open(out, "w") as f:
    json.dump(cfg, f, indent=2)
    f.write("\n")
print("wrote config.local.json (no secret)")
print("  base_url =", cfg["llm"].get("base_url"))
print("  model    =", cfg["llm"].get("model"))
print("  api_key  = (empty, resolved from env or ~/.zsh_profile)")
PY
