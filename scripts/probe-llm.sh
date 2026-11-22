#!/usr/bin/env bash
# 探测 TokenHub 端点可达性与可用模型（不打印密钥，不 source profile）
set -uo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT" || exit 1
. "$ROOT/scripts/lib-key.sh"

KEY="$(read_profile_key TOKEN_HUB_APIKEY)"
if [ -z "$KEY" ]; then
  echo "KEY_MISSING: TOKEN_HUB_APIKEY not set in ~/.zsh_profile"
  exit 1
fi
echo "KEY_SET: length=${#KEY}"

BASE="${TOKEN_HUB_BASE_URL:-https://cn-api.tokenhub.com/v1}"
echo "BASE: $BASE"

echo "--- /models ---"
curl -s --max-time 20 "$BASE/models" -H "Authorization: Bearer $KEY" | head -c 1200
echo
echo "--- done ---"
