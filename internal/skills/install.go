// Package skills 的安装能力：把外部技能包（本地目录 / zip / tar / git / http）
// 安装到软件自己的技能目录（默认 ~/.ai_agent/skills），与当前工作目录无关。
//
// 安全约束：
//   - 安装源只做「读」，落到 staging 目录再原子 rename，失败不留半成品；
//   - 包内路径必须落在目标目录内（拒绝绝对路径、.. 与符号链接），并限制文件数与总字节数；
//   - 远程只支持 http(s) 归档与 git 仓库，下载有大小上限与超时；
//   - 安装前后都做静态校验（tool.json + 入口脚本），可选冒烟测试。
package skills

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/zouyilin0911/agent-harness/internal/sandbox"
)

const (
	// installMetaFile 记录安装来源与时间，随技能目录一起搬迁，加载时忽略。
	installMetaFile = ".install.json"
	// maxSkillBytes 是单个技能复制/解压后的总字节上限（防 zip 炸弹）。
	maxSkillBytes = 64 << 20
	// maxSkillFiles 是单个技能的文件数上限。
	maxSkillFiles = 2000
	// maxArchiveBytes 是远程下载的响应体上限。
	maxArchiveBytes = 64 << 20
	// defaultFetchTimeout 是远程安装（下载 / clone）的默认超时。
	defaultFetchTimeout = 120 * time.Second
)

// installMeta 是 .install.json 的内容。
type installMeta struct {
	Name        string `json:"name"`
	Version     int    `json:"version"`
	Status      string `json:"status"`
	Source      string `json:"source"`
	InstalledAt string `json:"installed_at"`
	SmokeTested bool   `json:"smoke_tested"`
}

// InstallOptions 控制一次安装。
type InstallOptions struct {
	// Root 是技能安装根目录，空值时使用 DefaultHome()。
	Root string
	// Force 允许覆盖同名技能。
	Force bool
	// Status 强制清单状态（draft/validated/trusted/deprecated），空值沿用 tool.json。
	Status string
	// DefaultStatus 是 tool.json 未声明 status 时使用的状态：
	// 人工导入的第三方技能往往没有这个字段，空值表示按 draft 处理（模型不可见）。
	DefaultStatus string
	// SmokeArgs 非空时用这组 JSON 参数跑一次冒烟；draft 通过后晋升 validated。
	SmokeArgs string
	// Runner 是冒烟测试的执行器，nil 时用默认 LocalRunner。
	Runner sandbox.ArgvRunner
	// Timeout 是远程下载 / clone 的超时，0 表示使用默认值。
	Timeout time.Duration
}

// InstallResult 描述单个技能的安装结果。
type InstallResult struct {
	Name        string
	Dir         string
	Status      string
	Version     int
	Source      string
	Replaced    bool
	Files       []string
	SmokeOutput string
	// StatusInferred 表示 tool.json 没写 status，状态来自 DefaultStatus。
	StatusInferred bool
	// Readable 表示安装后 SKILL.md 存在且能被 read_skill 读到。
	Readable bool
	// DocBytes 是 SKILL.md 的字节数（Readable 为 false 时为 0）。
	DocBytes int64
}

// ImportItem 是文件夹导入时单个技能的结果；Err 非空表示这一个失败，其余照常安装。
type ImportItem struct {
	Source string
	Result InstallResult
	Err    error
}

