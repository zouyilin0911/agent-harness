#!/usr/bin/env bash
# 逐个探测 Langfuse 依赖镜像能否拉取（用于排查 registry 问题）
set -u
pull_one() {
  img="$1"
  printf '%-55s ' "$img"
  out=$(timeout 90 docker pull "$img" 2>&1)
  rc=$?
  if [ $rc -eq 0 ]; then
    echo "OK"
  else
    echo "FAIL($rc) $(echo "$out" | tail -1 | cut -c1-120)"
  fi
}
pull_one docker.io/library/postgres:17
pull_one docker.io/library/redis:7
pull_one docker.io/clickhouse/clickhouse-server:26.3.62.3
pull_one cgr.dev/chainguard/minio
pull_one docker.langfuse.com/langfuse/langfuse:4
pull_one docker.langfuse.com/langfuse/langfuse-worker:4
