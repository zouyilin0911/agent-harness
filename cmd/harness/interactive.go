package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/zouyilin0911/ai_agent/internal/termio"
	"github.com/zouyilin0911/ai_agent/internal/tools"
)

const interactiveHelp = `commands:
  /help          show this help
  /exit, /quit   quit the session
anything else is sent to the agent as a task. conversation history is kept for the whole session.`

// turnFunc 执行一轮对话：输入一行文本，返回 agent 的输出（或错误）。
type turnFunc func(ctx context.Context, line string) (string, error)

// approvalFunc 向用户确认一次危险操作，返回是否允许。
type approvalFunc func(prompt string) bool

// confirmApproval 复用 REPL 的同一个 scanner 读确认，避免两个 reader 争抢 stdin。
func confirmApproval(scanner *bufio.Scanner, stdout io.Writer) approvalFunc {
	return func(prompt string) bool {
		fmt.Fprintf(stdout, "%s [y/N] ", termio.Warn(prompt))
		if !scanner.Scan() {
			// EOF 视为拒绝（危险操作不应在管道场景下默认放行）。
			fmt.Fprintln(stdout, "denied (no input)")
			return false
		}
		ans := strings.ToLower(strings.TrimSpace(scanner.Text()))
		ok := ans == "y" || ans == "yes"
		if !ok {
			fmt.Fprintln(stdout, termio.Error("denied"))
		}
		return ok
	}
}

// runInteractive 运行交互式对话循环。stdin 一行一行读，stdout 输出结果。
// 历史由调用方（engine 的 memory）维护，这里只负责读写循环。
func runInteractive(ctx context.Context, turn turnFunc, stdin io.Reader, stdout io.Writer, workDir, model string) error {
	fmt.Fprintf(stdout, "interactive agent (workdir=%s model=%s)\n", workDir, model)
	fmt.Fprintln(stdout, interactiveHelp)

	scanner := bufio.NewScanner(stdin)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		fmt.Fprint(stdout, termio.Success("> "))
		if !scanner.Scan() {
			if err := scanner.Err(); err != nil {
				return fmt.Errorf("read stdin: %w", err)
			}
			fmt.Fprintln(stdout, "bye")
			return nil
		}
		line := strings.TrimSpace(scanner.Text())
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

		// 危险操作（如 delete_file）走同一个 scanner 做人工确认；
		// 非交互 run 不调用本函数，因此没有 Approver，默认拒绝。
		turnCtx := tools.WithApprover(ctx, tools.Approver(confirmApproval(scanner, stdout)))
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