// DefaultHome 返回软件自己的技能目录：$AI_AGENT_HOME/skills，否则 ~/.ai_agent/skills。
// 它是「软件内部目录」，与进程当前工作目录无关。
func DefaultHome() (string, error) {
	if home := strings.TrimSpace(os.Getenv("AI_AGENT_HOME")); home != "" {
		abs, err := filepath.Abs(home)
		if err != nil {
			return "", fmt.Errorf("skills: resolve AI_AGENT_HOME failed: %w", err)
		}
		return filepath.Join(abs, "skills"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("skills: resolve user home failed: %w", err)
	}
	return filepath.Join(home, ".ai_agent", "skills"), nil
}

// Install 把 source 中的单个技能安装到 opts.Root 下的 <name>/。
//
// source 支持：
//   - 本地目录（含 tool.json，或只含一个技能子目录）；
//   - 本地 .zip / .tar / .tar.gz / .tgz 归档；
//   - http(s) 归档地址；
//   - git 仓库（git+https://... 、git@host:repo.git 、ssh://... 、以 .git 结尾）。
//
// source 里有多个技能时返回错误，改用 ImportDir / CLI 的 -skills-install。
func Install(ctx context.Context, source string, opts InstallOptions) (InstallResult, error) {
	rootAbs, workDir, cleanup, err := prepareInstall(opts)
	if err != nil {
		return InstallResult{}, err
	}
	defer cleanup()

	dirs, err := findSkillDirs(ctx, source, workDir, opts.Timeout)
	if err != nil {
		return InstallResult{}, err
	}
	switch len(dirs) {
	case 0:
		return InstallResult{}, fmt.Errorf("skills: no tool.json found under %q", source)
	case 1:
		return installFromDir(ctx, dirs[0], source, opts, rootAbs)
	default:
		return InstallResult{}, fmt.Errorf("skills: source contains %d skills; use ImportDir (or -skills-install on a folder) to install them together", len(dirs))
	}
}

// ImportDir 导入一个文件夹 / 归档 / 仓库里的**所有**技能，逐个安装。
//
// 单个技能失败（清单非法、冒烟不过、同名冲突）只影响它自己，结果放在 ImportItem.Err 里。
func ImportDir(ctx context.Context, source string, opts InstallOptions) ([]ImportItem, error) {
	rootAbs, workDir, cleanup, err := prepareInstall(opts)
	if err != nil {
		return nil, err
	}
	defer cleanup()

	dirs, err := findSkillDirs(ctx, source, workDir, opts.Timeout)
	if err != nil {
		return nil, err
	}
	if len(dirs) == 0 {
		return nil, fmt.Errorf("skills: no tool.json found under %q", source)
	}

	items := make([]ImportItem, 0, len(dirs))
	for _, dir := range dirs {
		result, err := installFromDir(ctx, dir, source, opts, rootAbs)
		if err != nil {
			items = append(items, ImportItem{Source: dir, Err: err})
			continue
		}
		items = append(items, ImportItem{Source: dir, Result: result})
	}
	return items, nil
}

// prepareInstall 解析安装根目录并建好 staging 工作区。
func prepareInstall(opts InstallOptions) (string, string, func(), error) {
	root := opts.Root
	if root == "" {
		home, err := DefaultHome()
		if err != nil {
			return "", "", nil, err
		}
		root = home
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return "", "", nil, fmt.Errorf("skills: resolve install root failed: %w", err)
	}
	if info, err := os.Stat(rootAbs); err == nil && !info.IsDir() {
		return "", "", nil, fmt.Errorf("skills: install root %q is not a directory", rootAbs)
	}

	stageRoot := filepath.Join(rootAbs, ".staging")
	if err := os.MkdirAll(stageRoot, 0o755); err != nil {
		return "", "", nil, fmt.Errorf("skills: create staging directory failed: %w", err)
	}
	workDir, err := os.MkdirTemp(stageRoot, "src-")
	if err != nil {
		return "", "", nil, fmt.Errorf("skills: create temp directory failed: %w", err)
	}
	return rootAbs, workDir, func() { os.RemoveAll(workDir) }, nil
}

// installFromDir 把一个已定位的技能目录装到 rootAbs/<name>。
func installFromDir(ctx context.Context, skillSrc, source string, opts InstallOptions, rootAbs string) (InstallResult, error) {
	manifest, statusMissing, err := readManifest(skillSrc)
	if err != nil {
		return InstallResult{}, err
	}

	status := manifest.Status
	inferred := false
	switch {
	case opts.Status != "":
		if err := validateStatus(opts.Status); err != nil {
			return InstallResult{}, err
		}
		status = opts.Status
	case statusMissing && opts.DefaultStatus != "":
		// 第三方技能常常不写 status：人工安装时用 DefaultStatus 兜底，
		// 否则装完是 draft，模型根本看不到（表现为"装了但读不到"）。
		if err := validateStatus(opts.DefaultStatus); err != nil {
			return InstallResult{}, err
		}
		status = opts.DefaultStatus
		inferred = true
	}
	if manifest.Version <= 0 {
		manifest.Version = 1
	}

	stageRoot := filepath.Join(rootAbs, ".staging")
	staging, err := os.MkdirTemp(stageRoot, "new-")
	if err != nil {
		return InstallResult{}, fmt.Errorf("skills: create staging directory failed: %w", err)
	}
	defer os.RemoveAll(staging)

	files, err := copyTree(skillSrc, staging)
	if err != nil {
		return InstallResult{}, err
	}

	result := InstallResult{
		Name:           manifest.Name,
		Status:         status,
		Version:        manifest.Version,
		Source:         source,
		Files:          files,
		StatusInferred: inferred,
	}

	smokeTested := false
	if strings.TrimSpace(opts.SmokeArgs) != "" {
		output, err := smokeTest(ctx, staging, manifest, opts)
		if err != nil {
			return InstallResult{}, err
		}
		smokeTested = true
		result.SmokeOutput = output
		if status == "draft" {
			status = "validated"
			result.Status = status
		}
	}

	manifest.Status = status
	if err := writeManifest(staging, manifest); err != nil {
		return InstallResult{}, err
	}
	if err := propagateMode(skillSrc, staging); err != nil {
		return InstallResult{}, err
	}

	target := filepath.Join(rootAbs, manifest.Name)
	rel, err := filepath.Rel(rootAbs, target)
	if err != nil || rel != manifest.Name {
		return InstallResult{}, fmt.Errorf("skills: invalid install target %q", target)
	}

	meta := installMeta{
		Name:        manifest.Name,
		Version:     manifest.Version,
		Status:      status,
		Source:      source,
		InstalledAt: time.Now().Format(time.RFC3339),
		SmokeTested: smokeTested,
	}
	if err := writeMeta(staging, meta); err != nil {
		return InstallResult{}, err
	}

	replaced, err := swapInto(staging, target, opts.Force)
	if err != nil {
		return InstallResult{}, err
	}
	result.Replaced = replaced

	if err := validateSkill(target, manifest); err != nil {
		os.RemoveAll(target)
		return InstallResult{}, fmt.Errorf("skills: installed copy failed validation: %w", err)
	}

	result.Dir = target
	if info, err := os.Stat(filepath.Join(target, "SKILL.md")); err == nil && !info.IsDir() {
		result.Readable = true
		result.DocBytes = info.Size()
	}
	return result, nil
}

// Remove 删除 root 下名为 name 的已安装技能，仅当目录里确实有 tool.json。
func Remove(root, name string) (string, error) {
	if !namePattern.MatchString(name) {
		return "", fmt.Errorf("skills: name %q does not match %s", name, namePattern.String())
	}
	if root == "" {
		home, err := DefaultHome()
		if err != nil {
			return "", err
		}
		root = home
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("skills: resolve install root failed: %w", err)
	}
	target := filepath.Join(rootAbs, name)
	if _, err := os.Stat(filepath.Join(target, "tool.json")); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("skills: %q is not installed in %s", name, rootAbs)
		}
		return "", fmt.Errorf("skills: stat %q failed: %w", target, err)
	}
	if err := os.RemoveAll(target); err != nil {
		return "", fmt.Errorf("skills: remove %q failed: %w", target, err)
	}
	return target, nil
}

