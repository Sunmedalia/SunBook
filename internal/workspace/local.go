package workspace

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"sunbook/internal/acp"
	"sunbook/internal/config"
	"sunbook/internal/editor"
	gitservice "sunbook/internal/git"
	"sunbook/internal/lsp"
	"sunbook/internal/search"
	"sunbook/internal/sysmetrics"
	"sunbook/internal/terminal"
	"sunbook/internal/toolmgr"
	"sunbook/internal/toolpath"
)

// ErrFileReplaced indicates a guarded file operation failed because the target
// changed identity on disk between selection and execution.
var ErrFileReplaced = errors.New("file changed on disk; try again")

// ErrUnsupported indicates a backend capability is not supported by the target
// host (for example, an older remote sunbook-server daemon).
var ErrUnsupported = errors.New("operation unsupported by workspace backend")

// LocalBackend executes all workspace operations directly on the local OS.
type LocalBackend struct {
	metricsOnce sync.Once
	metrics     *sysmetrics.Collector

	targetOnce sync.Once
	target     Target

	toolMu   sync.RWMutex
	resolver *toolpath.Resolver
	toolsDir string

	searchCacheMu sync.Mutex
	searchCache   *search.WorkspaceCache
}

func NewLocalBackend() *LocalBackend {
	return &LocalBackend{
		resolver: toolpath.NewResolver(toolpath.ResolverConfig{
			ShellProbeMode:     toolpath.ShellProbeOff,
			DisableSystemProbe: true,
		}),
	}
}

// NewLocalBackendWithResolver constructs a LocalBackend sharing resolver so
// callers switching between local and remote backends preserve cached Tier 6
// probes and daemon client ToolEnv snapshots across backend replacements.
func NewLocalBackendWithResolver(resolver *toolpath.Resolver) *LocalBackend {
	if resolver == nil {
		return NewLocalBackend()
	}
	return &LocalBackend{resolver: resolver}
}

func (l *LocalBackend) ConfigureTools(cfg toolpath.ResolverConfig, toolsDir string) {
	l.toolMu.Lock()
	if l.resolver == nil {
		l.resolver = toolpath.NewResolver(cfg)
	} else {
		l.resolver.Configure(cfg)
	}
	if strings.TrimSpace(toolsDir) != "" {
		l.toolsDir = toolsDir
	}
	l.toolMu.Unlock()
}

func (l *LocalBackend) ToolResolver() *toolpath.Resolver {
	l.toolMu.RLock()
	r := l.resolver
	l.toolMu.RUnlock()
	if r != nil {
		return r
	}
	l.toolMu.Lock()
	defer l.toolMu.Unlock()
	if l.resolver == nil {
		l.resolver = toolpath.NewResolver(toolpath.ResolverConfig{
			ShellProbeMode:     toolpath.ShellProbeOff,
			DisableSystemProbe: true,
		})
	}
	return l.resolver
}

func (l *LocalBackend) effectiveToolsDir() string {
	l.toolMu.RLock()
	dir := l.toolsDir
	l.toolMu.RUnlock()
	if dir != "" {
		return dir
	}
	return config.Default().ToolsDir()
}

func (l *LocalBackend) resolverFor(ctx context.Context) *toolpath.Resolver {
	if toolpath.HasResolver(ctx) {
		return toolpath.FromContext(ctx)
	}
	return l.ToolResolver()
}

func (l *LocalBackend) toolCtx(ctx context.Context) context.Context {
	if toolpath.HasResolver(ctx) {
		return ctx
	}
	return toolpath.WithResolver(ctx, l.ToolResolver())
}

func (l *LocalBackend) Target() Target {
	l.targetOnce.Do(func() {
		home, _ := os.UserHomeDir()
		l.target = Target{
			IsRemote: false,
			OS:       runtime.GOOS,
			Arch:     runtime.GOARCH,
			Home:     home,
			Shell:    terminal.DefaultShell(),
		}
	})
	return l.target
}

func (l *LocalBackend) ConnState() ConnState                        { return StateLocal }
func (l *LocalBackend) SetStateListener(fn func(ConnState, string)) {}
func (l *LocalBackend) SessionKey(root string) string               { return filepath.Clean(root) }
func (l *LocalBackend) TrustKey(dir string) string                  { return filepath.Clean(dir) }
func (l *LocalBackend) HomeDir(context.Context) (string, error)     { return os.UserHomeDir() }
func (l *LocalBackend) searchCacheInst() *search.WorkspaceCache {
	l.searchCacheMu.Lock()
	defer l.searchCacheMu.Unlock()
	if l.searchCache == nil {
		l.searchCache = search.NewWorkspaceCache()
	}
	return l.searchCache
}

