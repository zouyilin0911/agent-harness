#!/usr/bin/env bash
# 检查 TokenHub 环境变量与端点（不 source profile，输出脱敏）
set -uo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT" || exit 1
. "$ROOT/scripts/lib-key.sh"

echo "=== profile 结构（脱敏）==="
if [ -f "$HOME/.zsh_profile" ]; then
  sed -E 's/((TOKEN|API|SECRET|KEY)[A-Z_]*=).*/\1<hidden>/' "$HOME/.zsh_profile"
else
  echo "no ~/.zsh_profile"
fi

echo
echo "=== 只读 key（脱敏，显示来源文件）==="
for name in TOKEN_HUB_APIKEY HUGGINGFACE_TOKEN TOKEN_HUB_BASE_URL; do
  val="$(read_secret "$name")"
  if [ -n "$val" ]; then
    src="$(secret_source "$name")"
    echo "$name: SET (len=${#val}, source=${src/#$HOME/~})"
  else
    echo "$name: MISSING"
  fi
done

KEY="$(read_secret TOKEN_HUB_APIKEY)"
if [ -z "$KEY" ]; then
  echo "RESULT: KEY_MISSING"
  exit 1
fi

BASE="${TOKEN_HUB_BASE_URL:-https://cn-api.tokenhub.com/v1}"
echo
echo "=== GET $BASE/models ==="
curl -sS --max-time 25 "$BASE/models" -H "Authorization: Bearer $KEY" -o /tmp/tokenhub-models.json -w 'http_code=%{http_code}\n' || echo "curl failed: $?"
head -c 800 /tmp/tokenhub-models.json 2>/dev/null
echo
