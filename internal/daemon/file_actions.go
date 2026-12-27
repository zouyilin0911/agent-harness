package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/zouyilin0911/agent-harness/internal/event"
	"github.com/zouyilin0911/agent-harness/internal/policy"
	"github.com/zouyilin0911/agent-harness/internal/protocol"
	"github.com/zouyilin0911/agent-harness/internal/schema"
	"github.com/zouyilin0911/agent-harness/internal/tools"
)

const (
	maxFileReadBytes = 512 << 10
	maxDiffLines     = 400
)

// fileRead 读取工作区内的文本文件（服务端二次做 Scopes 校验，防目录穿越）。
// 结果对齐 protocol-v1 §5.6：{content, blob_id?, truncated}。
func (s *Server) fileRead(req *protocol.Request) protocol.Response {
	var p struct {
		ThreadID string `json:"thread_id"`
		Path     string `json:"path"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil {
		return protocol.NewError(req.ID, protocol.CodeInvalidRequest, "bad file.read params", nil)
	}
	full, err := s.resolveWorkspacePath(p.Path)
	if err != nil {
		return protocol.NewError(req.ID, protocol.CodeInvalidRequest, "file.read: "+err.Error(), nil)
	}
	// 只读取常规文件并限制读取字节数：避免大文件 OOM、FIFO/设备文件永久阻塞请求。
	data, err := readRegularFileLimited(full, maxFileReadBytes+1)
	if err != nil {
		return protocol.NewError(req.ID, protocol.CodeInvalidRequest, "file.read: "+err.Error(), nil)
	}
	truncated := len(data) > maxFileReadBytes
	if truncated {
		data = data[:maxFileReadBytes]
	}
	return protocol.NewResult(req.ID, map[string]any{
		"content":   string(data),
		"truncated": truncated,
	})
}

// readRegularFileLimited 打开并二次校验文件类型，最多读 limit 字节。
func readRegularFileLimited(full string, limit int64) ([]byte, error) {
	f, err := os.Open(full)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular file")
	}
	return io.ReadAll(io.LimitReader(f, limit))
}

type fileDiffHunk struct {
	Header string   `json:"header,omitempty"`
	Lines  []string `json:"lines"`
}

type fileDiffResult struct {
	Path      string         `json:"path"`
	Additions int            `json:"additions"`
	Deletions int            `json:"deletions"`
	Hunks     []fileDiffHunk `json:"hunks"`
	Truncated bool           `json:"truncated"`
}

// fileDiff 返回工作区文件的 unified diff（git 仓库内用 git diff；
// 未跟踪文件按空文件对比，便于前端查看新增内容）。
func (s *Server) fileDiff(req *protocol.Request) protocol.Response {
	var p struct {
		ThreadID string `json:"thread_id"`
		Path     string `json:"path"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil {
		return protocol.NewError(req.ID, protocol.CodeInvalidRequest, "bad file.diff params", nil)
	}
	full, err := s.resolveWorkspacePath(p.Path)
	if err != nil {
		return protocol.NewError(req.ID, protocol.CodeInvalidRequest, "file.diff: "+err.Error(), nil)
	}
	info, err := os.Stat(full)
	if err != nil || info.IsDir() {
		return protocol.NewError(req.ID, protocol.CodeInvalidRequest, "file.diff: not a readable file: "+p.Path, nil)
	}
	workDir := s.cfg.WorkDir
	if strings.TrimSpace(workDir) == "" {
		workDir = "."
	}
	rel, err := filepath.Rel(workDir, full)
	if err != nil || strings.HasPrefix(rel, "..") {
		return protocol.NewError(req.ID, protocol.CodeInvalidRequest, "file.diff: path outside workspace", nil)
	}
	rel = filepath.ToSlash(rel)

	var out []byte
	if gitTracked(workDir, rel) {
		// 以 HEAD 为基线可同时覆盖已暂存与未暂存的改动；初始仓库无 HEAD 时退回 index。
		out, err = exec.Command("git", "-C", workDir, "diff", "HEAD", "--no-ext-diff", "--unified=3", "--", rel).Output()
		if err != nil {
			out, err = exec.Command("git", "-C", workDir, "diff", "--cached", "--no-ext-diff", "--unified=3", "--", rel).Output()
		}
		if err != nil {
			return protocol.NewResult(req.ID, fileDiffResult{Path: rel, Hunks: []fileDiffHunk{}})
		}
	} else {
		// 未跟踪的新文件：按空文件对比，直接生成新增 hunk（并真正截断行数）。
		data, rerr := readRegularFileLimited(full, maxFileReadBytes+1)
		if rerr == nil && len(data) > 0 {
			lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
			truncated := len(data) > maxFileReadBytes || len(lines) > maxDiffLines
			if len(lines) > maxDiffLines {
				lines = lines[:maxDiffLines]
			}
			pretty := make([]string, 0, len(lines))
			for _, line := range lines {
				pretty = append(pretty, "+"+line)
			}
			return protocol.NewResult(req.ID, fileDiffResult{
				Path: rel, Additions: len(pretty), Truncated: truncated,
				Hunks: []fileDiffHunk{{Header: "@@ -0,0 +1," + strconv.Itoa(len(pretty)) + " @@", Lines: pretty}},
			})
		}
		return protocol.NewResult(req.ID, fileDiffResult{Path: rel, Hunks: []fileDiffHunk{}})
	}
	hunks, add, del, truncated := parseUnifiedDiff(string(out), maxFileReadBytes)
	return protocol.NewResult(req.ID, fileDiffResult{
		Path: rel, Additions: add, Deletions: del, Hunks: hunks, Truncated: truncated,
	})
}

// gitIsRepo / gitTracked 判定工作区是否处于 git 仓库，以及文件是否被 git 跟踪。
func gitIsRepo(workDir string) bool {
	return exec.Command("git", "-C", workDir, "rev-parse", "--is-inside-work-tree").Run() == nil
}

func gitTracked(workDir, rel string) bool {
	return exec.Command("git", "-C", workDir, "ls-files", "--error-unmatch", "--", rel).Run() == nil
}

// fileAction 处理前端文件面板的 revert / delete 意图。
// 遵守 protocol-v1 §5.6 安全边界：路径过 Scopes，操作按 AssessFile 判定——安全动作直接执行，
// 需人工确认的动作走与 RealRunner 同口径的 policy.Engine（经 ApprovalBroker 反向请求，
// 审批通过后才落盘），决策与结果经 approval.decision / file.tree.changed 推送。
func (s *Server) fileAction(req *protocol.Request) protocol.Response {
	var p struct {
		ThreadID string `json:"thread_id"`
		TurnID   string `json:"turn_id"`
		Path     string `json:"path"`
		Action   string `json:"action"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil {
		return protocol.NewError(req.ID, protocol.CodeInvalidRequest, "bad file.action params", nil)
	}
	if p.Action != "revert" && p.Action != "delete" {
		return protocol.NewError(req.ID, protocol.CodeInvalidRequest, "file.action: unsupported action", nil)
	}
	if s.store.GetThread(p.ThreadID) == nil {
		return protocol.NewError(req.ID, protocol.CodeInvalidRequest, "file.action: unknown thread", nil)
	}
	full, err := s.resolveWorkspacePath(p.Path)
	if err != nil {
		return protocol.NewError(req.ID, protocol.CodeInvalidRequest, "file.action: "+err.Error(), nil)
	}
	info, err := os.Stat(full)
	if err != nil || info.IsDir() {
		return protocol.NewError(req.ID, protocol.CodeInvalidRequest, "file.action: not a file: "+p.Path, nil)
	}

	scope, err := tools.NewScopes(s.cfg.WorkDir)
	if err != nil {
		return protocol.NewError(req.ID, protocol.CodeInternal, "file.action: bad work dir", nil)
	}
	_, matched, err := scope.Resolve(p.Path)
	if err != nil {
		return protocol.NewError(req.ID, protocol.CodeInvalidRequest, "file.action: "+err.Error(), nil)
	}
	var assessment policy.Assessment
	if p.Action == "delete" {
		assessment = policy.AssessFile("delete", matched.Target(), policy.CategoryDelete,
			[]string{full}, false, "delete file "+p.Path)
	} else {
		assessment = policy.AssessFile("write", matched.Target(), policy.CategoryOverwrite,
			[]string{full}, true, "revert file "+p.Path)
	}
	if assessment.Verdict == policy.VerdictDenied {
		return protocol.NewError(req.ID, protocol.CodeInvalidRequest, "file.action: "+assessment.Reason, nil)
	}

	execute := func() {
		if p.Action == "delete" {
			if err := os.Remove(full); err != nil {
				s.notifyThread(p.ThreadID, "file.tree.changed", map[string]any{
					"thread_id": p.ThreadID, "path": p.Path, "error": err.Error(),
				})
				return
			}
		} else {
			workDir := s.cfg.WorkDir
			if strings.TrimSpace(workDir) == "" {
				workDir = "."
			}
			rel, rerr := filepath.Rel(workDir, full)
			if rerr != nil {
				return
			}
			rel = filepath.ToSlash(rel)
			if !gitIsRepo(workDir) {
				s.notifyThread(p.ThreadID, "file.tree.changed", map[string]any{
					"thread_id": p.ThreadID, "path": p.Path, "error": "not a git repository",
				})
				return
			}
			if gitTracked(workDir, rel) {
				// 恢复 HEAD 版本（而非 index），与前端「撤销改动」文案一致。
				if out, cerr := exec.Command("git", "-C", workDir, "checkout", "HEAD", "--", rel).CombinedOutput(); cerr != nil {
					s.notifyThread(p.ThreadID, "file.tree.changed", map[string]any{
						"thread_id": p.ThreadID, "path": p.Path, "error": strings.TrimSpace(string(out)),
					})
					return
				}
			} else {
				// 未跟踪的新增文件：撤销改动即移除该文件。
				if err := os.Remove(full); err != nil {
					s.notifyThread(p.ThreadID, "file.tree.changed", map[string]any{
						"thread_id": p.ThreadID, "path": p.Path, "error": err.Error(),
					})
					return
				}
			}
		}
		s.notifyThread(p.ThreadID, "file.tree.changed", map[string]any{
			"thread_id": p.ThreadID, "path": p.Path, "action": p.Action,
		})
	}

	if !assessment.NeedsApproval() {
		// 与内置写工具同口径：AssessFile 判为安全的动作不弹审批，但决策仍落审计。
		s.auditPolicyDecision(p.ThreadID, p.TurnID, policy.AuditEvent{
			Tool: assessment.Risk.Tool, Category: assessment.Risk.Category,
			Level: assessment.Risk.Level, Scope: assessment.Risk.Scope,
			Targets: assessment.Risk.Targets, Summary: assessment.Risk.Summary,
			Allow: true, DecidedBy: "policy", Reason: assessment.Reason,
		})
		go execute()
		return protocol.NewResult(req.ID, map[string]any{"accepted": true, "path": p.Path, "action": p.Action})
	}

	go func() {
		decision, err := s.fileAuthEngine(p.ThreadID, p.TurnID).Authorize(context.Background(),
			policy.NewRequest(assessment, assessment.Risk.Summary))
		if err != nil || !decision.Allow {
			return // broker.Resolve 已推 approval.decision
		}
		execute()
	}()

	return protocol.NewResult(req.ID, map[string]any{"accepted": true, "path": p.Path, "action": p.Action})
}

// fileAuthEngine 构造与 RealRunner 同口径的 daemon 决策链：
// 规则/已授权先判定，需人工时经 ApprovalBroker 发反向请求，所有决策落 calls.jsonl 审计。
func (s *Server) fileAuthEngine(threadID, turnID string) *policy.Engine {
	remote := s.broker.Authorizer(threadID, turnID)
	return &policy.Engine{
		Ask: func(preq policy.Request) policy.Decision {
			d, err := remote.Authorize(context.Background(), preq)
			if err != nil {
				return policy.Decision{Allow: false, Reason: err.Error(), DecidedBy: "system"}
			}
			return d
		},
		Audit: func(ev policy.AuditEvent) {
			s.auditPolicyDecision(threadID, turnID, ev)
		},
	}
}

// auditPolicyDecision 把 file.action 的授权决策写入 calls.jsonl，与 turn 内工具审批同事实源。
func (s *Server) auditPolicyDecision(threadID, turnID string, ev policy.AuditEvent) {
	path := s.insight.callsPath
	if path == "" {
		return
	}
	sink, err := event.NewCallLogSinkWithThread(path, threadID)
	if err != nil {
		return
	}
	defer sink.Close()
	_ = sink.Emit(schema.Event{
		RunID:   turnID,
		AgentID: "main",
		Kind:    schema.KindApprovalDecision,
		Time:    time.Now().UTC(),
		Data:    schema.MarshalData(ev),
	})
}

// resolveWorkspacePath 统一解析相对/绝对路径并做 Scopes 越界校验。
func (s *Server) resolveWorkspacePath(path string) (string, error) {
	workDir := s.cfg.WorkDir
	if strings.TrimSpace(workDir) == "" {
		workDir = "."
	}
	scopes, err := tools.NewScopes(workDir)
	if err != nil {
		return "", err
	}
	rel := strings.TrimSpace(path)
	if rel == "" {
		rel = "."
	}
	full, _, err := scopes.Resolve(rel)
	return full, err
}

// parseUnifiedDiff 把 git diff 输出解析成前端 FileDiff 形状，并统计增删行。
func parseUnifiedDiff(raw string, limit int) ([]fileDiffHunk, int, int, bool) {
	lines := strings.Split(strings.TrimSuffix(raw, "\n"), "\n")
	hunks := make([]fileDiffHunk, 0)
	add, del := 0, 0
	truncated := false
	var cur *fileDiffHunk
	used := 0
	for _, line := range lines {
		if len(line) == 0 {
			continue
		}
		if strings.HasPrefix(line, "@@ ") {
			if cur != nil {
				hunks = append(hunks, *cur)
			}
			cur = &fileDiffHunk{Header: line, Lines: []string{}}
			continue
		}
		if strings.HasPrefix(line, "diff --git ") || strings.HasPrefix(line, "index ") ||
			strings.HasPrefix(line, "--- ") || strings.HasPrefix(line, "+++ ") ||
			strings.HasPrefix(line, "new file mode") || strings.HasPrefix(line, "deleted file mode") {
			continue
		}
		if cur == nil {
			continue
		}
		if used+len(line) > limit {
			truncated = true
			break
		}
		used += len(line)
		cur.Lines = append(cur.Lines, line)
		switch line[0] {
		case '+':
			add++
		case '-':
			del++
		}
	}
	if cur != nil {
		hunks = append(hunks, *cur)
	}
	return hunks, add, del, truncated
}
