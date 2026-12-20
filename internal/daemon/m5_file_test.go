package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/zouyilin0911/agent-harness/internal/protocol"
)

func initServer(t *testing.T, s *Server) {
	t.Helper()
	frame := protocol.Frame{Kind: protocol.KindRequest, Request: &protocol.Request{
		ID: protocol.NewID(0), Method: protocol.MethodInitialize, Params: json.RawMessage(`{"protocol_version":1}`),
	}}
	if r := s.dispatch("", frame); r != nil && r.Error != nil {
		t.Fatalf("init: %+v", r.Error)
	}
}

func TestM5FileTree(t *testing.T) {
	workDir := t.TempDir()
	// 建几个文件与目录（含隐藏项，应被过滤）。
	if err := os.WriteFile(filepath.Join(workDir, "zeta.go"), []byte("package main"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "alpha.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(workDir, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, ".hidden"), []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}

	s := NewServer(Config{WorkDir: workDir}, protocol.CapabilitySet{}, nil)
	initServer(t, s)
	frame := protocol.Frame{Kind: protocol.KindRequest, Request: &protocol.Request{
		ID: protocol.NewID(1), Method: protocol.MethodFileTree,
		Params: json.RawMessage(`{"workspace_id":"ws_main"}`),
	}}
	resp := s.dispatch("", frame)
	if resp == nil || resp.Error != nil {
		t.Fatalf("file.tree: %+v", resp)
	}
	var entries []fileEntry
	b, _ := json.Marshal(resp.Result)
	if err := json.Unmarshal(b, &entries); err != nil {
		t.Fatalf("unmarshal: %v (%s)", err, b)
	}
	// 期望：docs(dir) + alpha.txt + zeta.go，隐藏文件被过滤。
	if len(entries) != 3 {
		t.Fatalf("entries = %d, want 3: %+v", len(entries), entries)
	}
	if entries[0].Name != "docs" || entries[0].Kind != "dir" {
		t.Fatalf("dir should sort first: %+v", entries[0])
	}
	if entries[1].Name != "alpha.txt" || entries[2].Name != "zeta.go" {
		t.Fatalf("file order wrong: %+v", entries)
	}
	if entries[1].Size != 5 {
		t.Fatalf("alpha size = %d, want 5", entries[1].Size)
	}
	for _, e := range entries {
		if e.Name == ".hidden" {
			t.Fatal("hidden file should be filtered")
		}
		if e.WorkspaceID != "ws_main" {
			t.Fatalf("workspace_id not set: %+v", e)
		}
	}
}

func TestM5FileTreeRejectsTraversal(t *testing.T) {
	workDir := t.TempDir()
	s := NewServer(Config{WorkDir: workDir}, protocol.CapabilitySet{}, nil)
	initServer(t, s)
	params, _ := json.Marshal(map[string]any{"path": "../../etc"})
	frame := protocol.Frame{Kind: protocol.KindRequest, Request: &protocol.Request{
		ID: protocol.NewID(1), Method: protocol.MethodFileTree, Params: params,
	}}
	resp := s.dispatch("", frame)
	if resp == nil || resp.Error == nil {
		t.Fatalf("traversal should be rejected, got: %+v", resp)
	}
}
