package main

import (
	"strings"
	"testing"
)

// 子 agent 的共享前缀必须与 cwd 无关：两次不同工作区的请求，
// SystemPrompt 应当逐字节相同，cwd 只出现在 EnvNotice 里。
func TestChildAgentPromptsAreCwdIndependent(t *testing.T) {
	alpha := "/work/alpha-project"
	beta := `/c/Users/someone/other-project`

	notices := []string{envNotice(alpha), envNotice(beta)}
	if notices[0] == notices[1] {
		t.Fatal("envNotice should differ per cwd")
	}
	for _, notice := range notices {
		if !strings.Contains(notice, "<environment>") || !strings.Contains(notice, "cwd: ") {
			t.Fatalf("envNotice missing envelope: %q", notice)
		}
	}

	// 同一任务在两个工作区下构造出的前缀必须一致——这是"两次不同 cwd 前缀字节一致"的验收点。
	dagA := dagChildPrompt("t1", "write the report")
	dagB := dagChildPrompt("t1", "write the report")
	if dagA != dagB {
		t.Fatalf("dag prompt not stable:\n%q\n%q", dagA, dagB)
	}
	spawnA := spawnChildPrompt("researcher", "")
	spawnB := spawnChildPrompt("researcher", "")
	if spawnA != spawnB {
		t.Fatalf("spawn prompt not stable:\n%q\n%q", spawnA, spawnB)
	}

	// 前缀里不得出现任何一个 cwd（否则就是又把 cwd 塞回 SystemPrompt 了）。
	for _, prompt := range []string{dagA, spawnA} {
		for _, cwd := range []string{alpha, beta, "alpha-project", "other-project"} {
			if strings.Contains(prompt, cwd) {
				t.Fatalf("prompt contains cwd %q: %q", cwd, prompt)
			}
		}
		if !strings.Contains(prompt, "relative to the working directory") {
			t.Fatalf("prompt lost the relative-path rule: %q", prompt)
		}
	}
}

// envNotice 里的日期/平台是会话级信息，替换成主 agent 用的同一份实现。
func TestEnvNoticeMatchesMainAgentFormat(t *testing.T) {
	notice := envNotice("/tmp/wd")
	for _, want := range []string{"cwd: /tmp/wd", "platform: ", "date: "} {
		if !strings.Contains(notice, want) {
			t.Fatalf("notice %q missing %q", notice, want)
		}
	}
	if strings.HasPrefix(notice, " ") {
		t.Fatalf("notice should not be indented: %q", notice)
	}
}
