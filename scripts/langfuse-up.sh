#!/usr/bin/env bash
# 启动本地 Langfuse（自托管）
# 用法： bash scripts/langfuse-up.sh
set -uo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT/deploy/langfuse" || exit 1

if ! command -v docker >/dev/null 2>&1; then
  echo "[x] 没有 docker，请在 WSL 里装 Docker 或打开 Docker Desktop 的 WSL 集成" >&2
  exit 1
fi

if ! docker info >/dev/null 2>&1; then
  echo "[x] docker daemon 没起来" >&2
  exit 1
fi

[ -f .env ] || { cp .env.example .env; echo "[i] 已生成 deploy/langfuse/.env（开发用弱密钥，勿用于生产）"; }

echo "[i] 拉镜像并启动（首次会下载数 GB，耐心等）..."
docker compose --env-file .env up -d

echo "[i] 等待 langfuse-web 就绪 ..."
for i in $(seq 1 60); do
  code="$(curl -s -o /dev/null -w '%{http_code}' --max-time 3 http://127.0.0.1:3100/api/public/health 2>/dev/null)"
  if [ "$code" = "200" ]; then
    echo "[✓] Langfuse 就绪： http://localhost:3100"
    docker compose ps --format 'table {{.Name}}\t{{.Status}}'
    exit 0
  fi
  sleep 5
done

echo "[!] 3 分钟内未就绪，当前状态：" >&2
docker compose ps
echo "[i] 看日志： docker compose -f deploy/langfuse/docker-compose.yml logs -f langfuse-web" >&2
exit 1
