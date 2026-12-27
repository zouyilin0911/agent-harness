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

## 接入 Harness（已实现）

Go 侧集成在 `internal/telemetry`（零第三方依赖，直接发 OTLP/HTTP JSON），CLI 与 daemon 共用；
**默认关闭**，导出失败只警告一次，绝不影响 agent 主流程。

配置 `config.local.json`（或用环境变量 `LANGFUSE_ENABLED` / `LANGFUSE_PUBLIC_KEY` / `LANGFUSE_SECRET_KEY` / `LANGFUSE_ENDPOINT`）：

```json
{
  "telemetry": {
    "enabled": true,
    "endpoint": "http://127.0.0.1:3100/api/public/otel/v1/traces",
    "public_key": "pk-lf-local-dev",
    "secret_key": "sk-lf-local-dev"
  }
}
```

CLI 快速开关：

```bash
LANGFUSE_PUBLIC_KEY=pk-lf-local-dev LANGFUSE_SECRET_KEY=sk-lf-local-dev \
  go run ./cmd/harness -fake -langfuse -task "list files and finish"
```

span 树与会话映射：

| Harness 事件 | Langfuse observation | 父子关系 |
| --- | --- | --- |
| `run.started` / `run.finished` | root `span`（任务摘要 / 完成摘要 / token） | 根 |
| `llm.request` + `llm.response` | `generation`（model / usage / 缓存命中） | root 的子节点 |
| `tool.call` + `tool.result` | `tool`（参数与结果预览、错误标记） | 同 step 的 generation 子节点 |
| `approval.decision` | `event`（审批来源、allow/deny） | 对应 tool 子节点 |
| `memory.compacted` / `run.error` | `event` / root 错误状态 | root 子节点 |

- `langfuse.session.id` 挂在**每个 span** 上：daemon 用 `thread_id`，CLI 用 `run_id`（也可用 `telemetry.session_id` 覆盖）。
- 默认只上传脱敏后 ≤2048 字符的参数/结果/摘要预览；`sk-*` / `Bearer` / `api_key` 等凭据会被替换成 `[redacted]`；`max_content_chars` 设负数可完全不传内容。
- 发送头固定带 `x-langfuse-ingestion-version: 4`，认证用 Basic（`public_key:secret_key`），若只给 `secret_key` 则走 Bearer + `langfuse-project-id`。
- 事实源仍是 `calls.jsonl` / `events.jsonl`，Langfuse 只是可视化投影，不参与执行链路。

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
