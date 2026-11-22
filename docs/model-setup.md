# 模型接入：vLLM 自部署 与 DeepSeek

> C 档只需要一个能说 OpenAI Chat Completions 协议的端点。两种都用同一份代码路径：`LLM_BASE_URL` + `LLM_API_KEY` + `LLM_MODEL`。

---

## 1. DeepSeek（最快能用）

```bash
export LLM_BASE_URL=https://api.deepseek.com/v1
export LLM_API_KEY=sk-xxxxxxxx
export LLM_MODEL=deepseek-chat          # 或 deepseek-reasoner
```

注意：
- 工具调用（function calling）用 `deepseek-chat`，`deepseek-reasoner` 对 tool_calls 支持有限，C 档先用 chat。
- 首次调用前用 curl 自检一次：
  ```bash
  curl -s $LLM_BASE_URL/chat/completions -H "Authorization: Bearer $LLM_API_KEY" \
    -H 'Content-Type: application/json' \
    -d '{"model":"deepseek-chat","messages":[{"role":"user","content":"ping"}],"max_tokens":8}'
  ```

---

## 2. vLLM 自部署（本地/局域网）

### 2.1 前提

- 需要 NVIDIA GPU + 容器内可见（`nvidia-smi` 能跑通）。
- **镜像拉取是当前最大阻碍**（2026-11-22 实测：`registry-1.docker.io` 直连超时，加速器只稳定代理 `library/*`）。`vllm/vllm-openai` 属非 library 命名空间，大概率要换加速器或离线导入。

### 2.2 启动（镜像可用时）

```bash
docker run -d --gpus all --ipc=host -p 8000:8000 \
  -v ~/.cache/huggingface:/root/.cache/huggingface \
  vllm/vllm-openai:latest \
  --model Qwen/Qwen2.5-7B-Instruct \
  --served-model-name qwen2.5-7b \
  --enable-auto-tool-choice \
  --tool-call-parser hermes \
  --max-model-len 32768
```

- `--enable-auto-tool-choice` + `--tool-call-parser` 是**工具调用必需**，不加则模型不会返回 `tool_calls`。
- `--tool-call-parser` 取值随模型系列变化（Qwen 常用 `hermes`；Llama 3.1 用 `llama3_json`；Mistral 用 `mistral`），拿不准就先 `--help` 看当前版本支持列表。
- 显存不够时加 `--gpu-memory-utilization 0.85`、`--max-model-len 8192`。

### 2.3 接入

```bash
export LLM_BASE_URL=http://127.0.0.1:8000/v1
export LLM_API_KEY=EMPTY          # vLLM 默认不校验，但客户端要带个头
export LLM_MODEL=qwen2.5-7b       # 必须等于 --served-model-name
```

自检：

```bash
curl -s http://127.0.0.1:8000/v1/models
```

### 2.4 选型建议（C 档）

| 模型 | 显存 | 工具调用 | 建议 |
| --- | --- | --- | --- |
| Qwen2.5-7B-Instruct | ~16GB | 好 | **首选**，中文与 tool_parsing 都稳 |
| Qwen2.5-14B-Instruct | ~28GB | 更好 | 有卡就上 |
| DeepSeek-V3 类（671B） | 多卡 | 很好 | 本地不现实，直接走 API |

**C 档判断**：如果 vLLM 起不来，**先用 DeepSeek API 把内核验证完**，vLLM 作为"生产可替换项"留到 B 档。不要为了本地推理卡住 C 档验收。

---

## 3. 代码层约定

`internal/llm/openai.go` 只依赖这三件事：

| 变量 | 含义 | 默认 |
| --- | --- | --- |
| `LLM_BASE_URL` | 到 `/v1` 为止的根 | 无，必填 |
| `LLM_API_KEY` | Bearer token | 空（vLLM 可空） |
| `LLM_MODEL` | 模型名 | 无，必填 |

- 两家协议差异（`tool_calls` 格式、`finish_reason` 取值）在这一层抹平，上层只看到 `schema.Message`。
- 429/5xx/网络错误重试 2 次（指数退避），4xx（除 429）不重试——参数错重试没意义。
- 超时：整体 120s，首字节 30s（vLLM 冷启动首次推理会慢）。

---

## 4. 成本粗算（决定验收任务规模）

| 场景 | 单任务 token 估算 | DeepSeek 价格量级 | 3 类验收 × 10 次 |
| --- | --- | --- | --- |
| 修 bug | 8k~15k | 便宜 | 约 30 次 × 12k ≈ 36 万 token |
| 批量重命名 | 3k~6k | 便宜 | — |
| 读日志 | 5k~10k | 便宜 | — |

结论：**验收阶段的 API 成本可以忽略**（个位数人民币），不要为了省钱去调本地模型而拖慢验证。
