package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/zouyilin0911/agent-harness/internal/policy"
)

// resolveApprovalsPath 返回持久授权文件路径：
// $AI_AGENT_HOME/approvals.json，否则 ~/.ai_agent/approvals.json。
func resolveApprovalsPath() (string, error) {
	if home := strings.TrimSpace(os.Getenv("AI_AGENT_HOME")); home != "" {
		abs, err := filepath.Abs(home)
		if err != nil {
			return "", fmt.Errorf("resolve AI_AGENT_HOME failed: %w", err)
		}
		return filepath.Join(abs, "approvals.json"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve user home failed: %w", err)
	}
	return filepath.Join(home, ".ai_agent", "approvals.json"), nil
}

// runApprovalsCommand 处理 -approvals-list / -approvals-revoke 并返回退出码。
func runApprovalsCommand(list bool, revoke, path string) int {
	store, err := policy.OpenGrantStore(path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "open approvals failed: %v\n", err)
		return 1
	}

	if revoke != "" {
		count, err := store.Revoke(revoke)
		if err != nil {
			fmt.Fprintf(os.Stderr, "revoke failed: %v\n", err)
			return 1
		}
		if count == 0 {
			fmt.Fprintf(os.Stderr, "no approval matched %q (try -approvals-list)\n", revoke)
			return 1
		}
		fmt.Printf("revoked %d approval(s) matching %q\n", count, revoke)
		return 0
	}

	entries := store.List()
	if len(entries) == 0 {
		fmt.Println("no approvals granted yet")
		fmt.Printf("store: %s\n", path)
		return 0
	}
	fmt.Printf("approvals  %s\n", path)
	for _, entry := range entries {
		expiry := "session"
		if entry.Grant == policy.GrantAlways {
			if entry.ExpiresAt.IsZero() {
				expiry = "always"
			} else {
				expiry = "until " + entry.ExpiresAt.Format("2006-01-02")
			}
		}
		targets := strings.Join(entry.Targets, ", ")
		if targets == "" {
			targets = "(no target)"
		}
		fmt.Printf("  %-14s %-12s %-10s %-22s %s\n",
			entry.Tool, entry.Category, entry.Scope, expiry, targets)
	}
	fmt.Printf("\nrevoke with -approvals-revoke <key|tool|target> (granted at: %s)\n",
		entries[0].GrantedAt.Format(time.RFC3339))
	return 0
}
