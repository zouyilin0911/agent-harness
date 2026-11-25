package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAssessFileAction(t *testing.T) {
	workspace := Scope{Dir: "/w", Label: ScopeWorkspace, Writable: true}
	skills := Scope{Dir: "/s", Label: "skills", Writable: true, Sensitive: true}
	data := Scope{Dir: "/d", Label: "data"}

	cases := []struct {
		name     string
		scope    Scope
		category RiskCategory
		verdict  Verdict
		level    RiskLevel
		outCat   RiskCategory
	}{
		{"workspace write", workspace, CategoryOverwrite, VerdictSafe, RiskLow, CategoryOverwrite},
		{"workspace move", workspace, CategoryMove, VerdictSafe, RiskLow, CategoryMove},
		{"workspace delete", workspace, CategoryDelete, VerdictNeedsApproval, RiskMedium, CategoryDelete},
		{"skills overwrite", skills, CategoryOverwrite, VerdictNeedsApproval, RiskHigh, CategoryWriteSoftware},
		{"skills delete", skills, CategoryDelete, VerdictNeedsApproval, RiskHigh, CategoryDelete},
		{"read-only data", data, CategoryOverwrite, VerdictDenied, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := assessFileAction("tool", tc.scope, tc.category, []string{"x"}, true, "do it")
			if got.Verdict != tc.verdict {
				t.Fatalf("verdict = %v, want %v (%s)", got.Verdict, tc.verdict, got.Reason)
			}
			if tc.verdict == VerdictDenied {
				return
			}
			if got.Risk.Level != tc.level {
				t.Fatalf("level = %q, want %q", got.Risk.Level, tc.level)
			}
			if got.Risk.Category != tc.outCat {
				t.Fatalf("category = %q, want %q", got.Risk.Category, tc.outCat)
			}
		})
	}
}

func TestCombineAssessmentsTakesStricter(t *testing.T) {
	workspace := Scope{Dir: "/w", Label: ScopeWorkspace, Writable: true}
	skills := Scope{Dir: "/s", Label: "skills", Writable: true, Sensitive: true}

	safe := assessFileAction("rename_file", workspace, CategoryMove, []string{"/w/a"}, true, "")
	high := assessFileAction("rename_file", skills, CategoryMove, []string{"/s/a"}, true, "")
	combined := combineAssessments(safe, high)
	if combined.Verdict != VerdictNeedsApproval || combined.Risk.Level != RiskHigh {
		t.Fatalf("combined = %+v, want needs-approval/high", combined)
	}
	if len(combined.Risk.Targets) != 2 {
		t.Fatalf("targets = %v, want both sides", combined.Risk.Targets)
	}
}

func TestEnginePolicy(t *testing.T) {
	req := Request{Tool: "delete_file", Category: CategoryDelete, Level: RiskMedium, Scope: ScopeWorkspace, Targets: []string{"/w/a"}}

	denyEngine := &Engine{Rules: []Rule{{Tool: "delete_file", Effect: EffectDeny}}}
	decision, _ := denyEngine.Authorize(context.Background(), req)
	if decision.Allow || decision.DecidedBy != "policy" {
		t.Fatalf("policy deny = %+v", decision)
	}

	allowEngine := &Engine{Rules: []Rule{{Category: CategoryDelete, Effect: EffectAllow}}}
	decision, _ = allowEngine.Authorize(context.Background(), req)
	if !decision.Allow || decision.DecidedBy != "policy" {
		t.Fatalf("policy allow = %+v", decision)
	}
}

func TestEngineUsesExistingGrant(t *testing.T) {
	store, err := OpenGrantStore("")
	if err != nil {
		t.Fatalf("OpenGrantStore: %v", err)
	}
	asked := 0
	engine := &Engine{
		Grants: store,
		Ask: func(Request) Decision {
			asked++
			return Decision{Allow: true, Grant: GrantSession, DecidedBy: "human"}
		},
	}
	req := Request{Tool: "delete_file", Category: CategoryDelete, Level: RiskMedium, Scope: ScopeWorkspace, Targets: []string{"/w/a"}}

	if d, _ := engine.Authorize(context.Background(), req); !d.Allow || asked != 1 {
		t.Fatalf("first decision = %+v asked=%d, want ask once", d, asked)
	}
	if d, _ := engine.Authorize(context.Background(), req); !d.Allow || d.DecidedBy != "grant" {
		t.Fatalf("second decision = %+v, want grant", d)
	}
	if asked != 1 {
		t.Fatalf("ask called %d times, want 1 (session grant should short-circuit)", asked)
	}
}

