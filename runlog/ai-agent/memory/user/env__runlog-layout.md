---
subject: env/runlog-layout
tags: [环境, 路径]
updated: 2026-11-23
sources: [run-manual]
---

## 事实
ai-agent 的长期记忆与日志默认放在仓库内 `runlog/ai-agent/`：memory/ 是 Markdown 真源，var/ 是派生运行时数据。原 F:/ai-agent/ 已改名迁移到此处。

## 影响
data-dir 与 memory-dir 必须是 `runlog/ai-agent/` 下互不嵌套的兄弟目录，启动时校验；相对路径在 Windows 与 WSL 下都可用（WSL 见 /mnt/d/.../runlog/ai-agent/）。
