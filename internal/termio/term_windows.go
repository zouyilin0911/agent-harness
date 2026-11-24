//go:build windows

package termio

import (
	"os"
	"syscall"
)

// ENABLE_VIRTUAL_TERMINAL_PROCESSING：让 conhost 解释 ANSI 转义。
const enableVirtualTerminalProcessing = 0x0004

var (
	kernel32           = syscall.NewLazyDLL("kernel32.dll")
	procSetConsoleMode = kernel32.NewProc("SetConsoleMode")
)

func setConsoleMode(h syscall.Handle, mode uint32) error {
	r1, _, err := procSetConsoleMode.Call(uintptr(h), uintptr(mode))
	if r1 == 0 {
		return err
	}
	return nil
}

// isTerminalFile 用 GetConsoleMode 判断是否真实控制台。
// Windows 上 os.File.Stat().Mode() 对某些 pty 模拟器不可靠，这里直接问控制台。
func isTerminalFile(f *os.File) bool {
	if f == nil {
		return false
	}
	var mode uint32
	return syscall.GetConsoleMode(syscall.Handle(f.Fd()), &mode) == nil
}

// enableVT 打开 VT 处理；Windows Terminal 默认已开，旧版 conhost 需要显式设置。
func enableVT(f *os.File) {
	if f == nil {
		return
	}
	h := syscall.Handle(f.Fd())
	var mode uint32
	if err := syscall.GetConsoleMode(h, &mode); err != nil {
		return
	}
	if mode&enableVirtualTerminalProcessing == 0 {
		_ = setConsoleMode(h, mode|enableVirtualTerminalProcessing)
	}
}
