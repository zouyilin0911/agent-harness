// 本文件实现长期记忆的派生索引：可删除、可重建，永远不是真源。
//
// 目录约定 var/index/（由 -data-dir 决定前缀）：
//
//	manifest.json  ← 每个 MD 文件的 stat + sha256，增量重建依据
//	postings.json  ← token → docID 倒排（FTS5 的零依赖等价物）
//	vectors.json   ← 64 维哈希词向量，向量召回预留
//
// 为什么不用 sqlite-vec / FTS5 扩展：当前 go.mod 零第三方依赖，CGO 在目标环境不可用。
// 这里用纯 Go 的倒排 + 哈希向量覆盖「按内容找回文件」这一唯一需求；若以后换 FTS5，
// 只需替换 Index 的内部实现，Search 的接口不变。
package memory

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	manifestName = "manifest.json"
	postingsName = "postings.json"
	vectorsName  = "vectors.json"
	vectorDim    = 64
)

// IndexStats 描述一次索引动作的结果。
type IndexStats struct {
	Scanned   int  `json:"scanned"`
	Added     int  `json:"added"`
	Updated   int  `json:"updated"`
	Unchanged int  `json:"unchanged"`
	Removed   int  `json:"removed"`
	Forced    bool `json:"forced"`
}

// Hit 是一次召回结果。
type Hit struct {
	Subject string   `json:"subject"`
	Kind    FactKind `json:"kind"`
	Path    string   `json:"path"`
	Score   float64  `json:"score"`
	Snippet string   `json:"snippet"`
}

// fileEntry.Path 是相对 memory root 的 POSIX 路径（如 user/foo.md）。
// 用相对路径而非绝对路径，是为了让 Windows（F:\...）与 WSL（/mnt/f/...）
// 共用同一份 F 盘索引时不会互相误判成"文件全部被删除并新增"。
type fileEntry struct {
	Path    string `json:"path"`
	Size    int64  `json:"size"`
	ModUnix int64  `json:"mod_unix"`
	SHA256  string `json:"sha256"`
}

type manifest struct {
	Version int         `json:"version"`
	Files   []fileEntry `json:"files"`
}

type docEntry struct {
	ID      int      `json:"id"`
	Subject string   `json:"subject"`
	Kind    FactKind `json:"kind"`
	Path    string   `json:"path"`
	Body    string   `json:"body"`
}

type indexData struct {
	Version int              `json:"version"`
	Docs    []docEntry       `json:"docs"`
	Posting map[string][]int `json:"postings"` // token → docIDs
}

// Index 管理 var/index/ 下的派生索引。
type Index struct {
	dir      string
	factRoot string
}

// NewIndex 打开索引目录（不存在时创建）。
func NewIndex(dataDir, factRoot string) (*Index, error) {
	if strings.TrimSpace(dataDir) == "" || strings.TrimSpace(factRoot) == "" {
		return nil, errors.New("memory: index requires data-dir and fact root")
	}
	dir := filepath.Join(dataDir, "index")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("memory: create index dir failed: %w", err)
	}
	return &Index{dir: dir, factRoot: factRoot}, nil
}

// Dir 返回索引目录。
func (idx *Index) Dir() string { return idx.dir }

