package main

import (
	"os"
	"path/filepath"
	"testing"
)

func writeHarnessConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

// 只给 -context-limit 时，压缩水位按 80% 跟随窗口。
func TestLoadConfigDerivesCompactAtFromWindow(t *testing.T) {
	path := writeHarnessConfig(t, `{"harness":{"context_limit":120000,"compact_at_tokens":96000}}`)

	cfg, err := loadConfig(options{configPath: path, contextLimit: 800000},
		map[string]bool{"context-limit": true})
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if cfg.Harness.ContextLimit != 800000 {
		t.Fatalf("context_limit = %d", cfg.Harness.ContextLimit)
	}
	if cfg.Harness.CompactAtTokens != 640000 {
		t.Fatalf("compact_at_tokens = %d, want 640000 (80%%)", cfg.Harness.CompactAtTokens)
	}
}

// 显式给了 -compact-tokens 就以它为准，不再按比例推导。
func TestLoadConfigKeepsExplicitCompactAt(t *testing.T) {
	path := writeHarnessConfig(t, `{"harness":{"context_limit":120000,"compact_at_tokens":96000}}`)

	cfg, err := loadConfig(options{configPath: path, contextLimit: 800000, compactTokens: 500000},
		map[string]bool{"context-limit": true, "compact-tokens": true})
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if cfg.Harness.CompactAtTokens != 500000 {
		t.Fatalf("compact_at_tokens = %d, want 500000", cfg.Harness.CompactAtTokens)
	}
}

// 两个 flag 都不给时，配置里的值原样保留。
func TestLoadConfigKeepsConfigValues(t *testing.T) {
	path := writeHarnessConfig(t, `{"harness":{"context_limit":120000,"compact_at_tokens":96000}}`)

	cfg, err := loadConfig(options{configPath: path}, map[string]bool{})
	if err != nil {
		t.Fatalf("loadConfig: %v", err)
	}
	if cfg.Harness.ContextLimit != 120000 || cfg.Harness.CompactAtTokens != 96000 {
		t.Fatalf("cfg = %d/%d, want 120000/96000", cfg.Harness.ContextLimit, cfg.Harness.CompactAtTokens)
	}
}