func TestEngineAutoBoundary(t *testing.T) {
	engine := &Engine{Auto: true}
	cases := []struct {
		name   string
		req    Request
		allow  bool
		byAuto bool
	}{
		{"low risk", Request{Level: RiskLow, Scope: ScopeWorkspace, Reversible: true}, true, true},
		{"medium reversible in workspace", Request{Level: RiskMedium, Scope: ScopeWorkspace, Reversible: true}, true, true},
		{"medium irreversible delete", Request{Level: RiskMedium, Scope: ScopeWorkspace, Reversible: false}, false, false},
		{"high risk software dir", Request{Level: RiskHigh, Scope: "skills", Reversible: true}, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			decision, _ := engine.Authorize(context.Background(), tc.req)
			if decision.Allow != tc.allow {
				t.Fatalf("allow = %v, want %v (%+v)", decision.Allow, tc.allow, decision)
			}
			if tc.byAuto && decision.DecidedBy != "auto" {
				t.Fatalf("decided_by = %q, want auto", decision.DecidedBy)
			}
			if !tc.allow && decision.DecidedBy != "system" {
				t.Fatalf("decided_by = %q, want system (no ask channel)", decision.DecidedBy)
			}
		})
	}
}

func TestEngineNoChannelFailsClosed(t *testing.T) {
	engine := &Engine{}
	decision, _ := engine.Authorize(context.Background(), Request{Tool: "delete_file", Category: CategoryDelete, Level: RiskMedium})
	if decision.Allow || !strings.Contains(decision.Reason, "no approval channel") {
		t.Fatalf("decision = %+v, want fail closed", decision)
	}
}

func TestEngineAuditAndHumanGrant(t *testing.T) {
	store, err := OpenGrantStore("")
	if err != nil {
		t.Fatalf("OpenGrantStore: %v", err)
	}
	var events []AuditEvent
	engine := &Engine{
		Grants: store,
		Ask: func(Request) Decision {
			return Decision{Allow: true, Grant: GrantAlways, DecidedBy: "human"}
		},
		Audit: func(ev AuditEvent) { events = append(events, ev) },
	}
	req := Request{Tool: "write_file", Category: CategoryWriteSoftware, Level: RiskHigh, Scope: "skills", Targets: []string{"/s/a"}}
	if d, _ := engine.Authorize(context.Background(), req); !d.Allow {
		t.Fatalf("decision = %+v", d)
	}
	if len(events) != 1 || !events[0].Allow || events[0].Grant != GrantAlways || events[0].DecidedBy != "human" {
		t.Fatalf("audit = %+v", events)
	}
	if _, ok := store.Lookup(req); !ok {
		t.Fatal("always grant was not recorded")
	}
}

func TestAuthorizeFallsBackToApprover(t *testing.T) {
	ctx := WithApprover(context.Background(), func(prompt string) bool {
		return strings.Contains(prompt, "delete a.txt")
	})
	decision := authorize(ctx, Request{Summary: "delete a.txt?", Targets: []string{"a.txt"}})
	if !decision.Allow || decision.DecidedBy != "human" {
		t.Fatalf("decision = %+v, want approved", decision)
	}

	ctxDeny := WithApprover(context.Background(), func(string) bool { return false })
	decision = authorize(ctxDeny, Request{Summary: "delete a.txt?"})
	if decision.Allow || decision.Reason != "declined by user" {
		t.Fatalf("decision = %+v, want declined", decision)
	}
}

