// Package termio 提供极简的 ANSI 着色与 TTY 检测，零第三方依赖。
//
// 设计：
//   - 只在 stdout/stderr 是终端且未设置 NO_COLOR 时输出颜色；
//   - 每个着色函数都是纯字符串变换，调用方决定写到哪里；
//   - 文件日志（app.log / calls.jsonl）不经过本包，永远无 ANSI 转义。
package termio

import (
	"fmt"
	"os"
	"strings"
)

const (
	escReset  = "\x1b[0m"
	escDim    = "\x1b[2m"
	escRed    = "\x1b[31m"
	escGreen  = "\x1b[32m"
	escYellow = "\x1b[33m"
	escBlue   = "\x1b[34m"
	escCyan   = "\x1b[36m"
	escGray   = "\x1b[90m"
	escBold   = "\x1b[1m"
)

// Enabled 全局开关：TTY 且未设置 NO_COLOR 时为 true。
// 用 -color=always/never 可通过 SetEnabled 覆盖。
var enabled = detectTerminal()

var forced *bool

func detectTerminal() bool {
	if os.Getenv("NO_COLOR") != "" {
		return false
	}
	if forceColorEnv() {
		enableVT(os.Stdout)
		enableVT(os.Stderr)
		return true
	}
	if isTerminalFile(os.Stdout) || isTerminalFile(os.Stderr) {
		enableVT(os.Stdout)
		enableVT(os.Stderr)
		return true
	}
	// 不是真实 TTY：wsl.exe、Git Bash 的 mintty、IDE 终端都可能把输出包成管道。
	// 此时 TERM 仍能说明调用方在终端里，按终端处理；确实要写文件时用 -color=never。
	term := strings.ToLower(strings.TrimSpace(os.Getenv("TERM")))
	return term != "" && term != "dumb"
}

func forceColorEnv() bool {
	for _, key := range []string{"FORCE_COLOR", "CLICOLOR_FORCE"} {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" && v != "0" {
			return true
		}
	}
	return false
}

func msysTerminal() bool {
	if os.Getenv("MSYSTEM") == "" {
		return false
	}
	term := os.Getenv("TERM")
	return term != "" && term != "dumb"
}

// SetEnabled 覆盖自动检测结果，用于 -color=always / -color=never。
func SetEnabled(v bool) {
	forced = &v
	if v {
		enableVT(os.Stdout)
		enableVT(os.Stderr)
	}
}

// DebugInfo 返回颜色检测的现场信息，启动时写一行日志，便于排查"为什么没颜色"。
func DebugInfo() string {
	return fmt.Sprintf("enabled=%t stdout_tty=%t stderr_tty=%t TERM=%q MSYSTEM=%q NO_COLOR=%t FORCE_COLOR=%q",
		ColorEnabled(), isTerminalFile(os.Stdout), isTerminalFile(os.Stderr),
		os.Getenv("TERM"), os.Getenv("MSYSTEM"), os.Getenv("NO_COLOR") != "",
		os.Getenv("FORCE_COLOR"))
}

// ColorEnabled 返回当前是否应输出颜色。
func ColorEnabled() bool {
	if forced != nil {
		return *forced
	}
	return enabled
}

func paint(s, code string) string {
	if !ColorEnabled() || s == "" {
		return s
	}
	return code + s + escReset
}

// Tool 工具调用/结果：青色。
func Tool(s string) string { return paint(s, escCyan) }

// LLM 模型请求/响应：蓝色。
func LLM(s string) string { return paint(s, escBlue) }

// Error 错误：红色。
func Error(s string) string { return paint(s, escRed) }

// Reasoning 思考内容：灰色。
func Reasoning(s string) string { return paint(s, escGray) }

// Dim 次要信息（上下文用量等）：暗色。
func Dim(s string) string { return paint(s, escDim) }

// Success 成功信息：绿色。
func Success(s string) string { return paint(s, escGreen) }

// Warn 警告：黄色。
func Warn(s string) string { return paint(s, escYellow) }

// Bold 加粗。
func Bold(s string) string { return paint(s, escBold) }

// Strip 去掉 ANSI 转义，便于测试与文本比对。
func Strip(s string) string {
	for _, code := range []string{escReset, escDim, escRed, escGreen, escYellow, escBlue, escCyan, escGray, escBold} {
		s = strings.ReplaceAll(s, code, "")
	}
	return s
}
