package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/zouyilin0911/agent-harness/internal/engine"
	"github.com/zouyilin0911/agent-harness/internal/protocol"
)

func TestM5WorkspaceAddPinList(t *testing.T) {
	workDir := t.TempDir()
	sub := filepath.Join(workDir, "subdir")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	s := NewServer(Config{WorkDir: workDir}, protocol.CapabilitySet{}, nil)
	initServer(t, s)

	// 初始只有默认工作区。
	listFrame := protocol.Frame{Kind: protocol.KindRequest, Request: &protocol.Request{
		ID: protocol.NewID(1), Method: protocol.MethodWorkspaceList,
	}}
	resp := s.dispatch("", listFrame)
	var initial []engine.Workspace
	b, _ := json.Marshal(resp.Result)
	_ = json.Unmarshal(b, &initial)
	if len(initial) != 1 || initial[0].ID != "ws_main" {
		t.Fatalf("initial workspaces = %+v", initial)
	}

	// add subdir
	addParams, _ := json.Marshal(map[string]any{"path": sub, "label": "Sub", "writable": true})
	addFrame := protocol.Frame{Kind: protocol.KindRequest, Request: &protocol.Request{
		ID: protocol.NewID(2), Method: "workspace.add", Params: addParams,
	}}
	resp = s.dispatch("", addFrame)
	if resp == nil || resp.Error != nil {
		t.Fatalf("workspace.add: %+v", resp)
	}
	b, _ = json.Marshal(resp.Result)
	var added engine.Workspace
	_ = json.Unmarshal(b, &added)
	if added.ID == "" || added.Label != "Sub" || !added.Writable {
		t.Fatalf("added workspace = %+v", added)
	}

	// 重复 add 同路径应幂等（返回同一 id，不新增）。
	resp = s.dispatch("", addFrame)
	b, _ = json.Marshal(resp.Result)
	var again engine.Workspace
	_ = json.Unmarshal(b, &again)
	if again.ID != added.ID {
		t.Fatalf("duplicate add id = %s, want %s", again.ID, added.ID)
	}

	// pin 刚加的工作区。
	pinParams, _ := json.Marshal(map[string]any{"id": added.ID, "pinned": true})
	pinFrame := protocol.Frame{Kind: protocol.KindRequest, Request: &protocol.Request{
		ID: protocol.NewID(3), Method: "workspace.pin", Params: pinParams,
	}}
	resp = s.dispatch("", pinFrame)
	if resp == nil || resp.Error != nil {
		t.Fatalf("workspace.pin: %+v", resp)
	}

	// list 应看到 2 个，且新增的 pinned=true。
	resp = s.dispatch("", listFrame)
	b, _ = json.Marshal(resp.Result)
	var final []engine.Workspace
	_ = json.Unmarshal(b, &final)
	if len(final) != 2 {
		t.Fatalf("final workspaces = %d, want 2: %+v", len(final), final)
	}
	pinnedFound := false
	for _, ws := range final {
		if ws.ID == added.ID && ws.Pinned {
			pinnedFound = true
		}
	}
	if !pinnedFound {
		t.Fatalf("pinned workspace not found: %+v", final)
	}
}

func TestM5WorkspaceAddRejectsOutside(t *testing.T) {
	workDir := t.TempDir()
	s := NewServer(Config{WorkDir: workDir}, protocol.CapabilitySet{}, nil)
	initServer(t, s)

	// 绝对路径在工作目录外 → 拒绝。
	addParams, _ := json.Marshal(map[string]any{"path": "/etc", "label": "etc"})
	frame := protocol.Frame{Kind: protocol.KindRequest, Request: &protocol.Request{
		ID: protocol.NewID(1), Method: "workspace.add", Params: addParams,
	}}
	resp := s.dispatch("", frame)
	if resp == nil || resp.Error == nil {
		t.Fatalf("outside path should be rejected, got: %+v", resp)
	}
}
