package mcp

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	// maxServerFiles / maxServerBytes 限制单个服务器的伴随文件量（防止把一个仓库塞进来）。
	maxServerFiles = 200
	maxServerBytes = 16 << 20
)

// InstallResult 描述一次安装结果；Err 非空表示这一个失败（批量导入时其余照常安装）。
type InstallResult struct {
	Name         string
	Dir          string
	Command      string
	Args         []string
	Description  string
	Enabled      bool
	Replaced     bool
	Files        []string
	CommandFound bool
	Err          error
}

// Install 把 source 安装到 home 下：
//   - 目录里有 server.json → 装这一个（伴随文件一起复制）；
//   - 目录里有多个含 server.json 的子目录 → 逐个安装（文件夹导入）；
//   - 单个 .json 文件 → 当作 server.json 安装，不带伴随文件。
func Install(home, source string, force bool) ([]InstallResult, error) {
	root := ServersDir(home)
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, fmt.Errorf("mcp: create servers directory failed: %w", err)
	}

	info, err := os.Stat(source)
	if err != nil {
		return nil, fmt.Errorf("mcp: stat source %q failed: %w", source, err)
	}

	if !info.IsDir() {
		if !strings.EqualFold(filepath.Ext(source), ".json") {
			return nil, fmt.Errorf("mcp: %q is not a .json config file or a directory", source)
		}
		data, err := os.ReadFile(source)
		if err != nil {
			return nil, fmt.Errorf("mcp: read %q failed: %w", source, err)
		}
		result, err := installOne(root, data, "", source, force)
		if err != nil {
			return nil, err
		}
		return []InstallResult{result}, nil
	}

	dirs, err := findServerDirs(source)
	if err != nil {
		return nil, err
	}
	if len(dirs) == 0 {
		return nil, fmt.Errorf("mcp: no server.json found under %q", source)
	}
	if len(dirs) == 1 {
		data, err := os.ReadFile(filepath.Join(dirs[0], manifestFile))
		if err != nil {
			return nil, fmt.Errorf("mcp: read %q failed: %w", filepath.Join(dirs[0], manifestFile), err)
		}
		result, err := installOne(root, data, dirs[0], source, force)
		if err != nil {
			return nil, err
		}
		return []InstallResult{result}, nil
	}

	results := make([]InstallResult, 0, len(dirs))
	for _, dir := range dirs {
		data, err := os.ReadFile(filepath.Join(dir, manifestFile))
		if err != nil {
			results = append(results, InstallResult{Dir: dir, Err: err})
			continue
		}
		result, err := installOne(root, data, dir, source, force)
		if err != nil {
			results = append(results, InstallResult{Dir: dir, Err: err})
			continue
		}
		results = append(results, result)
	}
	return results, nil
}

// Add 从一段内联 JSON 注册服务器（npx/uvx 这类没有本地文件的服务器走这里）。
func Add(home, raw string, force bool) (InstallResult, error) {
	root := ServersDir(home)
	if err := os.MkdirAll(root, 0o755); err != nil {
		return InstallResult{}, fmt.Errorf("mcp: create servers directory failed: %w", err)
	}
	if strings.TrimSpace(raw) == "" {
		return InstallResult{}, errors.New("mcp: config json must not be empty")
	}
	return installOne(root, []byte(raw), "", "inline", force)
}

// Remove 卸载 home 下名为 name 的服务器。
func Remove(home, name string) (string, error) {
	if !namePattern.MatchString(name) {
		return "", fmt.Errorf("mcp: name %q does not match %s", name, namePattern.String())
	}
	target := filepath.Join(ServersDir(home), name)
	if _, err := os.Stat(filepath.Join(target, manifestFile)); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("mcp: %q is not installed in %s", name, ServersDir(home))
		}
		return "", fmt.Errorf("mcp: stat %q failed: %w", target, err)
	}
	if err := os.RemoveAll(target); err != nil {
		return "", fmt.Errorf("mcp: remove %q failed: %w", target, err)
	}
	return target, nil
}

// findServerDirs 找目录本身或两层内的 server.json 所在目录。
func findServerDirs(source string) ([]string, error) {
	rootAbs, err := filepath.Abs(source)
	if err != nil {
		return nil, fmt.Errorf("mcp: resolve source failed: %w", err)
	}
	if _, err := os.Stat(filepath.Join(rootAbs, manifestFile)); err == nil {
		return []string{rootAbs}, nil
	}
	var found []string
	walkErr := filepath.Walk(rootAbs, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.IsDir() || path == rootAbs {
			return nil
		}
		if strings.HasPrefix(info.Name(), ".") || info.Name() == "node_modules" {
			return filepath.SkipDir
		}
		rel, relErr := filepath.Rel(rootAbs, path)
		if relErr != nil {
			return relErr
		}
		if strings.Count(rel, string(filepath.Separator)) >= 2 {
			return filepath.SkipDir
		}
		if _, statErr := os.Stat(filepath.Join(path, manifestFile)); statErr == nil {
			found = append(found, path)
			return filepath.SkipDir
		}
		return nil
	})
	if walkErr != nil {
		return nil, fmt.Errorf("mcp: scan source directory failed: %w", walkErr)
	}
	sort.Strings(found)
	return found, nil
}

