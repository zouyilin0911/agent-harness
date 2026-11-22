#!/usr/bin/env bash
# 探测 docker registry 连通性
set -u
for h in registry-1.docker.io docker.langfuse.com cgr.dev ghcr.io docker.m.daocloud.io dockerproxy.com registry.cn-hangzhou.aliyuncs.com; do
  code=$(curl -s -o /dev/null -w '%{http_code}' --max-time 8 "https://$h/v2/" 2>/dev/null)
  t=$(curl -s -o /dev/null -w '%{time_total}' --max-time 8 "https://$h/v2/" 2>/dev/null)
  printf '%-32s %s  %ss\n' "$h" "${code:-TIMEOUT}" "${t:-0}"
done
echo '--- docker info registries ---'
docker info 2>/dev/null | sed -n '/Registry Mirrors/,+5p'