func (l *LocalBackend) searchCtx(ctx context.Context) context.Context {
	ctx = l.toolCtx(ctx)
	if search.CacheFromContext(ctx) != nil {
		return ctx
	}
	return search.WithCache(ctx, l.searchCacheInst())
}

// InvalidateSearchCache synchronously evicts modified paths from the backend's
// warm search/tree cache.
func (l *LocalBackend) InvalidateSearchCache(paths []string, treeDirty bool) {
	l.searchCacheMu.Lock()
	c := l.searchCache
	l.searchCacheMu.Unlock()
	if c != nil {
		c.InvalidatePaths(paths, treeDirty)
	}
}

// InvalidateSearchCachePrefix evicts all cached entries under dirPath.
func (l *LocalBackend) InvalidateSearchCachePrefix(dirPath string) {
	l.searchCacheMu.Lock()
	c := l.searchCache
	l.searchCacheMu.Unlock()
	if c != nil {
		c.InvalidatePrefix(dirPath)
	}
}

// InvalidateSearchCacheAll clears all warm search/tree cache entries.
func (l *LocalBackend) InvalidateSearchCacheAll() {
	l.searchCacheMu.Lock()
	c := l.searchCache
	l.searchCacheMu.Unlock()
	if c != nil {
		c.InvalidateAll()
	}
}

func (l *LocalBackend) Close() error {
	l.searchCacheMu.Lock()
	c := l.searchCache
	l.searchCache = nil
	l.searchCacheMu.Unlock()
	if c != nil {
		c.Close()
	}
	return nil
}
func (l *LocalBackend) FileStore() editor.FileStore { return editor.LocalFileStore{} }

func fileInfoFromOS(info os.FileInfo) FileInfo {
	mode := info.Mode()
	return FileInfo{
		Name:            info.Name(),
		Size:            info.Size(),
		Mode:            mode,
		ModTimeUnixNano: info.ModTime().UnixNano(),
		IsDir:           info.IsDir(),
		IsSymlink:       mode&os.ModeSymlink != 0,
		IsRegular:       mode.IsRegular(),
		Meta:            editor.FileMetaFromInfo(info),
	}
}

func (l *LocalBackend) Stat(_ context.Context, path string) (FileInfo, error) {
	st, err := os.Stat(path)
	if err != nil {
		return FileInfo{}, err
	}
	return fileInfoFromOS(st), nil
}

func (l *LocalBackend) Lstat(_ context.Context, path string) (FileInfo, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return FileInfo{}, err
	}
	return fileInfoFromOS(st), nil
}

func (l *LocalBackend) EvalSymlinks(_ context.Context, path string) (string, error) {
	return filepath.EvalSymlinks(path)
}

func (l *LocalBackend) ReadDir(_ context.Context, dir string) ([]DirEntry, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	out := make([]DirEntry, 0, len(entries))
	for _, e := range entries {
		isDir := e.IsDir()
		isSym := e.Type()&os.ModeSymlink != 0
		if isSym {
			if st, err := os.Stat(filepath.Join(dir, e.Name())); err == nil && st.IsDir() {
				isDir = true
			}
		}
		out = append(out, DirEntry{
			Name:      e.Name(),
			IsDir:     isDir,
			IsSymlink: isSym,
			Mode:      e.Type(),
		})
	}
	return out, nil
}

func (l *LocalBackend) ReadTree(ctx context.Context, root string, expanded map[string]bool, limit int) ([]TreeEntry, bool, error) {
	var entries []TreeEntry
	truncated := false
	var walk func(string, int)
	walk = func(dir string, depth int) {
		if ctx.Err() != nil || truncated || depth > 30 {
			return
		}
		files, err := os.ReadDir(dir)
		if err != nil || ctx.Err() != nil {
			return
		}
		sort.SliceStable(files, func(i, j int) bool {
			if files[i].IsDir() != files[j].IsDir() {
				return files[i].IsDir()
			}
			return strings.ToLower(files[i].Name()) < strings.ToLower(files[j].Name())
		})
		for _, f := range files {
			if ctx.Err() != nil || truncated {
				return
			}
			if f.Name() == ".git" {
				continue
			}
			if len(entries) >= limit {
				truncated = true
				return
			}
			p := filepath.Join(dir, f.Name())
			entries = append(entries, TreeEntry{Path: p, Name: f.Name(), Depth: depth, Dir: f.IsDir()})
			if f.IsDir() && expanded[p] {
				walk(p, depth+1)
			}
		}
	}
	walk(root, 0)
	return entries, truncated, ctx.Err()
}

