package tools

// exec 工具：命令经由 sandbox.Runner 执行；执行本轮写出的程序需要授权。
import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/zouyilin0911/agent-harness/internal/policy"
	"github.com/zouyilin0911/agent-harness/internal/sandbox"
)

type execTool struct {
	runner sandbox.Runner
	state  *turnState
	// scope 是主工作区的 label，用于风险判定与授权申请。
	scope string
}

func newExecTool(runner sandbox.Runner, state *turnState) Tool {
	return &execTool{runner: runner, state: state, scope: policy.ScopeWorkspace}
}

func newExecToolWithScope(runner sandbox.Runner, state *turnState, scope string) Tool {
	if strings.TrimSpace(scope) == "" {
		scope = policy.ScopeWorkspace
	}
	return &execTool{runner: runner, state: state, scope: scope}
}

func (t *execTool) Reset() {
	if t.state != nil {
		t.state.Reset()
	}
}

func (*execTool) Name() string { return "exec" }
func (*execTool) Description() string {
	return "execute a shell command inside the working directory under the sandbox; only whitelisted commands are allowed, with a 30s timeout and 8KB output truncation. Running a program written by the agent in this turn requires human confirmation."
}
func (*execTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"command":{"type":"string","description":"shell command to execute"}},"required":["command"]}`)
}
func (t *execTool) Execute(ctx context.Context, args map[string]any) Result {
	command, err := stringArg(args, "command")
	if err != nil {
		return Result{Content: err.Error(), IsError: true}
	}
	if t.runner == nil {
		return Result{Content: "exec tool has no sandbox runner configured", IsError: true}
	}

	// agent 本轮自己写出的程序，执行前必须人工确认；非交互模式 fail closed。
	if t.state != nil {
		if hits := t.state.mentionsWritten(command); len(hits) > 0 {
			if t.state.isDeclinedExec(command) {
				return Result{
					Content: fmt.Sprintf("exec blocked: the user already declined running %q in this turn. Do NOT retry; tell the user what was created and let them decide.", command),
					IsError: true,
					Data:    map[string]any{"declined": true, "self_written": hits},
				}
			}
			if !approvalChannel(ctx) {
				return Result{
					Content: fmt.Sprintf("exec blocked: command %q runs a program the agent wrote this turn (%s), but no approver is configured. Non-interactive runs must not execute self-written programs.", command, strings.Join(hits, ", ")),
					IsError: true,
					Data:    map[string]any{"self_written": hits},
				}
			}
			assessment := policy.AssessExec(t.scope, command)
			decision := Authorize(ctx, policy.NewRequest(assessment, assessment.Risk.Summary,
				"written this turn: "+strings.Join(hits, ", "), "reversible: no (exec)"))
			if !decision.Allow {
				t.state.markDeclinedExec(command)
				return Result{
					Content: "exec canceled: the user declined to run this self-written program (" + decision.Reason + "). The program was NOT executed. Do NOT retry this turn; report what was created and let the user decide.",
					IsError: true,
					Data:    map[string]any{"declined": true, "self_written": hits, "decided_by": decision.DecidedBy},
				}
			}
		}
	}

	// 网络出站：和自写程序一样属于"需要人点头"的动作（CategoryNetwork / high）。
	// 默认 fail closed；需要长期放行时写 policy.json 的 allow 规则。
	if program := networkCommand(command); program != "" {
		assessment := policy.AssessNetwork(t.scope, command)
		decision := Authorize(ctx, policy.NewRequest(assessment, assessment.Risk.Summary,
			"program: "+program, "reversible: no (network)"))
		if !decision.Allow {
			return Result{
				Content: fmt.Sprintf("exec canceled: %q needs network access (%s), which requires human confirmation (%s). Nothing was executed. Do NOT retry; ask the user, or use an offline alternative.", command, program, decision.Reason),
				IsError: true,
				Data:    map[string]any{"declined": true, "network": program, "decided_by": decision.DecidedBy},
			}
		}
	}

	out, err := t.runner.Run(ctx, command)
	if err != nil {
		return Result{Content: err.Error(), IsError: true, Data: map[string]any{"command": command}}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "exit code: %d\n", out.ExitCode)
	if out.Stdout != "" {
		b.WriteString("--- stdout ---\n")
		b.WriteString(out.Stdout)
		b.WriteString("\n")
	}
	if out.Stderr != "" {
		b.WriteString("--- stderr ---\n")
		b.WriteString(out.Stderr)
		b.WriteString("\n")
	}
	return Result{
		Content:   b.String(),
		IsError:   out.ExitCode != 0,
		Truncated: out.Truncated,
		Data:      map[string]any{"command": command, "exit_code": out.ExitCode},
	}
}
