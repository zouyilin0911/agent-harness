package skills

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestProviderLoadsSkillsAndReadTool(t *testing.T) {
	dir := newSkillSource(t, "greeter", "validated", "print('hi')")
	root := filepath.Dir(dir)

	provider, err := NewProvider(context.Background(), []Root{{Dir: root, Label: "test"}}, t.TempDir(), nil)
	if err != nil {
		t.Fatalf("NewProvider: %v", err)
	}
	if got := len(provider.Learned()); got != 1 {
		t.Fatalf("learned = %d, want 1", got)
	}
	names := make([]string, 0, len(provider.Tools()))
	for _, tool := range provider.Tools() {
		names = append(names, tool.Name())
	}
	joined := strings.Join(names, ",")
	if !strings.Contains(joined, "greeter") || !strings.Contains(joined, "read_skill") {
		t.Fatalf("tools = %v, want skill + read_skill", names)
	}
	if section := provider.PromptSection(); !strings.Contains(section, "greeter") {
		t.Fatalf("prompt section = %q", section)
	}
	if err := provider.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestProviderWithoutSkills(t *testing.T) {
	provider, err := NewProvider(context.Background(), []Root{{Dir: t.TempDir(), Label: "empty"}}, t.TempDir(), nil)
	if err != nil {
		t.Fatalf("NewProvider: %v", err)
	}
	if len(provider.Tools()) != 0 {
		t.Fatalf("tools = %v, want none", provider.Tools())
	}
	if provider.PromptSection() != "" {
		t.Fatalf("prompt section = %q, want empty", provider.PromptSection())
	}
}