func (l *LocalBackend) ListFiles(ctx context.Context, root string) ([]string, error) {
	return search.ListFiles(l.searchCtx(ctx), root)
}

func (l *LocalBackend) ReadPreview(_ context.Context, path string, maxBytes int64) (PreviewData, error) {
	st, err := os.Stat(path)
	if err != nil {
		return PreviewData{}, err
	}
	if !st.Mode().IsRegular() {
		return PreviewData{}, fmt.Errorf("%s is not a regular file", filepath.Base(path))
	}
	f, err := os.Open(path)
	if err != nil {
		return PreviewData{}, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return PreviewData{}, err
	}
	truncated := int64(len(data)) > maxBytes
	if truncated {
		data = data[:maxBytes]
	}
	return PreviewData{
		Data:            data,
		Truncated:       truncated,
		Size:            st.Size(),
		ModTimeUnixNano: st.ModTime().UnixNano(),
	}, nil
}

func (l *LocalBackend) BatchInspectDisk(ctx context.Context, reqs []DiskInspectRequest) ([]DiskInspectResult, error) {
	results := make([]DiskInspectResult, len(reqs))
	for i, req := range reqs {
		if ctx.Err() != nil {
			return results, ctx.Err()
		}
		state, err := editor.InspectDisk(req.Path, req.Previous, req.Full)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				results[i] = DiskInspectResult{NotExist: true}
			} else if errors.Is(err, editor.ErrConflict) {
				results[i] = DiskInspectResult{Conflict: true, Error: err.Error()}
			} else {
				results[i] = DiskInspectResult{Error: err.Error()}
			}
			continue
		}
		results[i] = DiskInspectResult{State: state}
	}
	return results, nil
}

func (l *LocalBackend) CreateFile(_ context.Context, path string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	l.InvalidateSearchCache([]string{path}, true)
	return nil
}

func (l *LocalBackend) MkdirAll(_ context.Context, path string, perm os.FileMode) error {
	if perm == 0 {
		perm = 0755
	}
	return os.MkdirAll(path, perm)
}

func verifyExpected(path string, expected *FileInfo) error {
	if expected == nil {
		return nil
	}
	st, err := os.Lstat(path)
	if err != nil {
		return err
	}
	current := fileInfoFromOS(st)
	if !expected.SameFile(current) {
		return ErrFileReplaced
	}
	return nil
}

func (l *LocalBackend) Rename(_ context.Context, src, dst string, expected *FileInfo) error {
	if err := verifyExpected(src, expected); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		return err
	}
	if err := os.Rename(src, dst); err != nil {
		return err
	}
	l.InvalidateSearchCachePrefix(src)
	l.InvalidateSearchCachePrefix(dst)
	return nil
}

func (l *LocalBackend) Copy(_ context.Context, src, dst string, expected *FileInfo) error {
	if err := verifyExpected(src, expected); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		return err
	}
	if err := CopyPathExclusive(src, dst); err != nil {
		return err
	}
	l.InvalidateSearchCachePrefix(dst)
	return nil
}

// CopyPathExclusive recursively copies src to dst without overwriting existing targets.
func CopyPathExclusive(src, dst string) error {
	info, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(src)
		if err != nil {
			return err
		}
		return os.Symlink(target, dst)
	}
	if info.IsDir() {
		if err := os.Mkdir(dst, info.Mode().Perm()); err != nil {
			return err
		}
		entries, err := os.ReadDir(src)
		if err != nil {
			_ = os.RemoveAll(dst)
			return err
		}
		for _, entry := range entries {
			if err := CopyPathExclusive(filepath.Join(src, entry.Name()), filepath.Join(dst, entry.Name())); err != nil {
				_ = os.RemoveAll(dst)
				return err
			}
		}
		return nil
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("cannot copy special file %s", filepath.Base(src))
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, info.Mode().Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(dst)
		return err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		_ = os.Remove(dst)
		return err
	}
	return out.Close()
}