// Rebuild 重建派生索引。未变化的 MD 文件不重复解析；force=true 时全量重建。
func (idx *Index) Rebuild(ctx context.Context, force bool) (IndexStats, error) {
	stats := IndexStats{Forced: force}
	store, err := NewFactStore(idx.factRoot)
	if err != nil {
		return stats, err
	}
	old := readManifest(filepath.Join(idx.dir, manifestName))
	oldByPath := make(map[string]fileEntry, len(old.Files))
	for _, e := range old.Files {
		oldByPath[e.Path] = e
	}

	current := make([]fileEntry, 0)
	type parsed struct {
		entry fileEntry
		fact  Fact
	}
	parsedDocs := make([]parsed, 0)
	for _, kind := range []FactKind{FactUser, FactProject} {
		facts, err := store.List(ctx, kind)
		if err != nil {
			return stats, err
		}
		for _, f := range facts {
			info, err := os.Stat(f.Path)
			if err != nil {
				continue
			}
			sum, err := fileSHA256(f.Path)
			if err != nil {
				return stats, err
			}
			rel, err := filepath.Rel(idx.factRoot, f.Path)
			if err != nil {
				return stats, fmt.Errorf("memory: relative path failed: %w", err)
			}
			rel = filepath.ToSlash(rel)
			entry := fileEntry{Path: rel, Size: info.Size(), ModUnix: info.ModTime().Unix(), SHA256: sum}
			current = append(current, entry)
			prev, ok := oldByPath[rel]
			if !force && ok && prev.SHA256 == sum && prev.Size == entry.Size {
				stats.Unchanged++
			} else {
				if ok {
					stats.Updated++
				} else {
					stats.Added++
				}
			}
			parsedDocs = append(parsedDocs, parsed{entry: entry, fact: f})
		}
	}
	for path := range oldByPath {
		found := false
		for _, e := range current {
			if e.Path == path {
				found = true
				break
			}
		}
		if !found {
			stats.Removed++
		}
	}

	// 全部未变化且索引文件齐全 → 直接返回，不重写派生文件。
	if stats.Added == 0 && stats.Updated == 0 && stats.Removed == 0 && indexFilesExist(idx.dir) {
		stats.Scanned = len(current)
		return stats, nil
	}

	sort.Slice(parsedDocs, func(i, j int) bool { return parsedDocs[i].entry.Path < parsedDocs[j].entry.Path })
	data := indexData{
		Version: 1,
		Docs:    make([]docEntry, 0, len(parsedDocs)),
		Posting: make(map[string][]int),
	}
	vectors := make(map[int][]float64)
	for i, item := range parsedDocs {
		data.Docs = append(data.Docs, docEntry{
			ID: i, Subject: item.fact.Subject, Kind: item.fact.KindFromPath(),
			Path: item.entry.Path, Body: item.fact.Body,
		})
		tokens := tokenize(item.fact.Subject + " " + strings.Join(item.fact.Tags, " ") + " " + item.fact.Body)
		seen := make(map[string]bool)
		for _, tok := range tokens {
			if seen[tok] {
				continue
			}
			seen[tok] = true
			data.Posting[tok] = append(data.Posting[tok], i)
		}
		vectors[i] = hashVector(tokens)
	}
	if err := writeJSON(filepath.Join(idx.dir, postingsName), data); err != nil {
		return stats, err
	}
	if err := writeJSON(filepath.Join(idx.dir, vectorsName), vectors); err != nil {
		return stats, err
	}
	next := manifest{Version: 1, Files: current}
	if err := writeJSON(filepath.Join(idx.dir, manifestName), next); err != nil {
		return stats, err
	}
	stats.Scanned = len(current)
	return stats, nil
}

// KindFromPath 从文件路径反推事实类别（List 时未直接带类别，这里补上）。
func (f Fact) KindFromPath() FactKind {
	dir := filepath.Base(filepath.Dir(f.Path))
	if dir == string(FactUser) {
		return FactUser
	}
	if dir == string(FactProject) {
		return FactProject
	}
	return ""
}

// Recall 按查询词召回事实，倒排打分 + 向量余弦混合排序。
func (idx *Index) Recall(ctx context.Context, query string, k int) ([]Hit, error) {
	if k <= 0 {
		k = 5
	}
	data, err := readIndex(filepath.Join(idx.dir, postingsName))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	tokens := tokenize(query)
	if len(tokens) == 0 {
		return nil, nil
	}
	scores := make(map[int]float64)
	for _, tok := range tokens {
		ids := data.Posting[tok]
		if len(ids) == 0 {
			continue
		}
		idf := math.Log(1 + float64(len(data.Docs))/float64(len(ids)+1))
		for _, id := range ids {
			scores[id] += idf
		}
	}
	vectors, err := readVectors(filepath.Join(idx.dir, vectorsName))
	if err != nil {
		return nil, err
	}
	qv := hashVector(tokens)
	for id, vec := range vectors {
		if sim := cosine(qv, vec); sim > 0 {
			scores[id] += sim * 2
		}
	}
	ids := make([]int, 0, len(scores))
	for id := range scores {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		if scores[ids[i]] == scores[ids[j]] {
			return ids[i] < ids[j]
		}
		return scores[ids[i]] > scores[ids[j]]
	})
	if len(ids) > k {
		ids = ids[:k]
	}
	hits := make([]Hit, 0, len(ids))
	for _, id := range ids {
		if id < 0 || id >= len(data.Docs) {
			continue
		}
		doc := data.Docs[id]
		// 索引里存相对路径以保证跨平台身份一致；展示时拼成当前平台的绝对路径。
		displayPath := doc.Path
		if !filepath.IsAbs(displayPath) {
			displayPath = filepath.Join(idx.factRoot, filepath.FromSlash(displayPath))
		}
		hits = append(hits, Hit{
			Subject: doc.Subject, Kind: doc.Kind, Path: displayPath,
			Score: scores[id], Snippet: snippet(doc.Body, tokens, 160),
		})
	}
	return hits, nil
}

