package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTemp(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
	return path
}

func TestParseEnvFile(t *testing.T) {
	content := strings.Join([]string{
		"# a comment",
		"",
		"PATH=$PATH:/usr/local/go/bin",
		"export TOKEN_HUB_APIKEY=abc123",
		`export QUOTED="value with spaces"`,
		"export SINGLE='single quoted'",
		"if command -v pyenv 1>/dev/null 2>&1; then",
		"  eval \"$(pyenv init -)\"",
		"fi",
		"NOT_AN_ASSIGNMENT",
		"=broken",
	}, "\n")

	values, err := ParseEnvFile(writeTemp(t, "env", content))
	if err != nil {
		t.Fatalf("ParseEnvFile: %v", err)
	}
	if got := values["TOKEN_HUB_APIKEY"]; got != "abc123" {
		t.Fatalf("TOKEN_HUB_APIKEY = %q, want abc123", got)
	}
	if got := values["QUOTED"]; got != "value with spaces" {
		t.Fatalf("QUOTED = %q", got)
	}
	if got := values["SINGLE"]; got != "single quoted" {
		t.Fatalf("SINGLE = %q", got)
	}
	// shell 语法行不应被误解析成变量
	if _, ok := values["if"]; ok {
		t.Fatal("shell syntax must not be parsed as env")
	}
}

func TestParseEnvFileMissing(t *testing.T) {
	if _, err := ParseEnvFile(filepath.Join(t.TempDir(), "nope")); err == nil {
		t.Fatal("missing file should return error")
	}
}

func TestResolveAPIKeyPrecedence(t *testing.T) {
	envFile := writeTemp(t, "env", "export TOKEN_HUB_APIKEY=from-file\n")

	// 1) 文件兜底
	cfg := Default()
	cfg.LLM.APIKey = ""
	key, source := cfg.ResolveAPIKeyWithFiles(envFile)
	if key != "from-file" || !strings.HasPrefix(source, "envfile:") {
		t.Fatalf("file fallback: key=%q source=%q", key, source)
	}

	// 2) 真实环境变量优先于文件
	t.Setenv("TOKEN_HUB_APIKEY", "from-env")
	key, source = cfg.ResolveAPIKeyWithFiles(envFile)
	if key != "from-env" || source != "env" {
		t.Fatalf("env should win: key=%q source=%q", key, source)
	}

	// 3) 配置里的 api_key 优先于环境变量
	cfg.LLM.APIKey = "from-config"
	key, source = cfg.ResolveAPIKeyWithFiles(envFile)
	if key != "from-config" || source != "config" {
		t.Fatalf("config should win: key=%q source=%q", key, source)
	}

	// 4) 都没有
	empty := Default()
	empty.LLM.APIKeyEnv = "DEFINITELY_MISSING_KEY"
	key, source = empty.ResolveAPIKeyWithFiles(filepath.Join(t.TempDir(), "absent"))
	if key != "" || source != "none" {
		t.Fatalf("none: key=%q source=%q", key, source)
	}
}
