#!/usr/bin/env bash
# 把明文凭据从 ~/.zsh_profile 迁到 ~/.config/ai-agent/env（600）。
#
# 只解析、不执行 profile；不打印任何密钥值，也不删除 profile 里的原文——
# 删除与轮换需要你本人确认后手工完成（脚本末尾会给出提示）。
#
# 用法:
#   bash scripts/migrate-secrets.sh            # 迁移 TOKEN_HUB_APIKEY / HUGGINGFACE_TOKEN
#   bash scripts/migrate-secrets.sh KEY1 KEY2  # 只迁移指定 key
set -euo pipefail
umask 077
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
. "$ROOT/scripts/lib-key.sh"

DEST="${XDG_CONFIG_HOME:-$HOME/.config}/ai-agent/env"
KEYS=("$@")
if [ ${#KEYS[@]} -eq 0 ]; then
  KEYS=(TOKEN_HUB_APIKEY HUGGINGFACE_TOKEN)
fi

mkdir -p "$(dirname "$DEST")"
chmod 700 "$(dirname "$DEST")" 2>/dev/null || true
[ -f "$DEST" ] || : >"$DEST"
chmod 600 "$DEST"

merged=()
missing=()
for name in "${KEYS[@]}"; do
  value="$(read_secret "$name")"
  if [ -z "$value" ]; then
    missing+=("$name")
    continue
  fi
  merged+=("$name")
  # 用 python 做"删掉同名行再追加"，避免 base64 之类的特殊字符被 shell 解释。
  NAME="$name" VALUE="$value" DEST="$DEST" python3 - <<'PY'
import os, re
dest = os.environ["DEST"]
name = os.environ["NAME"]
value = os.environ["VALUE"]
line = f'export {name}="{value}"\n'
with open(dest, encoding="utf-8") as f:
    lines = f.readlines()
pattern = re.compile(r'^\s*export\s+%s=' % re.escape(name))
kept = [l for l in lines if not pattern.match(l)]
with open(dest, "w", encoding="utf-8") as f:
    f.writelines(kept)
    if kept and not kept[-1].endswith("\n"):
        f.write("\n")
    f.write(line)
PY
done

mode="$(stat -c '%a' "$DEST" 2>/dev/null || echo unknown)"
echo "env file: $DEST (mode $mode)"
if [ "$mode" != "600" ]; then
  echo "warning: chmod 600 did not take effect (mode=$mode)." >&2
  echo "         On Windows/NTFS run this inside WSL, or restrict the file with icacls." >&2
fi

# NTFS 上 POSIX 权限只是模拟：chmod 600 后 stat 可能报 600，
# 但 Windows ACL 仍是 rw-r--r--，同机其他账户依旧可读。所以这里额外提示。
case "$(uname -s 2>/dev/null)" in
  MINGW* | MSYS* | CYGWIN*)
    winpath="$(cygpath -w "$DEST" 2>/dev/null || printf '%s' "$DEST")"
    cat >&2 <<EOF
warning: running under Git Bash on Windows — POSIX modes are emulated, NTFS ACLs still apply.
         Tighten it explicitly, then re-check:
           icacls "$winpath" /inheritance:r /grant:r "%USERNAME%":F
           icacls "$winpath"
         Or run this script inside WSL, where chmod is real.
EOF
    ;;
esac
if [ ${#merged[@]} -gt 0 ]; then
  echo "migrated: ${merged[*]}"
else
  echo "migrated: (none)"
fi
if [ ${#missing[@]} -gt 0 ]; then
  echo "not found (skipped): ${missing[*]}"
fi

# 提示哪些 key 仍留在 profile 里（只列名字，不列值）。
# 注意：不能问 secret_source——迁移后它优先命中新 env 文件，
# 会因为"已能从 env 读到"而漏掉 profile 里的残留明文。
leftover=()
for name in "${KEYS[@]}"; do
  if [ -n "$(_parse_key "$name" "$HOME/.zsh_profile")" ]; then
    leftover+=("$name")
  fi
done
if [ ${#leftover[@]} -gt 0 ]; then
  cat <<EOF

仍留在 ~/.zsh_profile 的明文 key: ${leftover[*]}
下一步（需你手工确认）：
  1. 从 ~/.zsh_profile 删除上述 export 行
  2. 到控制台轮换这些 token（它们已经以明文存在过磁盘上，应按已泄露处理）
  3. 确认 harness 仍能取到 key：bash scripts/env-check.sh
EOF
fi
