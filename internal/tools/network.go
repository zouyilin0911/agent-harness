package tools

// 网络出站识别。
//
// 沙箱白名单默认只有 go / git / echo / pwd / gofmt，所以现实中会联网的入口是
// `git clone|fetch|pull|push` 与 `go get|install|mod download`；如果用户放宽了
// AllowedCommands（比如加 curl），这份名单同样覆盖常见的下载工具。

import (
	"path/filepath"
	"strings"
)

// networkPrograms 是"整条命令都在联网"的可执行文件。
var networkPrograms = map[string]bool{
	"curl": true, "wget": true, "httpie": true, "http": true,
	"nc": true, "ncat": true, "netcat": true,
	"ssh": true, "scp": true, "sftp": true, "rsync": true,
	"telnet": true, "ftp": true, "lftp": true,
	"ping": true, "dig": true, "nslookup": true, "host": true,
}

// networkSubcommands 是"只有某些子命令才联网"的程序。
var networkSubcommands = map[string]map[string]bool{
	"git":     {"clone": true, "fetch": true, "pull": true, "push": true, "ls-remote": true, "submodule": true},
	"go":      {"get": true, "install": true},
	"npm":     {"install": true, "i": true, "add": true, "publish": true, "update": true},
	"pnpm":    {"install": true, "i": true, "add": true, "publish": true, "update": true},
	"yarn":    {"install": true, "add": true, "publish": true, "upgrade": true},
	"pip":     {"install": true, "download": true},
	"pip3":    {"install": true, "download": true},
	"docker":  {"pull": true, "push": true, "login": true, "build": true},
	"apt":     {"install": true, "update": true, "upgrade": true},
	"apt-get": {"install": true, "update": true, "upgrade": true},
	"brew":    {"install": true, "update": true, "upgrade": true},
}

// networkCommand 判断命令是否会发起网络出站，返回命中的程序（含子命令），不涉及则返回空。
func networkCommand(command string) string {
	fields := strings.Fields(command)
	if len(fields) == 0 {
		return ""
	}
	program := filepath.Base(fields[0])
	if networkPrograms[program] {
		return program
	}
	subcommands, ok := networkSubcommands[program]
	if !ok {
		return ""
	}
	if len(fields) < 2 {
		return ""
	}
	// `go mod download` 的网络动作在第二个参数上。
	if program == "go" && fields[1] == "mod" && len(fields) > 2 && fields[2] == "download" {
		return "go mod download"
	}
	if subcommands[fields[1]] {
		return program + " " + fields[1]
	}
	return ""
}
