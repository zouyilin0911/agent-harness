#!/usr/bin/env bash
# TokenHub 冒烟：普通对话 + 工具调用能力（不打印密钥，不 source profile）
set -uo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT" || exit 1
. "$ROOT/scripts/lib-key.sh"

KEY="$(read_profile_key TOKEN_HUB_APIKEY)"
BASE="${TOKEN_HUB_BASE_URL:-https://cn-api.tokenhub.com/v1}"
MODEL="${1:-deepseek-v4.1-flash}"

if [ -z "$KEY" ]; then echo "KEY_MISSING"; exit 1; fi

echo "=== 1) plain chat (model=$MODEL) ==="
curl -sS --max-time 60 "$BASE/chat/completions" \
  -H "Authorization: Bearer $KEY" \
  -H 'Content-Type: application/json' \
  -d "{\"model\":\"$MODEL\",\"messages\":[{\"role\":\"user\",\"content\":\"Say hello in one sentence.\"}],\"stream\":false}" \
  -o /tmp/th-chat.json -w 'http_code=%{http_code} time=%{time_total}s\n'
python3 - <<'PY'
import json,sys
try:
    d=json.load(open('/tmp/th-chat.json'))
except Exception as e:
    print('parse failed:', e); print(open('/tmp/th-chat.json').read()[:500]); sys.exit(0)
ch=(d.get('choices') or [{}])[0]
print('content:', (ch.get('message') or {}).get('content','')[:200])
print('usage:', d.get('usage'))
PY

echo
echo "=== 2) tool calling (model=$MODEL) ==="
curl -sS --max-time 60 "$BASE/chat/completions" \
  -H "Authorization: Bearer $KEY" \
  -H 'Content-Type: application/json' \
  -d "{\"model\":\"$MODEL\",\"messages\":[{\"role\":\"user\",\"content\":\"List files in the current directory. You must call the tool.\"}],\"tools\":[{\"type\":\"function\",\"function\":{\"name\":\"list_dir\",\"description\":\"list directory entries\",\"parameters\":{\"type\":\"object\",\"properties\":{\"path\":{\"type\":\"string\"}},\"required\":[\"path\"]}}}],\"stream\":false}" \
  -o /tmp/th-tool.json -w 'http_code=%{http_code} time=%{time_total}s\n'
python3 - <<'PY'
import json
try:
    d=json.load(open('/tmp/th-tool.json'))
except Exception as e:
    print('parse failed:', e); print(open('/tmp/th-tool.json').read()[:500]); raise SystemExit
ch=(d.get('choices') or [{}])[0]
msg=ch.get('message') or {}
print('finish_reason:', ch.get('finish_reason'))
print('tool_calls:', json.dumps(msg.get('tool_calls'), ensure_ascii=False)[:400])
print('content:', (msg.get('content') or '')[:120])
print('usage:', d.get('usage'))
PY
