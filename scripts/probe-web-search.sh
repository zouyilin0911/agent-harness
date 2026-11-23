#!/usr/bin/env bash
# 探测网关是否接受 DeepSeek 服务端联网工具（deepseek_web_search / deepseek_read_url）。
#
# 为什么要单独探：这两条工具声明走的是「模型自己搜」的计费路径，工具调用不计费；
# 但部分 OpenAI 兼容网关（含部分中转）不认识该字段，会直接 400。
# harness 自身会降级重试，只是那样 web search 就静默失效了 —— 这里给出明确结论。
#
# 不打印密钥，不 source profile。退出码：0 支持 / 2 被拒绝 / 1 其它错误。
set -uo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT" || exit 1
. "$ROOT/scripts/lib-key.sh"

KEY="${LLM_API_KEY:-$(read_profile_key TOKEN_HUB_APIKEY)}"
if [ -z "$KEY" ]; then
  echo "KEY_MISSING: TOKEN_HUB_APIKEY/LLM_API_KEY 都没读到"
  exit 1
fi

BASE="${LLM_BASE_URL:-${TOKEN_HUB_BASE_URL:-https://cn-api.tokenhub.com/v1}}"
MODEL="${LLM_MODEL:-deepseek-v4.1-flash}"
echo "BASE: $BASE"
echo "MODEL: $MODEL"

BODY=$(mktemp)
trap 'rm -f "$BODY"' EXIT

read -r -d '' PAYLOAD <<JSON
{
  "model": "$MODEL",
  "messages": [
    {"role": "user", "content": "用一句话回答：DeepSeek 搜索和抓取接口是哪天开放的？请联网确认。"}
  ],
  "tools": [
    {"type": "deepseek_web_search", "name": "deepseek_web_search"},
    {"type": "deepseek_read_url", "name": "deepseek_read_url"}
  ],
  "stream": false
}
JSON

CODE=$(curl -s --max-time 120 -o "$BODY" -w '%{http_code}' \
  "$BASE/chat/completions" \
  -H "Authorization: Bearer $KEY" \
  -H "Content-Type: application/json" \
  -d "$PAYLOAD")

echo "HTTP: $CODE"

case "$CODE" in
  200)
    python3 - "$BODY" <<'PY'
import json, sys
data = json.load(open(sys.argv[1], encoding='utf-8'))
usage = data.get('usage') or {}
stu = usage.get('server_tool_use') or {}
msg = (data.get('choices') or [{}])[0].get('message') or {}
print('server_tool_use:', stu if stu else '(none — 模型这次没联网)')
print('annotations:', len(msg.get('annotations') or []))
print('server_tool_calls:', len(msg.get('server_tool_calls') or []))
print('usage:', {k: usage.get(k) for k in ('prompt_tokens', 'completion_tokens', 'total_tokens')})
text = (msg.get('content') or '').strip().replace('\n', ' ')
print('answer:', text[:200])
PY
    echo "RESULT: 网关接受服务端联网工具，harness 里 -web-search deepseek 可生效"
    ;;
  400)
    echo "RESULT: 网关拒绝了请求（400）。大概率是不认识 deepseek_web_search 这个工具类型。"
    echo "        可改用官方端点：LLM_BASE_URL=https://api.deepseek.com/v1 再试。"
    head -c 600 "$BODY"; echo
    exit 2
    ;;
  *)
    echo "RESULT: 非预期状态，检查 base_url / 密钥 / 模型名。"
    head -c 600 "$BODY"; echo
    exit 1
    ;;
esac
