package policy

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeRules(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "policy.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write rules: %v", err)
	}
	return path
}

func TestLoadRulesParsesEffects(t *testing.T) {
	path := writeRules(t, `{"rules":[
		{"tool":"delete","effect":"deny"},
		{"category":"network","effect":"allow"},
		{"scope":"workspace","effect":"ask"}
	]}`)
	rules, err := LoadRules(path)
	if err != nil {
		t.Fatalf("LoadRules: %v", err)
	}
	if len(rules) != 3 {
		t.Fatalf("rules = %+v, want 3", rules)
	}
	if rules[0].Tool != "delete" || rules[0].Effect != EffectDeny {
		t.Fatalf("rule 0 = %+v", rules[0])
	}
	if rules[1].Category != CategoryNetwork || rules[1].Effect != EffectAllow {
		t.Fatalf("rule 1 = %+v", rules[1])
	}
	if rules[2].Scope != ScopeWorkspace || rules[2].Effect != EffectAsk {
		t.Fatalf("rule 2 = %+v", rules[2])
	}
}

func TestLoadRulesMissingFileIsNotAnError(t *testing.T) {
	rules, err := LoadRules(filepath.Join(t.TempDir(), "nope.json"))
	if err != nil || rules != nil {
		t.Fatalf("missing file: rules=%v err=%v", rules, err)
	}
	if rules, err := LoadRules(""); err != nil || rules != nil {
		t.Fatalf("empty path: rules=%v err=%v", rules, err)
	}
}

func TestLoadRulesRejectsBadInput(t *testing.T) {
	cases := map[string]string{
		"bad effect":  `{"rules":[{"tool":"delete","effect":"maybe"}]}`,
		"bad json":    `{"rules":`,
		"wrong shape": `{"rules":"nope"}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := LoadRules(writeRules(t, body)); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestEngineDenyRuleWinsOverAsk(t *testing.T) {
	rules, err := LoadRules(writeRules(t, `{"rules":[{"category":"delete","effect":"deny"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	asked := false
	engine := &Engine{
		Rules: rules,
		Ask: func(Request) Decision {
			asked = true
			return Decision{Allow: true, Grant: GrantOnce, DecidedBy: "human"}
		},
	}
	decision, _ := engine.Authorize(context.Background(), Request{
		Tool: "delete", Category: CategoryDelete, Level: RiskMedium, Scope: ScopeWorkspace,
	})
	if decision.Allow || decision.DecidedBy != "policy" {
		t.Fatalf("decision = %+v, want policy deny", decision)
	}
	if asked {
		t.Fatal("deny rule must short-circuit the human channel")
	}
}

func TestEngineNetworkAllowRule(t *testing.T) {
	rules, err := LoadRules(writeRules(t, `{"rules":[{"category":"network","effect":"allow"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	engine := &Engine{Rules: rules}
	decision, _ := engine.Authorize(context.Background(), Request{
		Tool: "exec", Category: CategoryNetwork, Level: RiskHigh, Scope: ScopeWorkspace,
	})
	if !decision.Allow || decision.DecidedBy != "policy" {
		t.Fatalf("decision = %+v, want policy allow", decision)
	}
}

func TestAssessNetwork(t *testing.T) {
	assessment := AssessNetwork(ScopeWorkspace, "git clone https://example.com/x")
	if assessment.Verdict != VerdictNeedsApproval {
		t.Fatalf("verdict = %v", assessment.Verdict)
	}
	if assessment.Risk.Category != CategoryNetwork || assessment.Risk.Level != RiskHigh || assessment.Risk.Reversible {
		t.Fatalf("risk = %+v", assessment.Risk)
	}
	if !strings.Contains(assessment.Risk.Summary, "git clone") {
		t.Fatalf("summary = %q", assessment.Risk.Summary)
	}
}