// Entry 是一个技能目录的元信息；不做状态过滤，供 list 展示。
type Entry struct {
	Dir      string
	Manifest Manifest
	Err      error
}

// LoadEntries 读取 dir 下所有技能目录的清单（包含 draft / deprecated），不做执行校验。
func LoadEntries(dir string) ([]Entry, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("skills: read directory %q failed: %w", dir, err)
	}
	var out []Entry
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		skillDir := filepath.Join(dir, entry.Name())
		data, err := os.ReadFile(filepath.Join(skillDir, "tool.json"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			out = append(out, Entry{Dir: skillDir, Err: err})
			continue
		}
		var manifest Manifest
		if err := json.Unmarshal(data, &manifest); err != nil {
			out = append(out, Entry{Dir: skillDir, Err: err})
			continue
		}
		out = append(out, Entry{Dir: skillDir, Manifest: manifest})
	}
	return out, nil
}

func materialize(ctx context.Context, source, workRoot string, timeout time.Duration) (string, error) {
	// 本地路径优先判断：目录名/文件名可能恰好也像 URL。
	if info, err := os.Stat(source); err == nil {
		abs, absErr := filepath.Abs(source)
		if absErr != nil {
			return "", fmt.Errorf("skills: resolve source failed: %w", absErr)
		}
		if info.IsDir() {
			return abs, nil
		}
		if !info.Mode().IsRegular() {
			return "", fmt.Errorf("skills: source %q is not a regular file or directory", source)
		}
		return extractTo(workRoot, abs)
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("skills: stat source %q failed: %w", source, err)
	}

	switch {
	case isGitSource(source):
		dir := filepath.Join(workRoot, "repo")
		return cloneGit(ctx, strings.TrimPrefix(source, "git+"), dir, timeout)
	case isRemoteSource(source):
		archive, err := download(ctx, source, workRoot, timeout)
		if err != nil {
			return "", err
		}
		return extractTo(workRoot, archive)
	default:
		return "", fmt.Errorf("skills: unsupported source %q (want a local directory, .zip/.tar/.tar.gz archive, http(s) URL or git repository)", source)
	}
}