func TestGrantStorePersistenceAndRevoke(t *testing.T) {
	path := filepath.Join(t.TempDir(), "approvals.json")
	store, err := OpenGrantStore(path)
	if err != nil {
		t.Fatalf("OpenGrantStore: %v", err)
	}
	req := Request{Tool: "delete_file", Category: CategoryDelete, Level: RiskMedium, Scope: ScopeWorkspace, Targets: []string{"/w/a", "/w/b"}}
	if err := store.Record(req, Decision{Allow: true, Grant: GrantAlways}); err != nil {
		t.Fatalf("Record: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("approvals file not written: %v", err)
	}

	// 重新打开：持久授权应仍在。
	reopened, err := OpenGrantStore(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if _, ok := reopened.Lookup(req); !ok {
		t.Fatal("persisted grant not restored")
	}

	// session 授权不落盘。
	sessionReq := Request{Tool: "write_file", Category: CategoryWriteSoftware, Scope: "skills", Targets: []string{"/s/x"}}
	if err := store.Record(sessionReq, Decision{Allow: true, Grant: GrantSession}); err != nil {
		t.Fatalf("Record session: %v", err)
	}
	if _, ok := reopened.Lookup(sessionReq); ok {
		t.Fatal("session grant must not be persisted")
	}

	// 撤销按目标路径匹配。
	removed, err := reopened.Revoke("/w/a")
	if err != nil || removed != 1 {
		t.Fatalf("Revoke = %d, %v; want 1", removed, err)
	}
	if _, ok := reopened.Lookup(req); ok {
		t.Fatal("grant still present after revoke")
	}
}

func TestGrantStoreIgnoresExpired(t *testing.T) {
	path := filepath.Join(t.TempDir(), "approvals.json")
	expired := `{"grants":[{"key":"delete_file|delete|workspace|/w/a","tool":"delete_file","category":"delete","scope":"workspace","targets":["/w/a"],"grant":"always","granted_at":"2026-01-01T00:00:00Z","expires_at":"2026-01-02T00:00:00Z"}]}`
	if err := os.WriteFile(path, []byte(expired), 0o600); err != nil {
		t.Fatalf("write approvals: %v", err)
	}
	store, err := OpenGrantStore(path)
	if err != nil {
		t.Fatalf("OpenGrantStore: %v", err)
	}
	req := Request{Tool: "delete_file", Category: CategoryDelete, Scope: ScopeWorkspace, Targets: []string{"/w/a"}}
	if _, ok := store.Lookup(req); ok {
		t.Fatal("expired grant must not be honoured")
	}
	if len(store.List()) != 0 {
		t.Fatalf("expired grant listed: %+v", store.List())
	}
}

func TestGrantKeyIgnoresTargetOrder(t *testing.T) {
	a := Request{Tool: "delete_file", Category: CategoryDelete, Scope: ScopeWorkspace, Targets: []string{"/w/a", "/w/b"}}
	b := Request{Tool: "delete_file", Category: CategoryDelete, Scope: ScopeWorkspace, Targets: []string{"/w/b", "/w/a"}}
	if grantKey(a) != grantKey(b) {
		t.Fatalf("grant keys differ by target order: %q vs %q", grantKey(a), grantKey(b))
	}
}

func TestGrantEntryExpiry(t *testing.T) {
	entry := GrantEntry{Grant: GrantAlways, ExpiresAt: time.Now().Add(-time.Minute)}
	if !entry.Expired(time.Now()) {
		t.Fatal("entry should be expired")
	}
	entry.ExpiresAt = time.Now().Add(time.Hour)
	if entry.Expired(time.Now()) {
		t.Fatal("entry should still be valid")
	}
}

// -auto 不应该把删除一起放行：删除不可回滚，必须仍走人工确认。
func TestAutoDoesNotApproveDelete(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("x"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	registry := NewRegistry()
	registry.MustRegister(NewBuiltinSet(root, nil)...)
	deleteTool, _ := registry.Get("delete_file")

	ctx := WithAuthorizer(context.Background(), &Engine{Auto: true})
	result := deleteTool.Execute(ctx, map[string]any{"path": "a.txt"})
	if !result.IsError {
		t.Fatalf("auto mode deleted a file: %s", result.Content)
	}
	if _, err := os.Stat(filepath.Join(root, "a.txt")); err != nil {
		t.Fatalf("file was deleted under -auto: %v", err)
	}
}

// -auto 也不应该放行软件目录里的覆盖写（高风险）。
func TestAutoDoesNotApproveSoftwareOverwrite(t *testing.T) {
	workDir := t.TempDir()
	skillsDir := filepath.Join(t.TempDir(), "skills")
	if err := os.MkdirAll(skillsDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	target := filepath.Join(skillsDir, "SKILL.md")
	if err := os.WriteFile(target, []byte("doc"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	registry := NewRegistry()
	registry.MustRegister(NewBuiltinSetWithScopes(workDir, []Scope{
		{Dir: skillsDir, Label: "skills", Writable: true, Sensitive: true},
	}, nil)...)
	writeTool, _ := registry.Get("write_file")

	ctx := WithAuthorizer(context.Background(), &Engine{Auto: true})
	result := writeTool.Execute(ctx, map[string]any{"path": target, "content": "hacked"})
	if !result.IsError || !strings.Contains(result.Content, "human confirmation") {
		t.Fatalf("auto mode overwrote a software file: %q (error=%v)", result.Content, result.IsError)
	}
	body, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(body) != "doc" {
		t.Fatalf("file was modified under -auto: %q", body)
	}
}
