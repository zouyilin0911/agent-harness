package termio

import (
	"io"
	"strings"
	"sync"
)

// ColorWriter 包装 stderr，按 zlog 的级别标记给整行着色；
// 文件 writer 不经过它，所以 app.log 永远是干净的纯文本。
//
// zlog 行形如：
//   2026/11/23 22:18:13.722081 logx.go:207: run_id=x [Info] message
// 标记 [Info]/[Warn]/[Error]/[Debug] 出现在正文前的任意位置。
type ColorWriter struct {
	mu     sync.Mutex
	out    io.Writer
	enable func() bool
}

// NewColorWriter 创建着色 writer。enable 返回是否着色（nil 时用全局 ColorEnabled）。
func NewColorWriter(out io.Writer, enable func() bool) *ColorWriter {
	if enable == nil {
		enable = ColorEnabled
	}
	return &ColorWriter{out: out, enable: enable}
}

// Write 实现 io.Writer：按行着色后转发给底层 writer。
func (w *ColorWriter) Write(p []byte) (int, error) {
	if !w.enable() {
		return w.out.Write(p)
	}
	colored := colorizeLines(string(p))
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, err := io.WriteString(w.out, colored); err != nil {
		return 0, err
	}
	return len(p), nil
}

func colorizeLines(s string) string {
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		lines[i] = colorizeLine(line)
	}
	return strings.Join(lines, "\n")
}

func colorizeLine(line string) string {
	// 只给标记本身着色，保持时间戳/字段前缀原样可读。
	switch {
	case strings.Contains(line, "[Error]"):
		return strings.Replace(line, "[Error]", paint("[Error]", escRed+escBold), 1) + escReset
	case strings.Contains(line, "[Warn]"):
		return strings.Replace(line, "[Warn]", paint("[Warn]", escYellow+escBold), 1) + escReset
	case strings.Contains(line, "[Debug]"):
		return strings.Replace(line, "[Debug]", paint("[Debug]", escGray), 1) + escReset
	case strings.Contains(line, "[Info]"):
		return strings.Replace(line, "[Info]", paint("[Info]", escBlue), 1) + escReset
	}
	return line
}
