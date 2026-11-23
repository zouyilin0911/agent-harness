// Package termio 提供极简的 ANSI 着色与 TTY 检测，零第三方依赖。
//
// 设计：
//   - 只在 stdout/stderr 是终端且未设置 NO_COLOR 时输出颜色；
//   - 每个着色函数都是纯字符串变换，调用方决定写到哪里；
//   - 文件日志（app.log / calls.jsonl）不经过本包，永远无 ANSI 转义。
package termio

import (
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
	for _, f := range []*os.File{os.Stdout, os.Stderr} {
		if f == nil {
			continue
		}
		info, err := f.Stat()
		if err != nil {
			continue
		}
		if info.Mode()&os.ModeCharDevice != 0 {
			return true
		}
	}
	return false
}

// SetEnabled 覆盖自动检测结果，用于 -color=always / -color=never。
func SetEnabled(v bool) {
	forced = &v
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
