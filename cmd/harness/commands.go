package main

// dispatchLocal 处理不需要 LLM 的管理命令（approvals / mcp / skills / eval）。
// 返回 (退出码, 是否已处理)；这些命令都不该拉起事件总线、记忆索引或 provider。
func dispatchLocal(o options, lay layout) (int, bool) {
	if o.approvalsList || o.approvalsRevoke != "" {
		return runApprovalsCommand(o.approvalsList, o.approvalsRevoke, lay.approvalsPath), true
	}

	// MCP 管理：安装 / 注册 / 卸载 / 列举 / 试连。
	if o.mcpInstall != "" || o.mcpAdd != "" || o.mcpRemove != "" || o.mcpList || o.mcpTest {
		return runMCPCommand(mcpCommand{
			Install: o.mcpInstall,
			Add:     o.mcpAdd,
			Remove:  o.mcpRemove,
			List:    o.mcpList,
			Test:    o.mcpTest,
			Force:   o.mcpForce,
			Home:    lay.mcpHome,
			Project: lay.mcpDir,
			WorkDir: lay.workDir,
		}), true
	}

	// 技能管理：安装 / 卸载 / 列举。
	if o.skillsInstall != "" || o.skillsRemove != "" || o.skillsList {
		return runSkillsCommand(skillsCommand{
			Install: o.skillsInstall,
			Remove:  o.skillsRemove,
			List:    o.skillsList,
			Force:   o.skillsForce,
			Status:  o.skillsStatus,
			Smoke:   o.skillsSmoke,
			Home:    lay.skillsHome,
			Project: lay.skillsDir,
		}), true
	}

	// 评测：纯重放，不需要 provider、事件总线或记忆索引。
	if o.evalDir != "" {
		return runEvalCommand(o.evalDir, o.evalUpdate), true
	}

	return 0, false
}
