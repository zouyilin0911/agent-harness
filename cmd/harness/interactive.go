package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strings"
)

const interactiveHelp = `commands:
  /help          show this help
  /exit, /quit   quit the session
anything else is sent to the agent as a task. conversation history is kept for the whole session.`

// turnFunc 执行一轮对话：输入一行文本，返回 agent 的输出（或错误）。
type turnFunc func(ctx context.Context, line string) (string, error)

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
		fmt.Fprint(stdout, "> ")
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

		out, err := turn(ctx, line)
		if err != nil {
			fmt.Fprintf(stdout, "error: %v\n", err)
			continue
		}
		if strings.TrimSpace(out) == "" {
			out = "(no output)"
		}
		fmt.Fprintln(stdout, out)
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