func isGitSource(source string) bool {
	lower := strings.ToLower(source)
	for _, prefix := range []string{"git+", "git@", "ssh://", "git://"} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return strings.HasSuffix(lower, ".git")
}

func isRemoteSource(source string) bool {
	lower := strings.ToLower(source)
	return strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://")
}

// archiveFormat 是支持的归档类型。
type archiveFormat int

const (
	formatUnknown archiveFormat = iota
	formatZip
	formatTar
	formatTarGz
)

// detectArchiveFormat 先看后缀，后缀不认识再按魔数判断
// （GitHub codeload 这类地址往往没有 .tar.gz 后缀）。
func detectArchiveFormat(path string) (archiveFormat, error) {
	lower := strings.ToLower(path)
	switch {
	case strings.HasSuffix(lower, ".zip"):
		return formatZip, nil
	case strings.HasSuffix(lower, ".tar.gz"), strings.HasSuffix(lower, ".tgz"):
		return formatTarGz, nil
	case strings.HasSuffix(lower, ".tar"):
		return formatTar, nil
	}

	file, err := os.Open(path)
	if err != nil {
		return formatUnknown, fmt.Errorf("skills: open %q failed: %w", path, err)
	}
	defer file.Close()
	head := make([]byte, 512)
	n, err := io.ReadFull(file, head)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return formatUnknown, fmt.Errorf("skills: read %q failed: %w", path, err)
	}
	switch {
	case n >= 4 && bytes.Equal(head[:4], []byte("PK\x03\x04")):
		return formatZip, nil
	case n >= 2 && head[0] == 0x1f && head[1] == 0x8b:
		return formatTarGz, nil
	case n >= 262 && string(head[257:262]) == "ustar":
		return formatTar, nil
	}
	return formatUnknown, nil
}

