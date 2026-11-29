#!/usr/bin/env bash
# 下载并校验 microsandbox 的 runtime（msb + libkrunfw），供 microVM 后端使用。
#
# 用途：GitHub Releases 直连不通时，用 release 镜像站把两个文件拉下来，
# 之后 `-sandbox microsandbox -sandbox-msb ... -sandbox-libkrunfw ...` 就不用再联网装 runtime。
#
# 用法:
#   bash scripts/msb-runtime.sh                 # 装到 ~/.local/share/msb-runtime
#   bash scripts/msb-runtime.sh /opt/msb        # 指定目录
#   MSB_VERSION=0.8.3 MSB_RELEASE_MIRROR=https://gh-proxy.com/ bash scripts/msb-runtime.sh
#
# 镜像站必须能透传 GitHub 的 releases/download 路径（gh-proxy.com 可用；纯 Docker
# registry 镜像不行——msb/libkrunfw 是 release 资产，不在 registry 里）。
set -euo pipefail

VERSION="${MSB_VERSION:-0.8.3}"
MIRROR="${MSB_RELEASE_MIRROR:-https://gh-proxy.com/}"
DEST="${1:-$HOME/.local/share/msb-runtime}"

case "$(uname -s)" in
  Linux) ;;
  *) echo "error: this script supports Linux only (got $(uname -s)); on Windows run it inside WSL" >&2; exit 1 ;;
esac
case "$(uname -m)" in
  x86_64|amd64) ARCH=x86_64 ;;
  aarch64|arm64) ARCH=aarch64 ;;
  *) echo "error: unsupported arch $(uname -m)" >&2; exit 1 ;;
esac

MSB="msb-linux-${ARCH}"
KRUNFW="libkrunfw-linux-${ARCH}.so"
BASE="${MIRROR}https://github.com/superradcompany/microsandbox/releases/download/v${VERSION}"

mkdir -p "$DEST"
cd "$DEST"

echo "runtime v${VERSION} (${ARCH}) -> $DEST"
for f in "$MSB" "$KRUNFW" checksums.sha256; do
  echo "  fetching $f"
  curl -fL --retry 2 -o "$f" "$BASE/$f"
done

# 只校验我们要的两个文件；资产名与官方一致，可直接用 checksums.sha256。
if ! grep -E "(${MSB}|${KRUNFW})\$" checksums.sha256 | sha256sum -c - >/dev/null 2>&1; then
  echo "error: checksum verification failed" >&2
  exit 1
fi
echo "  checksums ok"

chmod +x "$MSB"
"$DEST/$MSB" --version

cat <<TIP

use it with:
  -sandbox microsandbox \\
  -sandbox-image docker.m.daocloud.io/library/alpine:3.19 \\
  -sandbox-msb "$DEST/$MSB" \\
  -sandbox-libkrunfw "$DEST/$KRUNFW"
TIP
