#!/usr/bin/env bash
# 安全读取 ~/.zsh_profile 里的单个 KEY，只解析、不执行任何 shell 代码。
# 用途：脚本需要某个凭据时用它，避免 `source ~/.zsh_profile` 把其它明文凭据（如 HUGGINGFACE_TOKEN）export 进环境。
#
# 用法（需先 `source scripts/lib-key.sh`）：
#   API_KEY="$(read_profile_key TOKEN_HUB_APIKEY)"

read_profile_key() {
  local name="$1"
  [ -f "$HOME/.zsh_profile" ] || { printf ''; return 0; }
  python3 - "$name" <<'PY'
import os, re, sys
name = sys.argv[1]
text = open(os.path.expanduser('~/.zsh_profile'), encoding='utf-8', errors='ignore').read()
m = re.search(r'^[ \t]*export[ \t]+%s=["\']?([^"\'\n]+)["\']?' % re.escape(name), text, re.M)
if m:
    sys.stdout.write(m.group(1).strip())
PY
}