func extractTo(workRoot, archive string) (string, error) {
	format, err := detectArchiveFormat(archive)
	if err != nil {
		return "", err
	}
	if format == formatUnknown {
		return "", fmt.Errorf("skills: %q is not a .zip/.tar/.tar.gz/.tgz archive", filepath.Base(archive))
	}
	out := filepath.Join(workRoot, "extracted")
	if err := os.MkdirAll(out, 0o755); err != nil {
		return "", fmt.Errorf("skills: create extract directory failed: %w", err)
	}
	if err := extractArchive(archive, format, out); err != nil {
		return "", err
	}
	return out, nil
}

func cloneGit(ctx context.Context, url, dir string, timeout time.Duration) (string, error) {
	if _, err := exec.LookPath("git"); err != nil {
		return "", errors.New("skills: git is not installed, cannot install from a repository")
	}
	if timeout <= 0 {
		timeout = defaultFetchTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, "git", "clone", "--depth", "1", "--quiet", url, dir)
	// 交互式凭据提示会让进程永久挂住：直接失败，让用户改用带 token 的地址。
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	output, err := cmd.CombinedOutput()
	if err != nil {
		detail := strings.TrimSpace(string(output))
		if ctx.Err() == context.DeadlineExceeded {
			return "", fmt.Errorf("skills: git clone %q timed out after %s", url, timeout)
		}
		if detail != "" {
			return "", fmt.Errorf("skills: git clone %q failed: %v: %s", url, err, detail)
		}
		return "", fmt.Errorf("skills: git clone %q failed: %v", url, err)
	}
	if err := os.RemoveAll(filepath.Join(dir, ".git")); err != nil {
		return "", fmt.Errorf("skills: clean git metadata failed: %w", err)
	}
	return dir, nil
}

func download(ctx context.Context, url, workRoot string, timeout time.Duration) (string, error) {
	if timeout <= 0 {
		timeout = defaultFetchTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", fmt.Errorf("skills: invalid url %q: %w", url, err)
	}
	req.Header.Set("User-Agent", "ai-agent-skills-installer")

	client := &http.Client{Timeout: timeout}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() == context.DeadlineExceeded {
			return "", fmt.Errorf("skills: download %q timed out after %s", url, timeout)
		}
		return "", fmt.Errorf("skills: download %q failed: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("skills: download %q failed: unexpected status %s", url, resp.Status)
	}

	name := "download" + archiveSuffix(url)
	if resp.ContentLength > maxArchiveBytes {
		return "", fmt.Errorf("skills: download %q is too large (%d bytes, limit %d)", url, resp.ContentLength, maxArchiveBytes)
	}
	path := filepath.Join(workRoot, name)
	file, err := os.Create(path)
	if err != nil {
		return "", fmt.Errorf("skills: create download file failed: %w", err)
	}
	defer file.Close()

	written, err := io.Copy(file, io.LimitReader(resp.Body, maxArchiveBytes+1))
	if err != nil {
		return "", fmt.Errorf("skills: download %q failed: %w", url, err)
	}
	if written > maxArchiveBytes {
		return "", fmt.Errorf("skills: download %q exceeds the %d byte limit", url, maxArchiveBytes)
	}
	if err := file.Close(); err != nil {
		return "", fmt.Errorf("skills: write download file failed: %w", err)
	}
	return path, nil
}

// archiveSuffix 从 URL 里取归档后缀作为提示；没有就落 .bin，交给魔数识别。
func archiveSuffix(url string) string {
	lower := strings.ToLower(url)
	// 去掉 query 与 fragment，避免 ?token=... 影响后缀判断。
	for _, sep := range []string{"?", "#"} {
		if i := strings.Index(lower, sep); i >= 0 {
			lower = lower[:i]
		}
	}
	for _, suffix := range []string{".tar.gz", ".tgz", ".tar", ".zip"} {
		if strings.HasSuffix(lower, suffix) {
			return suffix
		}
	}
	return ".bin"
}

