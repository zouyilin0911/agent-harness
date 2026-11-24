package mcp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeServer(t *testing.T, root, dir string, server Server) string {
	t.Helper()
	path := filepath.Join(root, dir)
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	data, err := json.Marshal(server)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := os.WriteFile(filepath.Join(path, manifestFile), data, 0o644); err != nil {
		t.Fatalf("write server.json: %v", err)
	}
	return path
}

func validServer(name string) Server {
	return Server{Name: name, Description: name + " server", Command: "echo", Args: []string{"hello"}}
}

func TestValidateRejectsBadConfig(t *testing.T) {
	cases := []Server{
		{Name: "Bad Name", Command: "echo"},
		{Name: "ok", Command: ""},
		{Name: "ok", Command: "echo", TimeoutSeconds: -1},
		{Name: "ok", Command: "echo\nrm -rf /"},
	}
	for _, server := range cases {
		if err := Validate(server); err == nil {
			t.Fatalf("Validate(%+v) accepted an invalid config", server)
		}
	}
	enabled := false
	if err := Validate(Server{Name: "ok", Command: "echo", Enabled: &enabled}); err != nil {
		t.Fatalf("Validate rejected a valid disabled server: %v", err)
	}
}

func TestInstallFromDirectoryWithCompanionFiles(t *testing.T) {
	source := t.TempDir()
	dir := writeServer(t, source, "echo_server", validServer("echo_server"))
	if err := os.WriteFile(filepath.Join(dir, "run.sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write companion: %v", err)
	}

	home := t.TempDir()
	results, err := Install(home, dir, false)
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	if len(results) != 1 || results[0].Name != "echo_server" {
		t.Fatalf("results = %+v", results)
	}
	if !results[0].CommandFound {
		t.Fatalf("echo should be found in PATH: %+v", results[0])
	}
	for _, name := range []string{manifestFile, "run.sh"} {
		if _, err := os.Stat(filepath.Join(ServersDir(home), "echo_server", name)); err != nil {
			t.Fatalf("%s missing: %v", name, err)
		}
	}
}

func TestInstallFolderImportsEveryServer(t *testing.T) {
	source := t.TempDir()
	writeServer(t, source, "one", validServer("one"))
	writeServer(t, source, "two", validServer("two"))
	// 坏配置只影响自己。
	broken := filepath.Join(source, "broken")
	if err := os.MkdirAll(broken, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(broken, manifestFile), []byte("{oops"), 0o644); err != nil {
		t.Fatalf("write broken: %v", err)
	}

	home := t.TempDir()
	results, err := Install(home, source, false)
	if err != nil {
		t.Fatalf("Install: %v", err)
	}
	var ok, failed int
	for _, result := range results {
		if result.Err != nil {
			failed++
			if !strings.Contains(result.Err.Error(), "parse") {
				t.Fatalf("unexpected failure detail: %v", result.Err)
			}
			continue
		}
		ok++
	}
	if ok != 2 || failed != 1 {
		t.Fatalf("ok=%d failed=%d, want 2/1 (%+v)", ok, failed, results)
	}
}

func TestInstallRefusesDuplicateWithoutForce(t *testing.T) {
	source := t.TempDir()
	dir := writeServer(t, source, "dup", validServer("dup"))
	home := t.TempDir()
	if _, err := Install(home, dir, false); err != nil {
		t.Fatalf("first install: %v", err)
	}
	if _, err := Install(home, dir, false); err == nil || !strings.Contains(err.Error(), "already installed") {
		t.Fatalf("second install error = %v", err)
	}
	if _, err := Install(home, dir, true); err != nil {
		t.Fatalf("force install: %v", err)
	}
}

func TestAddInlineConfig(t *testing.T) {
	home := t.TempDir()
	raw := `{"name":"inline_server","description":"inline","command":"npx","args":["-y","@modelcontextprotocol/server-everything"]}`
	result, err := Add(home, raw, false)
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	if result.Name != "inline_server" || !result.Enabled {
		t.Fatalf("result = %+v", result)
	}
	if _, err := Add(home, raw, false); err == nil {
		t.Fatal("second Add without force should fail")
	}
	if _, err := Add(home, `{"name":"bad name","command":"npx"}`, true); err == nil {
		t.Fatal("Add accepted an invalid name")
	}
}

func TestRemoveServer(t *testing.T) {
	home := t.TempDir()
	if _, err := Add(home, `{"name":"removable","command":"echo"}`, false); err != nil {
		t.Fatalf("Add: %v", err)
	}
	path, err := Remove(home, "removable")
	if err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("server directory still exists: %v", err)
	}
	if _, err := Remove(home, "removable"); err == nil {
		t.Fatal("second Remove should fail")
	}
	if _, err := Remove(home, "../escape"); err == nil {
		t.Fatal("Remove accepted an invalid name")
	}
}

func TestLoadServersPrecedence(t *testing.T) {
	projectRoot := t.TempDir()
	installedRoot := t.TempDir()
	writeServer(t, projectRoot, "shared", Server{Name: "shared", Command: "project-cmd"})
	writeServer(t, installedRoot, "shared", Server{Name: "shared", Command: "installed-cmd"})
	writeServer(t, installedRoot, "home_only", Server{Name: "home_only", Command: "echo"})

	servers, err := LoadServers([]Root{
		{Dir: projectRoot, Label: "project"},
		{Dir: installedRoot, Label: "installed"},
	})
	if err != nil {
		t.Fatalf("LoadServers: %v", err)
	}
	if len(servers) != 2 {
		t.Fatalf("got %d servers, want 2: %+v", len(servers), servers)
	}
	byName := make(map[string]Server, len(servers))
	for _, server := range servers {
		byName[server.Name] = server
	}
	if byName["shared"].Command != "project-cmd" {
		t.Fatalf("shared resolved to %q, want the project copy", byName["shared"].Command)
	}
	if byName["shared"].Root != "project" {
		t.Fatalf("shared root = %q", byName["shared"].Root)
	}
	if _, ok := byName["home_only"]; !ok {
		t.Fatal("installed-only server was not loaded")
	}
}

func TestEntriesReportsBrokenConfig(t *testing.T) {
	root := t.TempDir()
	writeServer(t, root, "good", validServer("good"))
	broken := filepath.Join(root, "bad")
	if err := os.MkdirAll(broken, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(broken, manifestFile), []byte(`{"name":"Bad Name","command":"echo"}`), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}

	entries, err := Entries(root)
	if err != nil {
		t.Fatalf("Entries: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("got %d entries, want 2", len(entries))
	}
	brokenCount := 0
	for _, entry := range entries {
		if entry.Err != nil {
			brokenCount++
		}
	}
	if brokenCount != 1 {
		t.Fatalf("broken entries = %d, want 1", brokenCount)
	}
}
