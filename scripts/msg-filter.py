#!/usr/bin/env python3
"""git filter-branch 的 --msg-filter：把中文 commit 主题替换成英文。
只匹配第一行；未命中的原样输出。"""
import sys

MAPPING = {
    "docs: 架构方案 v0.2、7 份调研与老板评审（C 档获批）":
        "docs: architecture v0.2, 7 research notes, and boss review (C tier approved)",
    "feat(core): Phase 1 框架层（schema/event/logx/sandbox/tools）+ 安全回归":
        "feat(core): phase 1 skeleton (schema/event/logx/sandbox/tools) + security regression",
    "refactor(logs): switch runtime-facing strings to English":
        "refactor(logs): switch runtime-facing strings to English",
    "feat(core): Phase 2 LLM provider、ReAct 循环与 CLI（C 档闭环可跑）":
        "feat(core): phase 2 LLM provider, ReAct loop, and CLI (C tier runs end-to-end)",
    "feat(skills): self-learning tool PoC + split argv/string sandbox whitelists":
        "feat(skills): self-learning tool PoC + split argv/string sandbox whitelists",
    "test(acceptance): 用 TokenHub 真实模型跑完 C 档三类任务（2/3 通过）":
        "test(acceptance): run C-tier acceptance with TokenHub real model (2/3 pass)",
    "feat(config): TokenHub 配置化 + 修 learned tool cwd / rename_file / git ceiling（验收 3/3）":
        "feat(config): TokenHub config + fix learned-tool cwd, rename_file, git ceiling (3/3 pass)",
    "feat(config): API key 三级兜底（config > env > dotenv 解析 ~/.zsh_profile）":
        "feat(config): three-tier API key resolution (config > env > dotenv)",
    "chore(config): init-config 不再把密钥写入配置文件":
        "chore(config): stop writing secrets into config.local.json",
    "feat(board): B1 DAG 任务板 + 就绪集调度（JoinAll/JoinAny + 写集冲突 + 事件）":
        "feat(board): B1 DAG task board + ready-set scheduler (JoinAll/JoinAny + write-scope + events)",
}

msg = sys.stdin.read()
first = msg.split("\n", 1)[0].rstrip("\r\n")
if first in MAPPING:
    sys.stdout.write(MAPPING[first] + "\n")
else:
    sys.stdout.write(msg)