func extractArchive(path string, format archiveFormat, dest string) error {
	switch format {
	case formatZip:
		return extractZip(path, dest)
	case formatTarGz:
		return extractTar(path, dest, true)
	case formatTar:
		return extractTar(path, dest, false)
	default:
		return fmt.Errorf("skills: unsupported archive format for %q", filepath.Base(path))
	}
}

func extractZip(path, dest string) error {
	reader, err := zip.OpenReader(path)
	if err != nil {
		return fmt.Errorf("skills: open zip %q failed: %w", path, err)
	}
	defer reader.Close()

	budget := &byteBudget{limit: maxSkillBytes}
	files := 0
	for _, entry := range reader.File {
		target, err := secureJoin(dest, entry.Name)
		if err != nil {
			return err
		}
		if entry.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return fmt.Errorf("skills: create %q failed: %w", target, err)
			}
			continue
		}
		if entry.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("skills: archive contains a symlink %q, refusing to install", entry.Name)
		}
		files++
		if files > maxSkillFiles {
			return fmt.Errorf("skills: archive contains more than %d files", maxSkillFiles)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return fmt.Errorf("skills: create %q failed: %w", target, err)
		}
		src, err := entry.Open()
		if err != nil {
			return fmt.Errorf("skills: read archive entry %q failed: %w", entry.Name, err)
		}
		err = writeFileLimited(target, src, entry.Mode(), budget)
		src.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func extractTar(path, dest string, gzipped bool) error {
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("skills: open archive %q failed: %w", path, err)
	}
	defer file.Close()

	var reader io.Reader = file
	if gzipped {
		gz, err := gzip.NewReader(file)
		if err != nil {
			return fmt.Errorf("skills: open gzip %q failed: %w", path, err)
		}
		defer gz.Close()
		reader = gz
	}

	budget := &byteBudget{limit: maxSkillBytes}
	tr := tar.NewReader(reader)
	files := 0
	for {
		header, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("skills: read tar %q failed: %w", path, err)
		}
		target, err := secureJoin(dest, header.Name)
		if err != nil {
			return err
		}
		switch header.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return fmt.Errorf("skills: create %q failed: %w", target, err)
			}
		case tar.TypeReg:
			files++
			if files > maxSkillFiles {
				return fmt.Errorf("skills: archive contains more than %d files", maxSkillFiles)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return fmt.Errorf("skills: create %q failed: %w", target, err)
			}
			if err := writeFileLimited(target, tr, os.FileMode(header.Mode), budget); err != nil {
				return err
			}
		case tar.TypeSymlink, tar.TypeLink:
			return fmt.Errorf("skills: archive contains a link %q, refusing to install", header.Name)
		default:
			// 设备文件 / FIFO 等一律忽略。
		}
	}
	return nil
}

// byteBudget 控制解压总量，防 zip 炸弹。
type byteBudget struct {
	limit int64
	used  int64
}

func (b *byteBudget) take(n int64) error {
	if b.used+n > b.limit {
		return fmt.Errorf("skills: archive expands beyond the %d byte limit", b.limit)
	}
	b.used += n
	return nil
}

func writeFileLimited(target string, src io.Reader, mode os.FileMode, budget *byteBudget) error {
	file, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, sanitizeMode(mode))
	if err != nil {
		return fmt.Errorf("skills: create %q failed: %w", target, err)
	}
	_, copyErr := io.Copy(file, &budgetedReader{reader: src, budget: budget})
	closeErr := file.Close()
	if copyErr != nil {
		return fmt.Errorf("skills: extract %q failed: %w", target, copyErr)
	}
	if closeErr != nil {
		return fmt.Errorf("skills: write %q failed: %w", target, closeErr)
	}
	return nil
}

type budgetedReader struct {
	reader io.Reader
	budget *byteBudget
}

func (r *budgetedReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	if n > 0 {
		if budgetErr := r.budget.take(int64(n)); budgetErr != nil {
			return 0, budgetErr
		}
	}
	return n, err
}