// installOne 校验配置后原子落到 root/<name>/。
func installOne(root string, data []byte, sourceDir, source string, force bool) (InstallResult, error) {
	var server Server
	if err := json.Unmarshal(data, &server); err != nil {
		return InstallResult{}, fmt.Errorf("mcp: parse config failed: %w", err)
	}
	if err := Validate(server); err != nil {
		return InstallResult{}, fmt.Errorf("mcp: invalid config from %s: %w", source, err)
	}

	stageRoot := filepath.Join(root, ".staging")
	if err := os.MkdirAll(stageRoot, 0o755); err != nil {
		return InstallResult{}, fmt.Errorf("mcp: create staging directory failed: %w", err)
	}
	staging, err := os.MkdirTemp(stageRoot, "new-")
	if err != nil {
		return InstallResult{}, fmt.Errorf("mcp: create staging directory failed: %w", err)
	}
	defer os.RemoveAll(staging)

	files := []string{manifestFile}
	if sourceDir != "" {
		copied, err := copyCompanions(sourceDir, staging)
		if err != nil {
			return InstallResult{}, err
		}
		files = append(files, copied...)
	}
	normalized, err := json.MarshalIndent(server, "", "  ")
	if err != nil {
		return InstallResult{}, fmt.Errorf("mcp: encode config failed: %w", err)
	}
	normalized = append(normalized, '\n')
	if err := os.WriteFile(filepath.Join(staging, manifestFile), normalized, 0o644); err != nil {
		return InstallResult{}, fmt.Errorf("mcp: write server.json failed: %w", err)
	}

	target := filepath.Join(root, server.Name)
	replaced, err := swapInto(staging, target, force)
	if err != nil {
		return InstallResult{}, err
	}

	result := InstallResult{
		Name:         server.Name,
		Dir:          target,
		Command:      server.Command,
		Args:         server.Args,
		Description:  server.Description,
		Enabled:      server.IsEnabled(),
		Replaced:     replaced,
		Files:        files,
		CommandFound: commandAvailable(server.Command),
	}
	return result, nil
}

// copyCompanions 复制 server.json 之外的普通文件（脚本、requirements 等）。
func copyCompanions(src, dst string) ([]string, error) {
	var copied []string
	var total int64
	err := filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("mcp: %q is a symlink, refusing to install", rel)
		}
		if info.IsDir() {
			if strings.HasPrefix(info.Name(), ".") || info.Name() == "node_modules" {
				return filepath.SkipDir
			}
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		if !info.Mode().IsRegular() || rel == manifestFile {
			return nil
		}
		if len(copied) >= maxServerFiles {
			return fmt.Errorf("mcp: source contains more than %d files", maxServerFiles)
		}
		total += info.Size()
		if total > maxServerBytes {
			return fmt.Errorf("mcp: source exceeds the %d byte limit", maxServerBytes)
		}
		if err := copyFile(path, filepath.Join(dst, rel), info.Mode()); err != nil {
			return err
		}
		copied = append(copied, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return nil, err
	}
	return copied, nil
}

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("mcp: open %q failed: %w", src, err)
	}
	defer in.Close()
	perm := mode.Perm()
	if perm == 0 {
		perm = 0o644
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return fmt.Errorf("mcp: create %q failed: %w", dst, err)
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return fmt.Errorf("mcp: copy %q failed: %w", src, err)
	}
	if err := out.Close(); err != nil {
		return fmt.Errorf("mcp: write %q failed: %w", dst, err)
	}
	return nil
}

// swapInto 用 staging 替换 target；已存在时要求 force，失败回滚。
func swapInto(staging, target string, force bool) (bool, error) {
	replaced := false
	backup := ""
	if _, err := os.Stat(target); err == nil {
		if !force {
			return false, fmt.Errorf("mcp: %q is already installed; use -mcp-force to overwrite", filepath.Base(target))
		}
		backup = fmt.Sprintf("%s.old-%d", target, time.Now().UnixNano())
		if err := os.Rename(target, backup); err != nil {
			return false, fmt.Errorf("mcp: move existing %q aside failed: %w", target, err)
		}
		replaced = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("mcp: stat %q failed: %w", target, err)
	}

	if err := os.Rename(staging, target); err != nil {
		if backup != "" {
			_ = os.Rename(backup, target)
		}
		return false, fmt.Errorf("mcp: install %q failed: %w", target, err)
	}
	if backup != "" {
		_ = os.RemoveAll(backup)
	}
	return replaced, nil
}

func commandAvailable(command string) bool {
	if strings.ContainsRune(command, os.PathSeparator) {
		info, err := os.Stat(command)
		return err == nil && !info.IsDir()
	}
	_, err := exec.LookPath(command)
	return err == nil
}
