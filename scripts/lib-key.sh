#!/usr/bin/env bash
# 安全读取单个凭据：只解析、不执行任何 shell 代码。
#
# 查找顺序与 harness 的 config.DefaultEnvFiles 一致：
#   1. ${XDG_CONFIG_HOME:-~/.config}/ai-agent/env（推荐，权限 600）
#   2. ~/.zsh_profile（历史位置，可能混着别的明文 key）
#   3. ~/.profile
# 这样脚本与 harness 看到的是同一份配置，也不会因为 `source` 把
# HUGGINGFACE_TOKEN 之类的凭据全部 export 进当前 shell。
#
# 用法（需先 `source scripts/lib-key.sh`）：
#   KEY="$(read_secret TOKEN_HUB_APIKEY)"
#   echo "$(secret_source TOKEN_HUB_APIKEY)"   # 命中的文件路径，找不到时为空

secret_files() {
  printf '%s\n' \
    "${XDG_CONFIG_HOME:-$HOME/.config}/ai-agent/env" \
    "$HOME/.zsh_profile" \
    "$HOME/.profile"
}

# _parse_key NAME FILE... → 第一个命中的值（按文件顺序）
_parse_key() {
  local name="$1"; shift
  python3 - "$name" "$@" <<'PY'
import os, re, sys
name = sys.argv[1]
pattern = re.compile(r'^[ \t]*export[ \t]+%s=["\']?([^"\'\n#]+)["\']?' % re.escape(name), re.M)
for path in sys.argv[2:]:
    try:
        text = open(os.path.expanduser(path), encoding='utf-8', errors='ignore').read()
    except OSError:
        continue
    m = pattern.search(text)
    if m:
        sys.stdout.write(m.group(1).strip())
        break
PY
}

# read_secret NAME → 值（找不到输出空串，退出码始终 0）
read_secret() {
  local name="$1" file
  local files=()
  # 逐行读而不是 $(secret_files) 直接展开：$HOME 带空格（Windows 用户名常见）
  # 时无引号展开会把一个路径拆成两个。
  while IFS= read -r file; do
    [ -n "$file" ] && files+=("$file")
  done <<EOF
$(secret_files)
EOF
  if [ ${#files[@]} -eq 0 ]; then
    printf ''
    return 0
  fi
  _parse_key "$name" "${files[@]}"
}

# 兼容旧名字：早期脚本调用 read_profile_key。
read_profile_key() {
  read_secret "$1"
}

# secret_source NAME → 命中的文件路径（找不到输出空串）
secret_source() {
  local name="$1" file value
  while IFS= read -r file; do
    [ -n "$file" ] || continue
    [ -f "$file" ] || continue
    value="$(_parse_key "$name" "$file")"
    if [ -n "$value" ]; then
      printf '%s' "$file"
      return 0
    fi
  done <<EOF
$(secret_files)
EOF
  printf ''
}
