package capability

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/zouyilin0911/agent-harness/internal/tools"
)

type fakeTool struct{ name string }

func (f fakeTool) Name() string                { return f.name }
func (f fakeTool) Description() string         { return "fake" }
func (f fakeTool) Parameters() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (f fakeTool) Execute(context.Context, map[string]any) tools.Result {
	return tools.Result{Content: "ok"}
}

type fakeProvider struct {
	name    string
	tools   []tools.Tool
	section string
	closed  *[]string
}

func (f *fakeProvider) Name() string          { return f.name }
func (f *fakeProvider) Tools() []tools.Tool   { return f.tools }
func (f *fakeProvider) PromptSection() string { return f.section }
func (f *fakeProvider) Close() error {
	if f.closed != nil {
		*f.closed = append(*f.closed, f.name)
	}
	return nil
}

func TestRegisterSkipsDuplicateNames(t *testing.T) {
	registry := tools.NewRegistry()
	providers := []Provider{
		&fakeProvider{name: "a", tools: []tools.Tool{fakeTool{name: "shared"}, fakeTool{name: "only_a"}}},
		&fakeProvider{name: "b", tools: []tools.Tool{fakeTool{name: "shared"}, fakeTool{name: "only_b"}}},
	}
	registered := Register(context.Background(), registry, providers)
	if registered != 3 {
		t.Fatalf("registered = %d, want 3 (duplicate skipped)", registered)
	}
	for _, name := range []string{"only_a", "only_b", "shared"} {
		if _, ok := registry.Get(name); !ok {
			t.Fatalf("tool %q not registered", name)
		}
	}
}

func TestPromptSectionsSkipsEmpty(t *testing.T) {
	sections := PromptSections([]Provider{
		&fakeProvider{name: "a", section: "## a"},
		&fakeProvider{name: "b"},
		&fakeProvider{name: "c", section: "## c"},
	})
	if len(sections) != 2 || sections[0] != "## a" || sections[1] != "## c" {
		t.Fatalf("sections = %v", sections)
	}
}

func TestCloseAllIsReverseOrder(t *testing.T) {
	var closed []string
	providers := []Provider{
		&fakeProvider{name: "first", closed: &closed},
		&fakeProvider{name: "second", closed: &closed},
	}
	CloseAll(context.Background(), providers)
	if len(closed) != 2 || closed[0] != "second" || closed[1] != "first" {
		t.Fatalf("close order = %v, want reverse", closed)
	}
}