func sanitizeMode(mode os.FileMode) os.FileMode {
	perm := mode.Perm()
	if perm == 0 {
		return 0o644
	}
	return perm
}

// secureJoin 把归档内的相对路径解析到 dest 内，拒绝绝对路径与 .. 逃逸。
func secureJoin(dest, name string) (string, error) {
	normalized := strings.ReplaceAll(name, "\\", "/")
	clean := filepath.Clean(filepath.FromSlash(normalized))
	if clean == "." || clean == string(filepath.Separator) {
		return "", fmt.Errorf("skills: archive contains an empty entry name")
	}
	if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("skills: archive entry %q escapes the install directory", name)
	}
	target := filepath.Join(dest, clean)
	rel, err := filepath.Rel(dest, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("skills: archive entry %q escapes the install directory", name)
	}
	return target, nil
}

func readManifest(skillDir string) (Manifest, bool, error) {
	path := filepath.Join(skillDir, "tool.json")
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return Manifest{}, false, fmt.Errorf("skills: %q has no tool.json", skillDir)
	}
	if err != nil {
		return Manifest{}, false, fmt.Errorf("skills: read %q failed: %w", path, err)
	}
	var manifest Manifest
	if err := json.Unmarshal(data, &manifest); err != nil {
		return Manifest{}, false, fmt.Errorf("skills: parse %q failed: %w", path, err)
	}
	// 第三方技能常常不写 status：按 draft 处理（最保守），是否提升由调用方决定。
	statusMissing := strings.TrimSpace(manifest.Status) == ""
	if statusMissing {
		manifest.Status = "draft"
	}
	if err := validateSkill(skillDir, manifest); err != nil {
		return Manifest{}, false, fmt.Errorf("skills: invalid manifest in %q: %w", skillDir, err)
	}
	return manifest, statusMissing, nil
}

func validateStatus(status string) error {
	switch status {
	case "draft", "validated", "trusted", "deprecated":
		return nil
	default:
		return fmt.Errorf("skills: status %q is not one of draft, validated, trusted, deprecated", status)
	}
}

// findSkillDirs 把 source（目录 / 归档 / URL / git）变成一份本地目录，再收集其中所有技能目录。
func findSkillDirs(ctx context.Context, source, workDir string, timeout time.Duration) ([]string, error) {
	source = strings.TrimSpace(source)
	if source == "" {
		return nil, errors.New("skills: install source must not be empty")
	}
	materialized, err := materialize(ctx, source, workDir, timeout)
	if err != nil {
		return nil, err
	}
	return scanSkillDirs(materialized)
}

// scanSkillDirs 收集 root 下含 tool.json 的目录（最多下探三层）。
// 找到技能目录后不再深入它内部，避免把技能自带的测试夹具当成新技能。
func scanSkillDirs(root string) ([]string, error) {
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("skills: resolve source directory failed: %w", err)
	}
	if info, err := os.Stat(filepath.Join(rootAbs, "tool.json")); err == nil && !info.IsDir() {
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
		// 隐藏目录（.git / .staging / .trash…）与依赖目录不是技能。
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
		if _, statErr := os.Stat(filepath.Join(path, "tool.json")); statErr == nil {
			found = append(found, path)
			return filepath.SkipDir
		}
		return nil
	})
	if walkErr != nil {
		return nil, fmt.Errorf("skills: scan source directory failed: %w", walkErr)
	}
	sort.Strings(found)
	return found, nil
}

