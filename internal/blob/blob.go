// Package blob 把过大的内容按 sha256 落到磁盘，供 read_blob 回读。
//
// 目的：工具结果（read 一个大文件、exec 打印一堆日志、MCP 返回长文本）如果原样进
// 上下文，之后每一步都要为它重新付一次 token。这里把原文放进
// `<data-dir>/runs/<runID>/blobs/<sha256>.txt`，窗口里只留头尾和指针。
//
// 内容按哈希去重：同一段输出重复出现时不会写第二份。
package blob

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
)

// idPattern 只接受 64 位小写十六进制，顺带挡掉 ../ 之类的路径穿越。
var idPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Store 是一次 run 的 blob 目录。
type Store struct {
	dir string
}

// New 创建（必要时建立）`<dataDir>/runs/<runID>/blobs`。
func New(dataDir, runID string) (*Store, error) {
	if dataDir == "" || runID == "" {
		return nil, errors.New("blob: dataDir and runID must not be empty")
	}
	dir := filepath.Join(dataDir, "runs", runID, "blobs")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("blob: create %q failed: %w", dir, err)
	}
	return &Store{dir: dir}, nil
}

// Dir 返回 blob 目录。
func (s *Store) Dir() string {
	if s == nil {
		return ""
	}
	return s.dir
}

// Put 写入内容并返回 id；相同内容只写一次。
func (s *Store) Put(content []byte) (string, error) {
	if s == nil {
		return "", errors.New("blob: store is nil")
	}
	sum := sha256.Sum256(content)
	id := hex.EncodeToString(sum[:])
	path := s.path(id)

	if _, err := os.Stat(path); err == nil {
		return id, nil
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, content, 0o644); err != nil {
		return "", fmt.Errorf("blob: write %q failed: %w", tmp, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return "", fmt.Errorf("blob: publish %q failed: %w", path, err)
	}
	return id, nil
}

// Get 按 id 读取内容。
func (s *Store) Get(id string) ([]byte, error) {
	if s == nil {
		return nil, errors.New("blob: store is nil")
	}
	if !ValidID(id) {
		return nil, fmt.Errorf("blob: invalid id %q (want 64 lowercase hex characters)", id)
	}
	data, err := os.ReadFile(s.path(id))
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("blob: id %s not found", id)
	}
	if err != nil {
		return nil, fmt.Errorf("blob: read %s failed: %w", id, err)
	}
	return data, nil
}

// Path 返回 id 对应的文件路径（不校验存在性）。
func (s *Store) Path(id string) string {
	if s == nil || !ValidID(id) {
		return ""
	}
	return s.path(id)
}

func (s *Store) path(id string) string {
	return filepath.Join(s.dir, id+".txt")
}

// ValidID 报告 id 是否形如 sha256 十六进制串。
func ValidID(id string) bool { return idPattern.MatchString(id) }