// tokenize 中英混排分词：英文/数字按词，中文按单字 + 相邻 bigram。
func tokenize(text string) []string {
	var out []string
	var word strings.Builder
	flush := func() {
		if word.Len() > 0 {
			out = append(out, strings.ToLower(word.String()))
			word.Reset()
		}
	}
	runes := []rune(text)
	for i, r := range runes {
		switch {
		case unicode.IsLetter(r) && r < 128, unicode.IsDigit(r), r == '_':
			word.WriteRune(r)
		default:
			flush()
		}
		if unicode.Is(unicode.Han, r) {
			out = append(out, string(r))
			if i+1 < len(runes) && unicode.Is(unicode.Han, runes[i+1]) {
				out = append(out, string(r)+string(runes[i+1]))
			}
		}
	}
	flush()
	return out
}

func hashVector(tokens []string) []float64 {
	vec := make([]float64, vectorDim)
	for _, tok := range tokens {
		h := fnv.New32a()
		h.Write([]byte(tok))
		idx := int(h.Sum32() % vectorDim)
		vec[idx]++
	}
	return vec
}

func cosine(a, b []float64) float64 {
	var dot, na, nb float64
	for i := range a {
		dot += a[i] * b[i]
		na += a[i] * a[i]
		if i < len(b) {
			nb += b[i] * b[i]
		}
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / math.Sqrt(na*nb)
}

func snippet(body string, tokens []string, max int) string {
	text := strings.Join(strings.Fields(body), " ")
	if len(text) <= max {
		return text
	}
	for _, tok := range tokens {
		if pos := strings.Index(strings.ToLower(text), strings.ToLower(tok)); pos >= 0 {
			start := pos - max/3
			if start < 0 {
				start = 0
			}
			return cutUTF8(text, start, start+max)
		}
	}
	return cutUTF8(text, 0, max)
}

// cutUTF8 按字节区间截取，但把边界对齐到 rune 起始位置，
// 避免中文摘要被切成半个字符（终端显示为 �）。
func cutUTF8(s string, start, end int) string {
	if start < 0 {
		start = 0
	}
	if end > len(s) {
		end = len(s)
	}
	if start > end {
		start = end
	}
	for start > 0 && !utf8.RuneStart(s[start]) {
		start--
	}
	for end < len(s) && !utf8.RuneStart(s[end]) {
		end++
	}
	return s[start:end]
}

func fileSHA256(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("memory: hash %s failed: %w", path, err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

func readManifest(path string) manifest {
	var m manifest
	data, err := os.ReadFile(path)
	if err == nil && json.Unmarshal(data, &m) == nil {
		return m
	}
	return manifest{Version: 1}
}

func readIndex(path string) (indexData, error) {
	var data indexData
	raw, err := os.ReadFile(path)
	if err != nil {
		return data, err
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		return data, fmt.Errorf("memory: parse index failed: %w", err)
	}
	return data, nil
}

func readVectors(path string) (map[int][]float64, error) {
	var out map[int][]float64
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[int][]float64{}, nil
		}
		return nil, fmt.Errorf("memory: read vectors failed: %w", err)
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("memory: parse vectors failed: %w", err)
	}
	return out, nil
}

func indexFilesExist(dir string) bool {
	for _, name := range []string{manifestName, postingsName, vectorsName} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			return false
		}
	}
	return true
}

func writeJSON(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return fmt.Errorf("memory: encode %s failed: %w", path, err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return fmt.Errorf("memory: write %s failed: %w", tmp, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("memory: replace %s failed: %w", path, err)
	}
	return nil
}