func (l *LocalBackend) Remove(_ context.Context, path string, expected *FileInfo) error {
	if err := verifyExpected(path, expected); err != nil {
		return err
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	l.InvalidateSearchCachePrefix(path)
	return nil
}

func (l *LocalBackend) RemoveAll(_ context.Context, path string, expected *FileInfo) error {
	if err := verifyExpected(path, expected); err != nil {
		return err
	}
	if err := os.RemoveAll(path); err != nil {
		return err
	}
	l.InvalidateSearchCachePrefix(path)
	return nil
}

func (l *LocalBackend) CountEntries(ctx context.Context, root string, limit int) (int, bool, error) {
	count := 0
	capped := false
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil || p == root {
			return nil
		}
		count++
		if count >= limit {
			capped = true
			return filepath.SkipAll
		}
		return nil
	})
	return count, capped, err
}

func (l *LocalBackend) Search(ctx context.Context, root, query string, opts search.Options, onBatch func([]search.Hit)) ([]search.Hit, bool, error) {
	return search.Run(l.searchCtx(ctx), root, query, opts, onBatch)
}

func (l *LocalBackend) BuildReplacePlan(ctx context.Context, root, query, replacement string, opts search.Options, dirtyOpen map[string]string) ([]search.ReplaceFile, error) {
	return search.BuildReplacePlan(l.toolCtx(ctx), root, query, replacement, opts, dirtyOpen)
}

func (l *LocalBackend) BatchReplaceWrite(ctx context.Context, files []ReplaceWriteFile) ([]ReplaceWriteOutcome, error) {
	outcomes := make([]ReplaceWriteOutcome, len(files))
	for i, f := range files {
		if ctx.Err() != nil {
			return outcomes, ctx.Err()
		}
		st, err := os.Lstat(f.Path)
		if err != nil || !st.Mode().IsRegular() {
			outcomes[i] = ReplaceWriteOutcome{Path: f.Path, Status: "stale"}
			continue
		}
		currentRaw, err := os.ReadFile(f.Path)
		if err != nil {
			outcomes[i] = ReplaceWriteOutcome{Path: f.Path, Status: "failed", Error: err.Error()}
			continue
		}
		if sha256.Sum256(currentRaw) != f.Hash {
			outcomes[i] = ReplaceWriteOutcome{Path: f.Path, Status: "stale"}
			continue
		}
		mode := st.Mode().Perm()
		if mode == 0 {
			mode = 0644
		}
		if err := WriteFileAtomic(f.Path, f.Content, mode); err != nil {
			outcomes[i] = ReplaceWriteOutcome{Path: f.Path, Status: "failed", Error: err.Error()}
			continue
		}
		l.InvalidateSearchCache([]string{f.Path}, false)
		outcomes[i] = ReplaceWriteOutcome{Path: f.Path, Status: "applied"}
	}
	return outcomes, nil
}

