# Langfuse 本地自托管（开发用）

看「用户查询 → LLM 调用」这条链路的 trace：模型、token、成本、延迟、工具调用、子 agent 树。

## 快速开始

```bash
# 在 WSL 里执行（Windows 侧 docker CLI 也可以用，注意 WSL 路径）
bash scripts/langfuse-up.sh      # 首次会拉数 GB 镜像，耐心等
# 打开 http://localhost:3100
bash scripts/langfuse-down.sh    # 停止，数据卷保留
```

首次启动后 `.env` 里配了 `LANGFUSE_INIT_*`，会自动建好组织/项目/API Key，**不用手点 UI**：

| 项 | 值 |
| --- | --- |
| Public Key | `pk-lf-local-dev` |
| Secret Key | `sk-lf-local-dev` |
| 登录邮箱 | `dev@local` / `devpassword` |

> 这些是开发用弱密钥，只允许本机使用。真实环境请用 `openssl rand -hex 32` 重新生成。

## 端口

| 服务 | 宿主机 | 容器内 | 说明 |
| --- | --- | --- | --- |
| langfuse-web | **3100** | 3000 | 3000 被 open-webui 占用，所以改到 3100 |
| minio | 9190 / 9191 | 9000 / 9001 | 9190 给浏览器直传媒体 |
| postgres / redis / clickhouse | 均绑 `127.0.0.1` | 5432 / 6379 / 8123 | 不对外 |

改端口时记得同步 `.env` 的 `NEXTAUTH_URL` 与 `LANGFUSE_S3_MEDIA_UPLOAD_ENDPOINT`。

## 接入方式（Go）

**不要用社区 Go SDK**（都只有 45★），用官方 OpenTelemetry：

- 端点：`http://localhost:3100/api/public/otel`
- 认证：HTTP Basic，`base64(pk-lf-local-dev:sk-lf-local-dev)`
- 必需头：`x-langfuse-ingestion-version: 4`（不带会延迟最多 10 分钟）
- 只支持 OTLP/HTTP（JSON 或 protobuf），**不支持 gRPC**

```bash
# 自检：发一个空请求，看是否 400 而不是 404（说明端点活着）
curl -s -o /dev/null -w '%{http_code}\n' -X POST \
  -H "Authorization: Basic $(printf 'pk-lf-local-dev:sk-lf-local-dev' | base64 -w0)" \
  -H 'Content-Type: application/json' \
  http://localhost:3100/api/public/otel/v1/traces -d '{}'
```

## 数据落在哪

全部在 docker volume 里（`langfuse_postgres_data`、`langfuse_clickhouse_data`、`langfuse_minio_data`、`langfuse_redis_data`），**不进仓库**。
要彻底清空：`docker compose down -v`（轨迹全丢，慎用）。

## 排查

```bash
docker compose -f deploy/langfuse/docker-compose.yml ps
docker compose -f deploy/langfuse/docker-compose.yml logs -f langfuse-web
curl -s http://localhost:3100/api/public/health
```

常见问题：

- **镜像拉不动**：本机走的是 Docker 镜像加速（`docker.m.daocloud.io`）。`registry-1.docker.io` 直连会超时，属正常。
- **web 起不来但容器是 running**：它在跑数据库迁移，等 1~3 分钟。
- **3100 打不开**：确认 `docker compose ps` 里 `langfuse-web` 端口映射是 `3100->3000`。
