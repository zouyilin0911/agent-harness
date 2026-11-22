#!/usr/bin/env bash
# 探测 TokenHub 端点可达性与可用模型（不打印密钥）
set -uo pipefail
[ -f "$HOME/.zsh_profile" ] && . "$HOME/.zsh_profile" >/dev/null 2>&1
[ -f "$HOME/.bashrc" ] && . "$HOME/.bashrc" >/dev/null 2>&1

KEY="${TOKEN_HUB_APIKEY:-${TOKENHUB_API_KEY:-}}"
if [ -z "$KEY" ]; then
  echo "KEY_MISSING: neither TOKEN_HUB_APIKEY nor TOKENHUB_API_KEY is set"
  exit 1
fi
echo "KEY_SET: length=${#KEY}"

BASE="${TOKEN_HUB_BASE_URL:-https://cn-api.tokenhub.com/v1}"
echo "BASE: $BASE"

echo "--- /models ---"
curl -s --max-time 20 "$BASE/models" -H "Authorization: Bearer $KEY" | head -c 1200
echo
echo "--- done ---"