// WriteFileAtomic writes content to a sibling temporary file, fsyncs, and renames over path.
func WriteFileAtomic(path string, content []byte, mode os.FileMode) error {
	if mode == 0 {
		mode = 0644
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".sunbook-replace-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(mode); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(content); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Git delegation
func (l *LocalBackend) GitReadStatus(ctx context.Context, dir string) (gitservice.Status, error) {
	return gitservice.ReadStatus(l.toolCtx(ctx), dir)
}
func (l *LocalBackend) GitBranches(ctx context.Context, root string) ([]gitservice.Branch, error) {
	return gitservice.Branches(l.toolCtx(ctx), root)
}
func (l *LocalBackend) GitValidateBranch(ctx context.Context, root, name string) error {
	return gitservice.ValidateBranch(l.toolCtx(ctx), root, name)
}
func (l *LocalBackend) GitCreateBranch(ctx context.Context, root, name, from string, switchTo, track bool) error {
	return gitservice.CreateBranch(l.toolCtx(ctx), root, name, from, switchTo, track)
}
func (l *LocalBackend) GitSwitchBranch(ctx context.Context, root, name string) error {
	return gitservice.SwitchBranch(l.toolCtx(ctx), root, name)
}
func (l *LocalBackend) GitRenameBranch(ctx context.Context, root, oldName, newName string) error {
	return gitservice.RenameBranch(l.toolCtx(ctx), root, oldName, newName)
}
func (l *LocalBackend) GitDeleteBranch(ctx context.Context, root, name string) error {
	return gitservice.DeleteBranch(l.toolCtx(ctx), root, name)
}
func (l *LocalBackend) GitMergeBranch(ctx context.Context, root, ref string) error {
	return gitservice.MergeBranch(l.toolCtx(ctx), root, ref)
}
func (l *LocalBackend) GitAbortMerge(ctx context.Context, root string) error {
	return gitservice.AbortMerge(l.toolCtx(ctx), root)
}
func (l *LocalBackend) GitMergeInProgress(ctx context.Context, root string) bool {
	return gitservice.MergeInProgress(l.toolCtx(ctx), root)
}
func (l *LocalBackend) GitSetUpstream(ctx context.Context, root, name, upstream string) error {
	return gitservice.SetUpstream(l.toolCtx(ctx), root, name, upstream)
}
func (l *LocalBackend) GitStageFile(ctx context.Context, root string, f gitservice.File) error {
	return gitservice.StageFile(l.toolCtx(ctx), root, f)
}
func (l *LocalBackend) GitStageFiles(ctx context.Context, root string, files []gitservice.File) error {
	return gitservice.StageFiles(l.toolCtx(ctx), root, files)
}
func (l *LocalBackend) GitStageAll(ctx context.Context, root string) error {
	return gitservice.StageAll(l.toolCtx(ctx), root)
}
func (l *LocalBackend) GitUnstageFile(ctx context.Context, root string, f gitservice.File) error {
	return gitservice.UnstageFile(l.toolCtx(ctx), root, f)
}
func (l *LocalBackend) GitUnstageAll(ctx context.Context, root string) error {
	return gitservice.UnstageAll(l.toolCtx(ctx), root)
}
func (l *LocalBackend) GitCommit(ctx context.Context, root, message string) error {
	return gitservice.Commit(l.toolCtx(ctx), root, message)
}
func (l *LocalBackend) GitDiff(ctx context.Context, root string, f gitservice.File, staged bool) (string, error) {
	return gitservice.Diff(l.toolCtx(ctx), root, f, staged)
}
func (l *LocalBackend) GitCompare(ctx context.Context, root string, f gitservice.File, staged bool) (gitservice.Comparison, error) {
	return gitservice.Compare(l.toolCtx(ctx), root, f, staged)
}
func (l *LocalBackend) GitCompareRevision(ctx context.Context, root, hash string, f gitservice.CommitFile) (gitservice.Comparison, error) {
	return gitservice.CompareRevision(l.toolCtx(ctx), root, hash, f)
}
func (l *LocalBackend) GitLog(ctx context.Context, root, path string) ([]gitservice.Revision, error) {
	return gitservice.Log(l.toolCtx(ctx), root, path)
}
func (l *LocalBackend) GitCommitFiles(ctx context.Context, root, hash string) ([]gitservice.CommitFile, error) {
	return gitservice.CommitFiles(l.toolCtx(ctx), root, hash)
}
func (l *LocalBackend) GitShow(ctx context.Context, root, hash, path string) (string, error) {
	return gitservice.Show(l.toolCtx(ctx), root, hash, path)
}
func (l *LocalBackend) GitReadBaseContent(ctx context.Context, root, relPath string) (string, bool, error) {
	return gitservice.ReadBaseContent(l.toolCtx(ctx), root, relPath)
}
func (l *LocalBackend) GitBlameFile(ctx context.Context, root, relPath string) ([]gitservice.BlameLine, error) {
	return gitservice.BlameFile(l.toolCtx(ctx), root, relPath)
}
func (l *LocalBackend) GitStageHunk(ctx context.Context, root string, h gitservice.Hunk) error {
	return gitservice.StageHunk(l.toolCtx(ctx), root, h)
}
func (l *LocalBackend) GitUnstageHunk(ctx context.Context, root string, h gitservice.Hunk) error {
	return gitservice.UnstageHunk(l.toolCtx(ctx), root, h)
}
func (l *LocalBackend) GitDiscardHunk(ctx context.Context, root string, h gitservice.Hunk) error {
	return gitservice.DiscardHunk(l.toolCtx(ctx), root, h)
}
func (l *LocalBackend) GitListStashes(ctx context.Context, root string) ([]gitservice.StashEntry, error) {
	return gitservice.ListStashes(l.toolCtx(ctx), root)
}
func (l *LocalBackend) GitStashPush(ctx context.Context, root, message string) error {
	return gitservice.StashPush(l.toolCtx(ctx), root, message)
}
func (l *LocalBackend) GitStashPop(ctx context.Context, root, ref string) error {
	return gitservice.StashPop(l.toolCtx(ctx), root, ref)
}
func (l *LocalBackend) GitStashApply(ctx context.Context, root, ref string) error {
	return gitservice.StashApply(l.toolCtx(ctx), root, ref)
}
func (l *LocalBackend) GitStashDrop(ctx context.Context, root, ref string) error {
	return gitservice.StashDrop(l.toolCtx(ctx), root, ref)
}

func (l *LocalBackend) StartLSP(ctx context.Context, root string, server config.Server, onDiagnostics func(lsp.Diagnostics), onMessage func(string)) (*lsp.Client, error) {
	return l.StartLSPWithOptions(ctx, root, server, ToolExecOptions{}, onDiagnostics, onMessage)
}

func (l *LocalBackend) StartLSPWithOptions(ctx context.Context, root string, server config.Server, opts ToolExecOptions, onDiagnostics func(lsp.Diagnostics), onMessage func(string)) (*lsp.Client, error) {
	return lsp.StartWithOptions(ctx, root, server, lsp.StartOptions{
		Resolver:      l.resolverFor(ctx),
		Trusted:       opts.Trusted,
		PythonPath:    opts.PythonPath,
		ExtraPaths:    opts.ExtraPaths,
		ToolOverrides: opts.ToolOverrides,
	}, onDiagnostics, onMessage)
}

func (l *LocalBackend) StartACP(ctx context.Context, opts acp.StartOptions, handler acp.HostHandler) (*acp.Client, error) {
	if strings.TrimSpace(opts.Command) != "" {
		r := l.resolverFor(ctx)
		res, err := r.Resolve(toolpath.ResolveRequest{
			ToolID:            "acp:" + opts.AgentID,
			Primary:           toolpath.Candidate{Command: opts.Command},
			WorkspaceRoot:     opts.Root,
			Trusted:           true,
			AllowProjectLocal: true,
		})
		if err == nil && res.Path != "" {
			opts.Command = res.Path
			if res.EnvPATH != "" {
				hasPath := false
				for k := range opts.Env {
					if strings.EqualFold(k, "PATH") {
						hasPath = true
						break
					}
				}
				if !hasPath {
					envCopy := make(map[string]string, len(opts.Env)+1)
					for k, v := range opts.Env {
						envCopy[k] = v
					}
					envCopy["PATH"] = res.EnvPATH
					opts.Env = envCopy
				}
			}
		}
	}
	return acp.Start(ctx, opts, handler)
}

type limitedBuffer struct {
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	origLen := len(p)
	if b.buf.Len() < b.limit {
		avail := b.limit - b.buf.Len()
		if len(p) > avail {
			_, _ = b.buf.Write(p[:avail])
			b.truncated = true
		} else {
			_, _ = b.buf.Write(p)
		}
	} else if len(p) > 0 {
		b.truncated = true
	}
	return origLen, nil
}

func (l *LocalBackend) FormatExternal(ctx context.Context, req FormatRequest) (FormatResult, error) {
	timeoutSec, err := config.ValidateFormatterSpec(req.Command, req.Args, req.Env, req.TimeoutSec)
	if err != nil {
		return FormatResult{}, err
	}
	if len(req.Content) > config.MaxFormatterIOBytes {
		return FormatResult{}, fmt.Errorf("%s: input exceeds %d MiB limit", req.Command, config.MaxFormatterIOBytes/(1024*1024))
	}
	tctx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
	defer cancel()

	execCmd := req.Command
	var cmdEnv []string
	if !strings.HasPrefix(req.Command, "./") && !strings.HasPrefix(req.Command, "../") {
		r := l.resolverFor(tctx)
		toolID := ""
		if !filepath.IsAbs(req.Command) && !strings.ContainsRune(req.Command, os.PathSeparator) {
			toolID = req.Command
		}
		res, resolveErr := r.Resolve(toolpath.ResolveRequest{
			ToolID:            toolID,
			Primary:           toolpath.Candidate{Command: req.Command},
			WorkspaceRoot:     req.Root,
			Trusted:           req.Options.Trusted,
			AllowProjectLocal: true,
			PythonPath:        req.Options.PythonPath,
			ExtraPaths:        req.Options.ExtraPaths,
			ToolOverrides:     req.Options.ToolOverrides,
		})
		if resolveErr != nil {
			if errors.Is(resolveErr, toolpath.ErrNotFound) {
				return FormatResult{NotFound: true, ExitCode: -1}, nil
			}
			return FormatResult{}, fmt.Errorf("%s: %w", req.Command, resolveErr)
		}
		execCmd = res.Path
		cmdEnv = toolpath.ApplyEnv(os.Environ(), res.EnvPATH, r.ClientEnv(), req.Env)
	} else if len(req.Env) > 0 {
		cmdEnv = append([]string(nil), os.Environ()...)
		for k, v := range req.Env {
			cmdEnv = append(cmdEnv, k+"="+v)
		}
	}

	if err := toolpath.ValidateBatchExec(execCmd, req.Args); err != nil {
		return FormatResult{}, fmt.Errorf("%s: %w", req.Command, err)
	}
	cmd := exec.CommandContext(tctx, execCmd, req.Args...)
	if req.Root != "" {
		cmd.Dir = req.Root
	}
	if len(cmdEnv) > 0 {
		cmd.Env = cmdEnv
	}
	procHandle := newFormatProcHandle()
	configureFormatCmd(cmd, procHandle)
	cmd.WaitDelay = 500 * time.Millisecond
	cmd.Stdin = strings.NewReader(req.Content)

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return FormatResult{}, fmt.Errorf("%s: %w", req.Command, err)
	}
	stderrBuf := &limitedBuffer{limit: config.MaxFormatterStderrBytes}
	cmd.Stderr = stderrBuf

	if err := cmd.Start(); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return FormatResult{NotFound: true, ExitCode: -1}, nil
		}
		return FormatResult{}, fmt.Errorf("%s: %w", req.Command, err)
	}
	procHandle.attach(cmd)
	defer procHandle.close()

	outBytes, readErr := io.ReadAll(io.LimitReader(stdoutPipe, config.MaxFormatterIOBytes+1))
	overflow := len(outBytes) > config.MaxFormatterIOBytes
	if overflow {
		cancel()
		_, _ = io.Copy(io.Discard, stdoutPipe)
	}
	waitErr := cmd.Wait()
	if overflow {
		return FormatResult{}, fmt.Errorf("%s: formatted output exceeds %d MiB limit", req.Command, config.MaxFormatterIOBytes/(1024*1024))
	}
	if readErr != nil {
		return FormatResult{}, fmt.Errorf("%s: reading output: %w", req.Command, readErr)
	}

	exitCode := 0
	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else if errors.Is(ctx.Err(), context.Canceled) {
			return FormatResult{}, context.Canceled
		} else if tctx.Err() != nil {
			return FormatResult{}, fmt.Errorf("%s: timed out after %ds", req.Command, timeoutSec)
		} else {
			return FormatResult{}, fmt.Errorf("%s: %w", req.Command, waitErr)
		}
	}

	allowedCodes := req.ExitCodes
	if len(allowedCodes) == 0 {
		allowedCodes = []int{0}
	}
	stderrStr := strings.TrimSpace(stderrBuf.buf.String())
	if !slices.Contains(allowedCodes, exitCode) {
		if errors.Is(ctx.Err(), context.Canceled) {
			return FormatResult{Stderr: stderrStr, ExitCode: exitCode}, context.Canceled
		}
		if errors.Is(tctx.Err(), context.DeadlineExceeded) {
			return FormatResult{Stderr: stderrStr, ExitCode: exitCode}, fmt.Errorf("%s: timed out after %ds", req.Command, timeoutSec)
		}
		if stderrStr != "" {
			return FormatResult{Stderr: stderrStr, ExitCode: exitCode}, fmt.Errorf("%s: %s (exit %d)", req.Command, stderrStr, exitCode)
		}
		return FormatResult{ExitCode: exitCode}, fmt.Errorf("%s: exited with code %d", req.Command, exitCode)
	}

	out := string(outBytes)
	return FormatResult{
		Output:   out,
		Changed:  out != req.Content,
		Stderr:   stderrStr,
		ExitCode: exitCode,
	}, nil
}

