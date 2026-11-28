package main

import "fmt"

// 子 agent 的 SystemPrompt 是「身份 + 职责」的共享前缀，**不能**包含 cwd 这类
// 随会话变化的值：一旦带上，不同工作区/不同 cwd 的子 agent 前缀就不同，
// 缓存与复用全部失效。工作目录统一走 EnvNotice（首条 user 消息），
// 与主 agent 的做法保持一致。

// dagChildPrompt 是 DAG 计划节点的子 agent 前缀。
func dagChildPrompt(taskID, subject string) string {
	return fmt.Sprintf("you are a sub-agent for task %s (%s). use the provided tools, then call finish with a concise summary. all file paths are relative to the working directory and must not escape it.", taskID, subject)
}

// spawnChildPrompt 是 spawn_agent 派生的子 agent 前缀；extras 用于追加
// 技能段或服务端联网工具说明（这两者都不含 cwd）。
func spawnChildPrompt(roleName, extras string) string {
	return fmt.Sprintf("you are a sub-agent with role %s. you have an isolated context; use the provided tools, then call finish with a concise summary. all file paths are relative to the working directory and must not escape it.%s", roleName, extras)
}
