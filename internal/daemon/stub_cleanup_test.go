package daemon

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zouyilin0911/agent-harness/internal/engine"
	"github.com/zouyilin0911/agent-harness/internal/protocol"
)

func TestSkillListOnlyValidatedAndTrusted(t *testing.T) {
	dir := t.TempDir()
	for name, status := range map[string]string{
		"alpha": "validated", "beta": "trusted", "draft-one": "draft", "old-one": "deprecated",
	} {
		skillDir := filepath.Join(dir, name)
		if err := os.MkdirAll(skillDir, 0o755); err != nil {
			t.Fatal(err)
		}
		manifest := `{"name":"` + name + `","version":1,"status":"` + status + `","description":"desc"}`
		if err := os.WriteFile(filepath.Join(skillDir, "tool.json"), []byte(manifest), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	s := NewServer(Config{SkillsDir: dir}, protocol.CapabilitySet{}, nil)
	initServer(t, s)
	resp := s.dispatch("", protocol.Frame{Kind: protocol.KindRequest, Request: &protocol.Request{
		ID: protocol.NewID(1), Method: "skill.list",
	}})
	if resp == nil || resp.Error != nil {
		t.Fatalf("skill.list: %+v", resp)
	}
	var list []skillInfo
	b, _ := json.Marshal(resp.Result)
	if err := json.Unmarshal(b, &list); err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].Name != "alpha" || list[1].Name != "beta" {
		t.Fatalf("skill.list = %+v, want [alpha beta]", list)
	}
}

func TestFileReadAndRejectsTraversal(t *testing.T) {
	workDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(workDir, "note.txt"), []byte("hello\nworld"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := NewServer(Config{WorkDir: workDir}, protocol.CapabilitySet{}, nil)
	initServer(t, s)

	resp := s.dispatch("", protocol.Frame{Kind: protocol.KindRequest, Request: &protocol.Request{
		ID: protocol.NewID(1), Method: protocol.MethodFileRead,
		Params: json.RawMessage(`{"path":"note.txt"}`),
	}})
	if resp == nil || resp.Error != nil {
		t.Fatalf("file.read: %+v", resp)
	}
	var view struct {
		Content   string `json:"content"`
		Truncated bool   `json:"truncated"`
	}
	b, _ := json.Marshal(resp.Result)
	_ = json.Unmarshal(b, &view)
	if view.Content != "hello\nworld" || view.Truncated {
		t.Fatalf("file.read = %+v", view)
	}

	bad := s.dispatch("", protocol.Frame{Kind: protocol.KindRequest, Request: &protocol.Request{
		ID: protocol.NewID(2), Method: protocol.MethodFileRead,
		Params: json.RawMessage(`{"path":"../../etc/passwd"}`),
	}})
	if bad == nil || bad.Error == nil {
		t.Fatalf("traversal should be rejected: %+v", bad)
	}
}

func TestFileDiffUntrackedFile(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	workDir := t.TempDir()
	if out, err := exec.Command("git", "-C", workDir, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	if err := os.WriteFile(filepath.Join(workDir, "new.txt"), []byte("line1\nline2"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := NewServer(Config{WorkDir: workDir}, protocol.CapabilitySet{}, nil)
	initServer(t, s)
	resp := s.dispatch("", protocol.Frame{Kind: protocol.KindRequest, Request: &protocol.Request{
		ID: protocol.NewID(1), Method: protocol.MethodFileDiff,
		Params: json.RawMessage(`{"path":"new.txt"}`),
	}})
	if resp == nil || resp.Error != nil {
		t.Fatalf("file.diff: %+v", resp)
	}
	var diff fileDiffResult
	b, _ := json.Marshal(resp.Result)
	_ = json.Unmarshal(b, &diff)
	if diff.Additions != 2 || len(diff.Hunks) != 1 || diff.Hunks[0].Lines[0] != "+line1" {
		t.Fatalf("file.diff = %+v", diff)
	}
}

func TestFileActionDeleteRequiresApproval(t *testing.T) {
	workDir := t.TempDir()
	target := "stale.txt"
	if err := os.WriteFile(filepath.Join(workDir, target), []byte("delete me"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := NewServer(Config{WorkDir: workDir}, protocol.CapabilitySet{}, nil)
	initServer(t, s)
	th, _ := s.store.CreateThread("", "", "", "", nil)
	conn := &capturedConn{frameSrc: &reqLines{}}
	s.mu.Lock()
	s.connOf["c1"] = conn
	s.subs[th.ID] = map[string]Conn{"c1": conn}
	s.mu.Unlock()

	params, _ := json.Marshal(map[string]any{"thread_id": th.ID, "path": target, "action": "delete"})
	resp := s.dispatch("c1", protocol.Frame{Kind: protocol.KindRequest, Request: &protocol.Request{
		ID: protocol.NewID(1), Method: protocol.MethodFileAction, Params: params,
	}})
	if resp == nil || resp.Error != nil {
		t.Fatalf("file.action: %+v", resp)
	}
	// 未审批前文件仍在。
	if _, err := os.Stat(filepath.Join(workDir, target)); err != nil {
		t.Fatal("file deleted before approval")
	}
	var ticket string
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		conn.mu.Lock()
		notifs := append([]protocol.Notification(nil), conn.notifs...)
		conn.mu.Unlock()
		for _, n := range notifs {
			if n.Method == "server.request/approval" {
				var p struct {
					Ticket string `json:"ticket"`
				}
				_ = json.Unmarshal(n.Params, &p)
				ticket = p.Ticket
			}
		}
		if ticket != "" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if ticket == "" {
		t.Fatal("no approval request emitted")
	}
	if ok, err := s.broker.Resolve(ticket, "allow", "once"); !ok || err != nil {
		t.Fatalf("approval.resolve: ok=%v err=%v", ok, err)
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(filepath.Join(workDir, target)); os.IsNotExist(err) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("file was not deleted after approval")
}

func TestTurnEditCancelsAndReruns(t *testing.T) {
	s := NewServer(Config{}, protocol.CapabilitySet{}, nil)
	s.SetRunner(&engine.FakeRunner{StepMS: 300 * time.Millisecond, Chunks: []string{"old answer"}})
	initServer(t, s)
	th, _ := s.store.CreateThread("", "", "", "", nil)

	startParams, _ := json.Marshal(map[string]any{
		"thread_id": th.ID, "input": "old input", "client_message_id": "m1",
	})
	startResp := s.dispatch("", protocol.Frame{Kind: protocol.KindRequest, Request: &protocol.Request{
		ID: protocol.NewID(1), Method: protocol.MethodTurnStart, Params: startParams,
	}})
	if startResp == nil || startResp.Error != nil {
		t.Fatalf("turn.start: %+v", startResp)
	}
	var first struct {
		TurnID string `json:"turn_id"`
	}
	_ = json.Unmarshal(startResp.Result, &first)

	editParams, _ := json.Marshal(map[string]any{
		"thread_id": th.ID, "turn_id": first.TurnID, "input": "new input",
	})
	editResp := s.dispatch("", protocol.Frame{Kind: protocol.KindRequest, Request: &protocol.Request{
		ID: protocol.NewID(2), Method: protocol.MethodTurnEdit, Params: editParams,
	}})
	if editResp == nil || editResp.Error != nil {
		t.Fatalf("turn.edit: %+v", editResp)
	}
	var edited struct {
		TurnID         string `json:"turn_id"`
		ReplacedTurnID string `json:"replaced_turn_id"`
	}
	_ = json.Unmarshal(editResp.Result, &edited)
	if edited.TurnID == "" || edited.TurnID == first.TurnID || edited.ReplacedTurnID != first.TurnID {
		t.Fatalf("turn.edit result = %+v", edited)
	}
	items := s.store.ItemsAfter(th.ID, 0, 0)
	var foundNew bool
	for _, it := range items {
		if it.Type == "user_message" && strings.Contains(string(mustJSON(it.Payload)), "new input") {
			foundNew = true
		}
	}
	if !foundNew {
		t.Fatalf("new input not in timeline: %+v", items)
	}
}

// TestTurnEditWaitsForOldTurnNotifications 验证 turn.edit 返回时旧轮的
// turn.completed / thread.state 已全部发出，不会覆盖新轮的 running 状态。
func TestTurnEditWaitsForOldTurnNotifications(t *testing.T) {
	s := NewServer(Config{}, protocol.CapabilitySet{}, nil)
	s.SetRunner(&engine.FakeRunner{StepMS: 200 * time.Millisecond, Chunks: []string{"old answer"}})
	initServer(t, s)
	th, _ := s.store.CreateThread("", "", "", "", nil)
	conn := &capturedConn{frameSrc: &reqLines{}}
	s.mu.Lock()
	s.connOf["c1"] = conn
	s.subs[th.ID] = map[string]Conn{"c1": conn}
	s.mu.Unlock()

	startParams, _ := json.Marshal(map[string]any{
		"thread_id": th.ID, "input": "old input", "client_message_id": "m1",
	})
	startResp := s.dispatch("", protocol.Frame{Kind: protocol.KindRequest, Request: &protocol.Request{
		ID: protocol.NewID(1), Method: protocol.MethodTurnStart, Params: startParams,
	}})
	var first struct {
		TurnID string `json:"turn_id"`
	}
	_ = json.Unmarshal(startResp.Result, &first)

	editParams, _ := json.Marshal(map[string]any{
		"thread_id": th.ID, "turn_id": first.TurnID, "input": "new input",
	})
	editResp := s.dispatch("", protocol.Frame{Kind: protocol.KindRequest, Request: &protocol.Request{
		ID: protocol.NewID(2), Method: protocol.MethodTurnEdit, Params: editParams,
	}})
	if editResp == nil || editResp.Error != nil {
		t.Fatalf("turn.edit: %+v", editResp)
	}
	var edited struct {
		TurnID string `json:"turn_id"`
	}
	_ = json.Unmarshal(editResp.Result, &edited)

	// turn.edit 返回瞬间，旧轮的 turn.completed 必须已到达订阅者。
	conn.mu.Lock()
	notifs := append([]protocol.Notification(nil), conn.notifs...)
	conn.mu.Unlock()
	oldCompleted := -1
	for i, n := range notifs {
		if n.Method == "turn.completed" && strings.Contains(string(n.Params), first.TurnID) {
			oldCompleted = i
		}
	}
	if oldCompleted < 0 {
		t.Fatalf("old turn.completed missing when turn.edit returned: %+v", notifs)
	}

	// 新轮随后发出的 running 状态必须排在旧轮收尾之后。
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		conn.mu.Lock()
		notifs = append([]protocol.Notification(nil), conn.notifs...)
		conn.mu.Unlock()
		for i := oldCompleted + 1; i < len(notifs); i++ {
			if notifs[i].Method == "thread.state" && strings.Contains(string(notifs[i].Params), `"state":"running"`) {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("new turn running state not seen after old completion: %+v", notifs)
}

// TestFileActionRevertExecutesWithoutApproval 验证 AssessFile 判为安全的撤销
// 直接执行、不弹审批，且决策落 calls.jsonl 审计（与内置写工具同口径）。
func TestFileActionRevertExecutesWithoutApproval(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	workDir := t.TempDir()
	dataDir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", workDir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	run("init", "-q")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "test")
	target := filepath.Join(workDir, "note.txt")
	if err := os.WriteFile(target, []byte("original\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "note.txt")
	run("commit", "-q", "-m", "init")
	if err := os.WriteFile(target, []byte("changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	s := NewServer(Config{WorkDir: workDir, DataDir: dataDir}, protocol.CapabilitySet{}, nil)
	initServer(t, s)
	th, _ := s.store.CreateThread("", "", "", "", nil)
	conn := &capturedConn{frameSrc: &reqLines{}}
	s.mu.Lock()
	s.connOf["c1"] = conn
	s.subs[th.ID] = map[string]Conn{"c1": conn}
	s.mu.Unlock()

	params, _ := json.Marshal(map[string]any{"thread_id": th.ID, "path": "note.txt", "action": "revert"})
	resp := s.dispatch("c1", protocol.Frame{Kind: protocol.KindRequest, Request: &protocol.Request{
		ID: protocol.NewID(1), Method: protocol.MethodFileAction, Params: params,
	}})
	if resp == nil || resp.Error != nil {
		t.Fatalf("file.action: %+v", resp)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(target)
		if err == nil && string(data) == "original\n" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if data, _ := os.ReadFile(target); string(data) != "original\n" {
		t.Fatalf("file not reverted: %q", data)
	}
	for _, n := range conn.methods() {
		if n == "server.request/approval" {
			t.Fatal("safe revert should not require approval")
		}
	}
	auditPath := filepath.Join(dataDir, "logs", "calls.jsonl")
	raw, err := os.ReadFile(auditPath)
	if err != nil {
		t.Fatalf("read audit log: %v", err)
	}
	if !strings.Contains(string(raw), `"tool":"write"`) || !strings.Contains(string(raw), `"decided_by":"policy"`) {
		t.Fatalf("policy decision not audited: %s", raw)
	}
}

// TestTurnEditAndCancelRejectCrossThreadTurn 验证 turn.edit / turn.cancel 不能跨会话中断运行中的 turn。
func TestTurnEditAndCancelRejectCrossThreadTurn(t *testing.T) {
	s := NewServer(Config{}, protocol.CapabilitySet{}, nil)
	s.SetRunner(&engine.FakeRunner{StepMS: 400 * time.Millisecond, Chunks: []string{"answer"}})
	initServer(t, s)
	thA, _ := s.store.CreateThread("", "", "", "", nil)
	thB, _ := s.store.CreateThread("", "", "", "", nil)

	startParams, _ := json.Marshal(map[string]any{
		"thread_id": thA.ID, "input": "from A", "client_message_id": "m1",
	})
	startResp := s.dispatch("", protocol.Frame{Kind: protocol.KindRequest, Request: &protocol.Request{
		ID: protocol.NewID(1), Method: protocol.MethodTurnStart, Params: startParams,
	}})
	var started struct {
		TurnID string `json:"turn_id"`
	}
	_ = json.Unmarshal(startResp.Result, &started)

	for _, method := range []string{protocol.MethodTurnEdit, protocol.MethodTurnCancel} {
		params, _ := json.Marshal(map[string]any{
			"thread_id": thB.ID, "turn_id": started.TurnID, "input": "hijack",
		})
		resp := s.dispatch("", protocol.Frame{Kind: protocol.KindRequest, Request: &protocol.Request{
			ID: protocol.NewID(2), Method: method, Params: params,
		}})
		if resp == nil || resp.Error == nil {
			t.Fatalf("%s from thread B should be rejected: %+v", method, resp)
		}
	}
	s.mu.Lock()
	_, stillRunning := s.turnCancels[started.TurnID]
	s.mu.Unlock()
	if !stillRunning {
		t.Fatal("turn A was cancelled by cross-thread request")
	}
}

// TestTurnEditIdempotencyKeyVariesWithInput 验证同一旧轮可用不同指令二次编辑，
// 而相同指令重发仍走幂等返回。
func TestTurnEditIdempotencyKeyVariesWithInput(t *testing.T) {
	s := NewServer(Config{}, protocol.CapabilitySet{}, nil)
	s.SetRunner(&engine.FakeRunner{StepMS: 10 * time.Millisecond, Chunks: []string{"ok"}})
	initServer(t, s)
	th, _ := s.store.CreateThread("", "", "", "", nil)

	startParams, _ := json.Marshal(map[string]any{
		"thread_id": th.ID, "input": "initial", "client_message_id": "m1",
	})
	startResp := s.dispatch("", protocol.Frame{Kind: protocol.KindRequest, Request: &protocol.Request{
		ID: protocol.NewID(1), Method: protocol.MethodTurnStart, Params: startParams,
	}})
	var started struct {
		TurnID string `json:"turn_id"`
	}
	_ = json.Unmarshal(startResp.Result, &started)

	edit := func(input string) (string, bool) {
		params, _ := json.Marshal(map[string]any{
			"thread_id": th.ID, "turn_id": started.TurnID, "input": input,
		})
		resp := s.dispatch("", protocol.Frame{Kind: protocol.KindRequest, Request: &protocol.Request{
			ID: protocol.NewID(2), Method: protocol.MethodTurnEdit, Params: params,
		}})
		if resp == nil || resp.Error != nil {
			t.Fatalf("turn.edit(%q): %+v", input, resp)
		}
		var out struct {
			TurnID    string `json:"turn_id"`
			Duplicate bool   `json:"duplicate"`
		}
		_ = json.Unmarshal(resp.Result, &out)
		return out.TurnID, out.Duplicate
	}
	first, dup1 := edit("new instruction A")
	if first == "" || dup1 {
		t.Fatalf("first edit = (%q, %v)", first, dup1)
	}
	same, dup2 := edit("new instruction A")
	if same != first || !dup2 {
		t.Fatalf("same edit = (%q, %v), want (%q, true)", same, dup2, first)
	}
	second, dup3 := edit("new instruction B")
	if second == "" || second == first || dup3 {
		t.Fatalf("second edit = (%q, %v), want a fresh turn", second, dup3)
	}
}

// TestSkillListProjectOverridesInstalled 验证项目级技能被纳入且同名遮蔽安装级。
func TestSkillListProjectOverridesInstalled(t *testing.T) {
	projectDir, installedDir := t.TempDir(), t.TempDir()
	writeSkill := func(dir, name, status, source string) {
		t.Helper()
		skillDir := filepath.Join(dir, name)
		if err := os.MkdirAll(skillDir, 0o755); err != nil {
			t.Fatal(err)
		}
		manifest := `{"name":"` + name + `","version":1,"status":"` + status + `","description":"` + source + `"}`
		if err := os.WriteFile(filepath.Join(skillDir, "tool.json"), []byte(manifest), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeSkill(projectDir, "shared", "validated", "from-project")
	writeSkill(projectDir, "proj-only", "trusted", "project")
	writeSkill(installedDir, "shared", "validated", "from-installed")
	writeSkill(installedDir, "inst-only", "validated", "installed")

	s := NewServer(Config{SkillsDir: installedDir, ProjectSkillsDir: projectDir}, protocol.CapabilitySet{}, nil)
	initServer(t, s)
	resp := s.dispatch("", protocol.Frame{Kind: protocol.KindRequest, Request: &protocol.Request{
		ID: protocol.NewID(1), Method: "skill.list",
	}})
	if resp == nil || resp.Error != nil {
		t.Fatalf("skill.list: %+v", resp)
	}
	var list []skillInfo
	b, _ := json.Marshal(resp.Result)
	if err := json.Unmarshal(b, &list); err != nil {
		t.Fatal(err)
	}
	got := map[string]skillInfo{}
	for _, item := range list {
		got[item.Name] = item
	}
	if len(got) != 3 {
		t.Fatalf("skill.list = %+v, want 3 skills", list)
	}
	if got["shared"].Source != "project" || got["shared"].Description != "from-project" {
		t.Fatalf("project skill did not shadow installed: %+v", got["shared"])
	}
	if got["proj-only"].Source != "project" || got["inst-only"].Source != "installed" {
		t.Fatalf("unexpected sources: %+v", got)
	}
}

// TestFileReadTruncatesLargeFile 验证大文件先限量读取，返回 truncated=true 且内容不超限。
func TestFileReadTruncatesLargeFile(t *testing.T) {
	workDir := t.TempDir()
	big := filepath.Join(workDir, "big.txt")
	if err := os.WriteFile(big, bytes.Repeat([]byte("a"), maxFileReadBytes+128), 0o644); err != nil {
		t.Fatal(err)
	}
	s := NewServer(Config{WorkDir: workDir}, protocol.CapabilitySet{}, nil)
	initServer(t, s)
	resp := s.dispatch("", protocol.Frame{Kind: protocol.KindRequest, Request: &protocol.Request{
		ID: protocol.NewID(1), Method: protocol.MethodFileRead,
		Params: json.RawMessage(`{"path":"big.txt"}`),
	}})
	if resp == nil || resp.Error != nil {
		t.Fatalf("file.read: %+v", resp)
	}
	var view struct {
		Content   string `json:"content"`
		Truncated bool   `json:"truncated"`
	}
	b, _ := json.Marshal(resp.Result)
	_ = json.Unmarshal(b, &view)
	if !view.Truncated || len(view.Content) != maxFileReadBytes {
		t.Fatalf("file.read truncated=%v len=%d, want true/%d", view.Truncated, len(view.Content), maxFileReadBytes)
	}
	// 非普通文件（目录）必须拒绝而不是阻塞或读取。
	bad := s.dispatch("", protocol.Frame{Kind: protocol.KindRequest, Request: &protocol.Request{
		ID: protocol.NewID(2), Method: protocol.MethodFileRead,
		Params: json.RawMessage(`{"path":"."}`),
	}})
	if bad == nil || bad.Error == nil {
		t.Fatalf("directory should be rejected: %+v", bad)
	}
}

// TestFileDiffStagedAndTruncatedUntracked 验证已暂存跟踪文件以 HEAD 为基线出 diff，
// 未跟踪大文件真正按行截断。
func TestFileDiffStagedAndTruncatedUntracked(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	workDir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", workDir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	run("init", "-q")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "test")
	if err := os.WriteFile(filepath.Join(workDir, "tracked.txt"), []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "tracked.txt")
	run("commit", "-q", "-m", "init")
	if err := os.WriteFile(filepath.Join(workDir, "tracked.txt"), []byte("old\nnew\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "tracked.txt") // 暂存后与 index 一致，git diff 为空
	var longLines strings.Builder
	for i := 0; i < maxDiffLines+25; i++ {
		longLines.WriteString("line\n")
	}
	if err := os.WriteFile(filepath.Join(workDir, "huge.txt"), []byte(longLines.String()), 0o644); err != nil {
		t.Fatal(err)
	}

	s := NewServer(Config{WorkDir: workDir}, protocol.CapabilitySet{}, nil)
	initServer(t, s)
	diffFor := func(path string) fileDiffResult {
		params, _ := json.Marshal(map[string]any{"path": path})
		resp := s.dispatch("", protocol.Frame{Kind: protocol.KindRequest, Request: &protocol.Request{
			ID: protocol.NewID(1), Method: protocol.MethodFileDiff, Params: params,
		}})
		if resp == nil || resp.Error != nil {
			t.Fatalf("file.diff(%s): %+v", path, resp)
		}
		var diff fileDiffResult
		b, _ := json.Marshal(resp.Result)
		_ = json.Unmarshal(b, &diff)
		return diff
	}
	staged := diffFor("tracked.txt")
	if staged.Additions != 1 || len(staged.Hunks) != 1 {
		t.Fatalf("staged diff = %+v, want 1 addition", staged)
	}
	huge := diffFor("huge.txt")
	if !huge.Truncated || huge.Additions != maxDiffLines || len(huge.Hunks[0].Lines) != maxDiffLines {
		t.Fatalf("untracked diff truncated=%v additions=%d, want true/%d", huge.Truncated, huge.Additions, maxDiffLines)
	}
}

// TestFileActionRevertRestoresHEADAndUntracked 验证撤销已暂存改动回到 HEAD，
// 未跟踪新增文件被移除。
func TestFileActionRevertRestoresHEADAndUntracked(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	workDir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", workDir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	run("init", "-q")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "test")
	tracked := filepath.Join(workDir, "tracked.txt")
	untracked := filepath.Join(workDir, "added.txt")
	if err := os.WriteFile(tracked, []byte("head\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "tracked.txt")
	run("commit", "-q", "-m", "init")
	if err := os.WriteFile(tracked, []byte("staged\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "tracked.txt")
	if err := os.WriteFile(untracked, []byte("new\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	s := NewServer(Config{WorkDir: workDir}, protocol.CapabilitySet{}, nil)
	initServer(t, s)
	th, _ := s.store.CreateThread("", "", "", "", nil)
	for _, path := range []string{"tracked.txt", "added.txt"} {
		params, _ := json.Marshal(map[string]any{"thread_id": th.ID, "path": path, "action": "revert"})
		resp := s.dispatch("", protocol.Frame{Kind: protocol.KindRequest, Request: &protocol.Request{
			ID: protocol.NewID(1), Method: protocol.MethodFileAction, Params: params,
		}})
		if resp == nil || resp.Error != nil {
			t.Fatalf("revert %s: %+v", path, resp)
		}
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(tracked)
		_, uerr := os.Stat(untracked)
		if err == nil && string(data) == "head\n" && os.IsNotExist(uerr) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	data, _ := os.ReadFile(tracked)
	t.Fatalf("revert did not restore HEAD / remove untracked: tracked=%q", data)
}

// TestParseUnifiedDiffEmptyLine 验证空行不会触发索引越界。
func TestParseUnifiedDiffEmptyLine(t *testing.T) {
	hunks, add, del, truncated := parseUnifiedDiff("@@ -1,1 +1,2 @@\n-old\n+\n+new\n\n", 1024)
	if add != 2 || del != 1 || truncated || len(hunks) != 1 || len(hunks[0].Lines) != 3 {
		t.Fatalf("parseUnifiedDiff = %+v, add=%d del=%d truncated=%v", hunks, add, del, truncated)
	}
}