func (l *LocalBackend) FormatRuff(ctx context.Context, root, filename, content string) (string, error) {
	return l.FormatRuffWithOptions(ctx, root, filename, content, ToolExecOptions{})
}

func (l *LocalBackend) FormatRuffWithOptions(ctx context.Context, root, filename, content string, opts ToolExecOptions) (string, error) {
	res, err := l.FormatExternal(ctx, FormatRequest{
		Root:       root,
		Filename:   filename,
		Content:    content,
		Command:    "ruff",
		Args:       []string{"format", "--stdin-filename", filename, "-"},
		TimeoutSec: config.DefaultFormatterTimeoutSec,
		Options:    opts,
	})
	if err != nil {
		return "", fmt.Errorf("ruff format: %w", err)
	}
	if res.NotFound {
		return "", fmt.Errorf("ruff format: %w", toolpath.ErrNotFound)
	}
	return res.Output, nil
}

func (l *LocalBackend) StartTerminal(_ context.Context, shell, dir string, w, h int, onOutput func([]byte), onExit func(error)) (*terminal.Session, error) {
	return terminal.Start(shell, dir, w, h, onOutput, onExit)
}

func (l *LocalBackend) StartTerminalWithOptions(_ context.Context, opts terminal.StartOptions) (*terminal.Session, error) {
	return terminal.StartWithOptions(opts)
}

