#!/usr/bin/env bash
# 检查 TokenHub 环境变量与端点（所有输出都脱敏）
set -uo pipefail
cd "$(dirname "$0")/.." || exit 1

echo "=== profile 结构（脱敏）==="
if [ -f "$HOME/.zsh_profile" ]; then
  sed -E 's/((TOKEN|API|SECRET|KEY)[A-Z_]*=).*/\1<hidden>/' "$HOME/.zsh_profile"
else
  echo "no ~/.zsh_profile"
fi

echo
echo "=== source 后变量状态 ==="
# 注意：~/.zsh_profile 里有引用未定义变量的语句，必须关掉 set -u 再 source，否则会直接退出。
set +u
# shellcheck disable=SC1090
. "$HOME/.zsh_profile" >/dev/null 2>&1 || echo "source failed: $?"
set -u
for name in TOKEN_HUB_APIKEY TOKENHUB_API_KEY TOKEN_HUB_BASE_URL; do
  val="${!name:-}"
  if [ -n "$val" ]; then
    echo "$name: SET (len=${#val})"
  else
    echo "$name: MISSING"
  fi
done

KEY="${TOKEN_HUB_APIKEY:-${TOKENHUB_API_KEY:-}}"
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
