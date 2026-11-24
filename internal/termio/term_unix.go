//go:build !windows

package termio

import "os"

// isTerminalFile 在 Unix 上用字符设备判断；pty 会命中 ModeCharDevice。
func isTerminalFile(f *os.File) bool {
	if f == nil {
		return false
	}
	info, err := f.Stat()
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeCharDevice != 0
}

// enableVT 在 Unix 上无需额外操作。
func enableVT(*os.File) {}