func (l *LocalBackend) Doctor(ctx context.Context, cfg config.Config) (string, error) {
	return l.DoctorWithOptions(ctx, cfg, config.DoctorOptions{})
}

func (l *LocalBackend) DoctorWithOptions(ctx context.Context, cfg config.Config, opts config.DoctorOptions) (string, error) {
	if opts.Resolver == nil {
		opts.Resolver = l.resolverFor(ctx)
	}
	return config.DoctorWithOptions(cfg, opts), nil
}

func (l *LocalBackend) SystemMetrics(_ context.Context, diskPaths []string) (sysmetrics.Snapshot, error) {
	valid, diskErrs := sysmetrics.SanitizeDiskPathsPartial(diskPaths)
	l.metricsOnce.Do(func() {
		l.metrics = sysmetrics.NewCollector(150 * time.Millisecond)
	})
	return l.metrics.CollectWithDiskErrors(valid, diskErrs), nil
}

func (l *LocalBackend) LookPath(ctx context.Context, command string) (string, error) {
	return l.resolverFor(ctx).LookPath(command)
}

func (l *LocalBackend) ResolveTool(ctx context.Context, req toolpath.ResolveRequest) (toolpath.Resolution, error) {
	return l.resolverFor(ctx).Resolve(req)
}

func (l *LocalBackend) RefreshToolEnv(ctx context.Context) error {
	l.resolverFor(ctx).Refresh()
	return nil
}