// copyTree 把 src 复制到 dst，返回复制的相对文件列表；跳过符号链接与安装元数据。
func copyTree(src, dst string) ([]string, error) {
	var files []string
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
			return fmt.Errorf("skills: %q is a symlink, refusing to install", rel)
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			if info.Name() == ".git" {
				return filepath.SkipDir
			}
			return os.MkdirAll(target, 0o755)
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		if rel == installMetaFile {
			return nil
		}
		if len(files) >= maxSkillFiles {
			return fmt.Errorf("skills: source contains more than %d files", maxSkillFiles)
		}
		total += info.Size()
		if total > maxSkillBytes {
			return fmt.Errorf("skills: source exceeds the %d byte limit", maxSkillBytes)
		}
		if err := copyFile(path, target, info.Mode()); err != nil {
			return err
		}
		files = append(files, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		return nil, err
	}
	return files, nil
}

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("skills: open %q failed: %w", src, err)
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, sanitizeMode(mode))
	if err != nil {
		return fmt.Errorf("skills: create %q failed: %w", dst, err)
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return fmt.Errorf("skills: copy %q failed: %w", src, err)
	}
	if err := out.Close(); err != nil {
		return fmt.Errorf("skills: write %q failed: %w", dst, err)
	}
	return nil
}

// propagateMode 让目标根目录的权限与源目录一致（源可能带 0o700 之类的私有权限）。
func propagateMode(src, dst string) error {
	info, err := os.Stat(src)
	if err != nil {
		return nil
	}
	return os.Chmod(dst, info.Mode().Perm())
}

func writeMeta(dir string, meta installMeta) error {
	data, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return fmt.Errorf("skills: encode %s failed: %w", installMetaFile, err)
	}
	data = append(data, '\n')
	if err := os.WriteFile(filepath.Join(dir, installMetaFile), data, 0o644); err != nil {
		return fmt.Errorf("skills: write %s failed: %w", installMetaFile, err)
	}
	return nil
}

// swapInto 把 staging 换成 target；target 已存在时要求 force，失败会还原旧目录。
func swapInto(staging, target string, force bool) (bool, error) {
	replaced := false
	backup := ""
	if _, err := os.Stat(target); err == nil {
		if !force {
			return false, fmt.Errorf("skills: %q is already installed; use -skills-force to overwrite", filepath.Base(target))
		}
		backup = fmt.Sprintf("%s.old-%d", target, time.Now().UnixNano())
		if err := os.Rename(target, backup); err != nil {
			return false, fmt.Errorf("skills: move existing %q aside failed: %w", target, err)
		}
		replaced = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("skills: stat %q failed: %w", target, err)
	}

	if err := os.Rename(staging, target); err != nil {
		if backup != "" {
			_ = os.Rename(backup, target)
		}
		return false, fmt.Errorf("skills: install %q failed: %w", target, err)
	}
	if backup != "" {
		_ = os.RemoveAll(backup)
	}
	return replaced, nil
}

func smokeTest(ctx context.Context, dir string, manifest Manifest, opts InstallOptions) (string, error) {
	var args map[string]any
	if err := json.Unmarshal([]byte(opts.SmokeArgs), &args); err != nil {
		return "", fmt.Errorf("skills: smoke args must be a JSON object: %w", err)
	}
	entry, err := resolveEntry(dir, manifest.Entry)
	if err != nil {
		return "", fmt.Errorf("skills: resolve entry for smoke test failed: %w", err)
	}
	runner := opts.Runner
	if runner == nil {
		runner = defaultArgvRunner()
	}
	if runner == nil {
		return "", errors.New("skills: no sandbox runner available for the smoke test")
	}
	stdin, err := json.Marshal(args)
	if err != nil {
		return "", fmt.Errorf("skills: encode smoke args failed: %w", err)
	}
	result, err := runner.RunArgv(ctx, entry, stdin, dir, skillTimeout(manifest))
	if err != nil {
		return "", fmt.Errorf("skills: smoke test failed: %w", err)
	}
	output := strings.TrimSpace(result.Stdout)
	if result.ExitCode != 0 {
		detail := fmt.Sprintf("exit code %d", result.ExitCode)
		if stderr := strings.TrimSpace(result.Stderr); stderr != "" {
			detail += ", stderr: " + stderr
		}
		return output, fmt.Errorf("skills: smoke test failed: %s", detail)
	}
	return output, nil
}
