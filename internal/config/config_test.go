package config

import (
	"os"
	"path/filepath"
	"testing"
)

func writeConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}

func TestLoadMissingReturnsDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.json")
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := Default()
	if cfg.LLM.BaseURL != want.LLM.BaseURL || cfg.LLM.Model != want.LLM.Model {
		t.Fatalf("llm = %+v, want %+v", cfg.LLM, want.LLM)
	}
	if cfg.Harness != want.Harness {
		t.Fatalf("harness = %+v, want %+v", cfg.Harness, want.Harness)
	}
}

func TestLoadParseError(t *testing.T) {
	path := writeConfig(t, `{"llm":`)
	if _, err := Load(path); err == nil {
		t.Fatal("expected parse error")
	}
}

func TestLoadFileOverridesDefaults(t *testing.T) {
	path := writeConfig(t, `{"llm":{"base_url":"https://file.example/v1","model":"file-model"},"harness":{"max_steps":5,"skills_dir":"custom-skills"}}`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.LLM.BaseURL != "https://file.example/v1" || cfg.LLM.Model != "file-model" {
		t.Fatalf("llm = %+v", cfg.LLM)
	}
	if cfg.Harness.MaxSteps != 5 || cfg.Harness.SkillsDir != "custom-skills" {
		t.Fatalf("harness = %+v", cfg.Harness)
	}
	if cfg.Harness.MaxTokens != Default().Harness.MaxTokens {
		t.Fatalf("missing max_tokens should keep default, got %d", cfg.Harness.MaxTokens)
	}
}

func TestApplyEnvOverridesFile(t *testing.T) {
	path := writeConfig(t, `{"llm":{"base_url":"https://file.example/v1","model":"file-model","api_key":"file-key"}}`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	t.Setenv("LLM_BASE_URL", "https://env.example/v1")
	t.Setenv("LLM_MODEL", "env-model")
	t.Setenv("LLM_API_KEY", "env-key")

	got := ApplyEnv(*cfg)
	if got.LLM.BaseURL != "https://env.example/v1" || got.LLM.Model != "env-model" {
		t.Fatalf("llm = %+v", got.LLM)
	}
	key, source := got.ResolveAPIKey()
	if key != "env-key" || source != "env" {
		t.Fatalf("key = %q source = %q, want env-key/env", key, source)
	}
}

func TestResolveAPIKeyFromAPIKeyEnv(t *testing.T) {
	t.Setenv("LLM_API_KEY", "")
	t.Setenv("TEST_TOKEN", "token-from-env")
	cfg := Default()
	cfg.LLM.APIKey = ""
	cfg.LLM.APIKeyEnv = "TEST_TOKEN"
	key, source := cfg.ResolveAPIKey()
	if key != "token-from-env" || source != "env" {
		t.Fatalf("key = %q source = %q, want token-from-env/env", key, source)
	}
}

func TestMergeFlagOverridesEnv(t *testing.T) {
	t.Setenv("LLM_MODEL", "env-model")
	base := ApplyEnv(Default())
	merged := Merge(base, Config{
		LLM:     LLMConfig{Model: "flag-model"},
		Harness: HarnessConfig{MaxSteps: 3},
	})
	if merged.LLM.Model != "flag-model" {
		t.Fatalf("model = %q, want flag-model", merged.LLM.Model)
	}
	if merged.Harness.MaxSteps != 3 {
		t.Fatalf("max_steps = %d, want 3", merged.Harness.MaxSteps)
	}
	if merged.LLM.BaseURL != base.LLM.BaseURL {
		t.Fatalf("base_url should remain unchanged")
	}
}

func TestLoadPrefersLocalConfig(t *testing.T) {
	dir := t.TempDir()
	oldDir, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd: %v", err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatalf("Chdir: %v", err)
	}
	defer os.Chdir(oldDir)

	if err := os.WriteFile("config.json", []byte(`{"llm":{"model":"base-model"}}`), 0o644); err != nil {
		t.Fatalf("write config.json: %v", err)
	}
	if err := os.WriteFile("config.local.json", []byte(`{"llm":{"model":"local-model"}}`), 0o644); err != nil {
		t.Fatalf("write config.local.json: %v", err)
	}
	cfg, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.LLM.Model != "local-model" {
		t.Fatalf("model = %q, want local-model", cfg.LLM.Model)
	}
}

func TestResolveAPIKeySourceConfig(t *testing.T) {
	t.Setenv("LLM_API_KEY", "")
	path := writeConfig(t, `{"llm":{"api_key":"file-key"}}`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	key, source := cfg.ResolveAPIKey()
	if key != "file-key" || source != "config" {
		t.Fatalf("key = %q source = %q, want file-key/config", key, source)
	}
}

func TestTelemetryDefaultsEnvAndMerge(t *testing.T) {
	base := Default()
	if base.Telemetry.Enabled || base.Telemetry.Endpoint != DefaultLangfuseEndpoint {
		t.Fatalf("telemetry defaults = %+v", base.Telemetry)
	}
	t.Setenv("LANGFUSE_ENABLED", "1")
	t.Setenv("LANGFUSE_SECRET_KEY", "sk-lf-test")
	t.Setenv("LANGFUSE_ENDPOINT", "http://127.0.0.1:9999/v1/traces")
	cfg := ApplyEnv(base)
	if !cfg.Telemetry.Enabled || cfg.Telemetry.SecretKey != "sk-lf-test" ||
		cfg.Telemetry.Endpoint != "http://127.0.0.1:9999/v1/traces" {
		t.Fatalf("env override = %+v", cfg.Telemetry)
	}
	merged := Merge(Default(), Config{Telemetry: TelemetryConfig{Enabled: true, PublicKey: "pk-lf-x"}})
	if !merged.Telemetry.Enabled || merged.Telemetry.PublicKey != "pk-lf-x" {
		t.Fatalf("merge = %+v", merged.Telemetry)
	}
}