func (l *LocalBackend) ListManagedTools(ctx context.Context, recipes []toolmgr.Recipe) ([]toolmgr.ToolInfo, error) {
	mgr := toolmgr.NewManager(l.effectiveToolsDir(), l.resolverFor(ctx), recipes, false)
	return mgr.ListTools(), nil
}

func (l *LocalBackend) InstallManagedTool(ctx context.Context, recipeID string, recipes []toolmgr.Recipe, useGHProxy bool, onProgress func(toolmgr.ProgressEvent)) (toolmgr.InstalledMeta, error) {
	r := l.resolverFor(ctx)
	mgr := toolmgr.NewManager(l.effectiveToolsDir(), r, recipes, useGHProxy)
	meta, err := mgr.Install(ctx, recipeID, onProgress)
	if err == nil {
		r.Refresh()
		if base := l.ToolResolver(); base != nil && base != r {
			base.Refresh()
		}
	}
	return meta, err
}

func (l *LocalBackend) UninstallManagedTool(ctx context.Context, recipeID string) error {
	r := l.resolverFor(ctx)
	mgr := toolmgr.NewManager(l.effectiveToolsDir(), r, nil, false)
	err := mgr.Uninstall(recipeID)
	if err == nil {
		r.Refresh()
		if base := l.ToolResolver(); base != nil && base != r {
			base.Refresh()
		}
	}
	return err
}

func (l *LocalBackend) RemoteProxyURL(_ context.Context) (string, error) {
	return "", ErrUnsupported
}

func (l *LocalBackend) NewWatcher() (Watcher, error) {
	return NewLocalWatcher()
}
