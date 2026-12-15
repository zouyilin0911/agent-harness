package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/zouyilin0911/agent-harness/internal/policy"
	"github.com/zouyilin0911/agent-harness/internal/termio"
)

const interactiveHelp = `commands:
  /help          show this help
  /exit, /quit   quit the session
anything else is sent to the agent as a task. conversation history is kept for the whole session.

confirmation prompts: y = this once · s = this session · a = always (stored in approvals.json) · anything else denies`

// turnFunc 执行一轮对话：输入一行文本，返回 agent 的输出（或错误）。
type turnFunc func(ctx context.Context, line string) (string, error)

// authorizationFunc 向用户确认一次有副作用的动作，返回授权决策。
type authorizationFunc func(req policy.Request) policy.Decision

// confirmAuthorization 复用 REPL 的同一个 scanner 读确认，避免两个 reader 争抢 stdin。
// 支持四档回答：y 只放行这一次，s 本次会话放行，a 持久放行（写入 approvals.json），其它一律拒绝。
func confirmAuthorization(scanner *bufio.Scanner, stdout io.Writer) authorizationFunc {
	return func(req policy.Request) policy.Decision {
		fmt.Fprint(stdout, termio.Warn(req.PromptText()))
		for _, detail := range req.Details {
			fmt.Fprintf(stdout, "\n  %s", termio.Dim(detail))
		}
		fmt.Fprint(stdout, " [y/N/s=session/a=always] ")
		if !scanner.Scan() {
			// EOF 视为拒绝（危险操作不应在管道场景下默认放行）。
			fmt.Fprintln(stdout, "denied (no input)")
			return policy.Decision{Allow: false, Reason: "no input", DecidedBy: "human"}
		}
		switch strings.ToLower(strings.TrimSpace(scanner.Text())) {
		case "y", "yes":
			return policy.Decision{Allow: true, Grant: policy.GrantOnce, DecidedBy: "human"}
		case "s", "session":
			return policy.Decision{Allow: true, Grant: policy.GrantSession, DecidedBy: "human", Reason: "granted for this session"}
		case "a", "always":
			return policy.Decision{Allow: true, Grant: policy.GrantAlways, DecidedBy: "human", Reason: "granted persistently"}
		default:
			fmt.Fprintln(stdout, termio.Error("denied"))
			return policy.Decision{Allow: false, Reason: "declined by user", DecidedBy: "human"}
		}
	}
}

// scanLine 读一行输入；ctx 取消时立即返回，避免 REPL 卡在 Scan() 上。
// 残留的读 goroutine 会在进程退出时一起结束（每次只在等待输入时才会启动一个）。
func scanLine(ctx context.Context, scanner *bufio.Scanner) (line string, ok bool, err error) {
	type result struct {
		line string
		ok   bool
		err  error
	}
	done := make(chan result, 1)
	go func() {
		ok := scanner.Scan()
		done <- result{line: scanner.Text(), ok: ok, err: scanner.Err()}
	}()
	select {
	case <-ctx.Done():
		return "", false, nil
	case res := <-done:
		return res.line, res.ok, res.err
	}
}

// runInteractive 运行交互式对话循环。stdin 一行一行读，stdout 输出结果。
// 历史由调用方（engine 的 memory）维护，这里只负责读写循环。
// auth 提供授权链（策略 / 已授权 / 自动 / 人工）；nil 时只保留人工确认。
func runInteractive(ctx context.Context, turn turnFunc, stdin io.Reader, stdout io.Writer, workDir, model string, auth *policy.Engine) error {
	if auth == nil {
		auth = &policy.Engine{}
	}

	fmt.Fprintf(stdout, "interactive agent (workdir=%s model=%s)\n", workDir, model)
	fmt.Fprintln(stdout, interactiveHelp)

	scanner := bufio.NewScanner(stdin)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	ask := confirmAuthorization(scanner, stdout)
	for {
		if ctx.Err() != nil {
			fmt.Fprintln(stdout, "bye")
			return nil
		}
		fmt.Fprint(stdout, termio.Success("> "))
		// 读 stdin 放在 goroutine 里，这样空闲时按 Ctrl+C 能立刻退出，
		// 而不是一直卡在 Scan() 上等下一个回车。
		line, ok, err := scanLine(ctx, scanner)
		if err != nil {
			return fmt.Errorf("read stdin: %w", err)
		}
		if !ok {
			if ctx.Err() != nil {
				fmt.Fprintln(stdout, "bye")
				return nil
			}
			fmt.Fprintln(stdout, "bye")
			return nil
		}
		line = strings.TrimSpace(line)
		switch line {
		case "":
			continue
		case "/exit", "/quit":
			if confirmExit(scanner, stdout) {
				fmt.Fprintln(stdout, "bye")
				return nil
			}
			continue
		case "/help":
			fmt.Fprintln(stdout, interactiveHelp)
			continue
		}

		// 危险操作（如 delete）走同一个 scanner 做人工确认；
		// 授权链在引擎里（策略 / 已授权 / 自动），这里只提供"问人"这一环。
		turnCtx := policy.WithAuthorizer(ctx, auth.WithAsk(ask))
		out, err := turn(turnCtx, line)
		if err != nil {
			fmt.Fprintf(stdout, "error: %v\n", termio.Error(err.Error()))
			continue
		}
		if strings.TrimSpace(out) == "" {
			out = "(no output)"
		}
		// 上下文用量那一行用暗色，输出正文保持普通色。
		lines := strings.Split(out, "\n")
		for i, ln := range lines {
			if strings.HasPrefix(ln, "[context ") {
				lines[i] = termio.Dim(ln)
			}
		}
		fmt.Fprintln(stdout, strings.Join(lines, "\n"))
	}
}

// confirmExit 询问是否退出会话；输入 y/yes 确认，其它输入（或 EOF）继续。
// EOF 视为确认，避免管道/重定向场景下卡死。
func confirmExit(scanner *bufio.Scanner, stdout io.Writer) bool {
	fmt.Fprint(stdout, "exit session? [y/N] ")
	if !scanner.Scan() {
		return true
	}
	ans := strings.ToLower(strings.TrimSpace(scanner.Text()))
	return ans == "y" || ans == "yes"
}
