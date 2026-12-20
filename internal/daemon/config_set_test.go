package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zouyilin0911/agent-harness/internal/insight"
	"github.com/zouyilin0911/agent-harness/internal/protocol"
)

func testConfigView() *insight.ConfigView {
	return &insight.ConfigView{
		DefaultModel:     "m1",
		DefaultReasoning: "medium",
		PermissionMode:   "default",
		Temperature:      0.2,
		WebSearch:        "deepseek",
		MaxSteps:         16,
		SandboxBackend:   "local",
		SandboxAvailable: []string{"local"},
		Models: []insight.ModelView{
			{ID: "m1", Label: "Model 1", Reasoning: []string{"low", "medium", "high"}, DefaultReasoning: "medium"},
			{ID: "m2", Label: "Model 2", Reasoning: []string{"low", "medium", "high"}, DefaultReasoning: "medium"},
		},
		Credentials: insight.Credentials{Configured: false, KeySource: "none"},
	}
}

func TestConfigSetUpdateAndPersist(t *testing.T) {
	dir := t.TempDir()
	view := testConfigView()
	store := newConfigStore(dir, view)

	temp := 0.7
	steps := 24
	patch := configPatch{Temperature: &temp, MaxSteps: &steps}
	got, err := store.update(patch)
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if got.Temperature != 0.7 || got.MaxSteps != 24 {
		t.Fatalf("view not updated: temp=%v steps=%d", got.Temperature, got.MaxSteps)
	}

	// 落盘文件应为 0600，且不含任何凭据字段。
	p := filepath.Join(dir, "config.local.json")
	info, err := os.Stat(p)
	if err != nil {
		t.Fatalf("stat patch file: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("patch file mode = %o, want 600", info.Mode().Perm())
	}
	data, _ := os.ReadFile(p)
	if strings.Contains(string(data), "api_key") || strings.Contains(string(data), "base_url") {
		t.Fatalf("patch file leaked credential fields: %s", data)
	}

	// 模拟重启：新 store 从磁盘 load，值应恢复。
	view2 := testConfigView()
	store2 := newConfigStore(dir, view2)
	if err := store2.load(); err != nil {
		t.Fatalf("load: %v", err)
	}
	if view2.Temperature != 0.7 || view2.MaxSteps != 24 {
		t.Fatalf("after restart: temp=%v steps=%d", view2.Temperature, view2.MaxSteps)
	}
}

func TestConfigSetRejectsInvalidPatch(t *testing.T) {
	view := testConfigView()
	store := newConfigStore(t.TempDir(), view)

	badPatches := []struct {
		name  string
		patch configPatch
	}{
		{"temperature too high", configPatch{Temperature: float64Ptr(3)}},
		{"negative max_steps", configPatch{MaxSteps: intPtr(-1)}},
		{"unknown permission_mode", configPatch{PermissionMode: stringPtr("god")}},
		{"unknown sandbox_backend", configPatch{SandboxBackend: stringPtr("microvm")}},
		{"unknown default_model", configPatch{DefaultModel: stringPtr("m99")}},
		{"empty models", configPatch{Models: &[]insight.ModelView{}}},
		{"duplicate model id", configPatch{Models: &[]insight.ModelView{
			{ID: "m1", Reasoning: []string{"low"}},
			{ID: "m1", Reasoning: []string{"low"}},
		}}},
		{"model empty reasoning", configPatch{Models: &[]insight.ModelView{
			{ID: "m1", Reasoning: []string{}},
		}}},
		{"default_model not in models", configPatch{
			DefaultModel: stringPtr("m3"),
			Models:       &[]insight.ModelView{{ID: "m1", Reasoning: []string{"medium"}}},
		}},
	}
	for _, tc := range badPatches {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := store.update(tc.patch); err == nil {
				t.Fatalf("expected rejection, got nil error")
			}
		})
	}
	// 所有拒绝后，视图应未被修改（无部分写入）。
	if view.Temperature != 0.2 || view.MaxSteps != 16 {
		t.Fatalf("view mutated by rejected patches: temp=%v steps=%d", view.Temperature, view.MaxSteps)
	}
}

func TestConfigSetWhitelistDropsCredentialFields(t *testing.T) {
	// 前端/恶意客户端塞入 api_key / base_url / data_dir：json.Unmarshal 到白名单 struct 会忽略它们。
	dir := t.TempDir()
	view := testConfigView()
	store := newConfigStore(dir, view)

	raw := `{"temperature":0.5,"api_key":"sk-leak","base_url":"http://evil","data_dir":"/tmp/evil"}`
	var patch configPatch
	if err := json.Unmarshal([]byte(raw), &patch); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if _, err := store.update(patch); err != nil {
		t.Fatalf("update: %v", err)
	}
	if view.Temperature != 0.5 {
		t.Fatalf("temperature not applied: %v", view.Temperature)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "config.local.json"))
	if strings.Contains(string(data), "sk-leak") || strings.Contains(string(data), "evil") {
		t.Fatalf("credential/path leaked into patch file: %s", data)
	}
}

func TestConfigSetDispatch(t *testing.T) {
	view := testConfigView()
	s := NewServer(Config{DataDir: t.TempDir(), ConfigView: view}, protocol.CapabilitySet{}, nil)
	s.configStore = newConfigStore(s.cfg.DataDir, view)

	// 先握手，否则非 initialize 方法被拒绝。
	initFrame := protocol.Frame{Kind: protocol.KindRequest, Request: &protocol.Request{
		ID: protocol.NewID(0), Method: protocol.MethodInitialize,
		Params: json.RawMessage(`{"protocol_version":1}`),
	}}
	if r := s.dispatch("", initFrame); r != nil && r.Error != nil {
		t.Fatalf("initialize error: %+v", r.Error)
	}

	params, _ := json.Marshal(map[string]any{"temperature": 0.9})
	reqFrame := protocol.Frame{Kind: protocol.KindRequest, Request: &protocol.Request{
		ID: protocol.NewID(1), Method: protocol.MethodConfigSet, Params: params,
	}}
	resp := s.dispatch("", reqFrame)
	if resp == nil || resp.Error != nil {
		t.Fatalf("config.set error: %+v", resp)
	}

	// config.get 应返回更新后的值。
	getFrame := protocol.Frame{Kind: protocol.KindRequest, Request: &protocol.Request{
		ID: protocol.NewID(2), Method: protocol.MethodConfigGet,
	}}
	resp2 := s.dispatch("", getFrame)
	if resp2 == nil || resp2.Error != nil {
		t.Fatalf("config.get error: %+v", resp2)
	}
	var got insight.ConfigView
	b, _ := json.Marshal(resp2.Result)
	_ = json.Unmarshal(b, &got)
	if got.Temperature != 0.9 {
		t.Fatalf("config.get temperature = %v, want 0.9", got.Temperature)
	}
}

// --- helpers ---
func float64Ptr(v float64) *float64 { return &v }
func intPtr(v int) *int             { return &v }
func stringPtr(v string) *string    { return &v }
