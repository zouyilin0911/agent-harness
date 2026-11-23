---
subject: arch/memory-layers
tags: [架构, 记忆]
updated: 2026-11-23
sources: [run-manual]
---

## 事实
记忆分四层：user/project 是 MD 真源，session 是候选，var/runs 是会话流，var/index 是可重建索引。

## 影响
Agent 只能写 session 候选；蒸馏器审阅后才写入 user/project。
