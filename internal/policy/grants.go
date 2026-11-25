package policy

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// defaultGrantTTL 是持久授权（always）的默认有效期。
// 永久放行一个路径太危险，到期后必须重新批准。
const defaultGrantTTL = 30 * 24 * time.Hour

// GrantEntry 是一条已授予的授权。
type GrantEntry struct {
	Key       string       `json:"key"`
	Tool      string       `json:"tool"`
	Category  RiskCategory `json:"category"`
	Scope     string       `json:"scope"`
	Targets   []string     `json:"targets,omitempty"`
	Grant     Grant        `json:"grant"`
	GrantedAt time.Time    `json:"granted_at"`
	ExpiresAt time.Time    `json:"expires_at,omitempty"`
}

// Expired 报告授权是否已过期。
func (e GrantEntry) Expired(now time.Time) bool {
	return !e.ExpiresAt.IsZero() && now.After(e.ExpiresAt)
}

type grantFile struct {
	Grants []GrantEntry `json:"grants"`
}

// GrantStore 保存会话级与持久级授权。
//
// - session：本次进程内有效（同一 run 里不再重复问）；
// - always：写进 approvals.json，跨 run 有效，默认 30 天过期，可用 -approvals-revoke 撤销。
type GrantStore struct {
	path string

	mu        sync.Mutex
	session   map[string]GrantEntry
	persisted map[string]GrantEntry
}

// OpenGrantStore 打开（必要时创建）授权文件；path 为空表示只用内存（测试用）。
func OpenGrantStore(path string) (*GrantStore, error) {
	store := &GrantStore{
		path:      path,
		session:   make(map[string]GrantEntry),
		persisted: make(map[string]GrantEntry),
	}
	if path == "" {
		return store, nil
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return store, nil
	}
	if err != nil {
		return nil, fmt.Errorf("tools: read approvals %q failed: %w", path, err)
	}
	var parsed grantFile
	if err := json.Unmarshal(data, &parsed); err != nil {
		return nil, fmt.Errorf("tools: parse approvals %q failed: %w", path, err)
	}
	now := time.Now()
	for _, entry := range parsed.Grants {
		if entry.Key == "" || entry.Expired(now) {
			continue
		}
		store.persisted[entry.Key] = entry
	}
	return store, nil
}

// Path 返回授权文件路径（可能为空）。
func (s *GrantStore) Path() string {
	if s == nil {
		return ""
	}
	return s.path
}

// Lookup 查授权：先看会话，再看持久。
func (s *GrantStore) Lookup(req Request) (GrantEntry, bool) {
	if s == nil {
		return GrantEntry{}, false
	}
	key := grantKey(req)
	s.mu.Lock()
	defer s.mu.Unlock()
	if entry, ok := s.session[key]; ok {
		return entry, true
	}
	if entry, ok := s.persisted[key]; ok && !entry.Expired(time.Now()) {
		return entry, true
	}
	return GrantEntry{}, false
}

// Record 记录一次授权决定；只处理 session / always。
func (s *GrantStore) Record(req Request, decision Decision) error {
	if s == nil || !decision.Allow {
		return nil
	}
	switch decision.Grant {
	case GrantSession:
		s.mu.Lock()
		s.session[grantKey(req)] = newGrantEntry(req, GrantSession, time.Time{})
		s.mu.Unlock()
		return nil
	case GrantAlways:
		entry := newGrantEntry(req, GrantAlways, time.Now().Add(defaultGrantTTL))
		s.mu.Lock()
		s.persisted[entry.Key] = entry
		err := s.saveLocked()
		s.mu.Unlock()
		return err
	default:
		return nil
	}
}

// List 返回所有授权（会话 + 持久），按工具名与目标排序。
func (s *GrantStore) List() []GrantEntry {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]GrantEntry, 0, len(s.session)+len(s.persisted))
	for _, entry := range s.session {
		out = append(out, entry)
	}
	now := time.Now()
	for _, entry := range s.persisted {
		if entry.Expired(now) {
			continue
		}
		out = append(out, entry)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Tool != out[j].Tool {
			return out[i].Tool < out[j].Tool
		}
		return out[i].Key < out[j].Key
	})
	return out
}

// Revoke 撤销授权：key 可以是完整 key、工具名或目标路径。
// 返回撤销条数。
func (s *GrantStore) Revoke(key string) (int, error) {
	if s == nil {
		return 0, nil
	}
	key = strings.TrimSpace(key)
	if key == "" {
		return 0, errors.New("tools: revoke key must not be empty")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	removed := 0
	matches := func(entry GrantEntry) bool {
		if entry.Key == key || entry.Tool == key {
			return true
		}
		for _, target := range entry.Targets {
			if target == key || strings.HasSuffix(target, string(os.PathSeparator)+key) {
				return true
			}
		}
		return false
	}
	for entryKey, entry := range s.session {
		if matches(entry) {
			delete(s.session, entryKey)
			removed++
		}
	}
	for entryKey, entry := range s.persisted {
		if matches(entry) {
			delete(s.persisted, entryKey)
			removed++
		}
	}
	if removed == 0 {
		return 0, nil
	}
	if err := s.saveLocked(); err != nil {
		return removed, err
	}
	return removed, nil
}

func (s *GrantStore) saveLocked() error {
	if s.path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return fmt.Errorf("tools: create approvals directory failed: %w", err)
	}
	entries := make([]GrantEntry, 0, len(s.persisted))
	for _, entry := range s.persisted {
		entries = append(entries, entry)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Key < entries[j].Key })
	data, err := json.MarshalIndent(grantFile{Grants: entries}, "", "  ")
	if err != nil {
		return fmt.Errorf("tools: encode approvals failed: %w", err)
	}
	data = append(data, '\n')

	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return fmt.Errorf("tools: write approvals failed: %w", err)
	}
	if err := os.Rename(tmp, s.path); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("tools: replace approvals failed: %w", err)
	}
	return nil
}

func newGrantEntry(req Request, grant Grant, expires time.Time) GrantEntry {
	targets := append([]string(nil), req.Targets...)
	sort.Strings(targets)
	return GrantEntry{
		Key:       grantKey(req),
		Tool:      req.Tool,
		Category:  req.Category,
		Scope:     req.Scope,
		Targets:   targets,
		Grant:     grant,
		GrantedAt: time.Now(),
		ExpiresAt: expires,
	}
}

// grantKey 把一次请求归一化成授权 key：工具 + 类别 + scope + 排序后的目标。
func grantKey(req Request) string {
	targets := append([]string(nil), req.Targets...)
	sort.Strings(targets)
	return fmt.Sprintf("%s|%s|%s|%s", req.Tool, req.Category, req.Scope, strings.Join(targets, ";"))
}
