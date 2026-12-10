// Package workspace abstracts local and remote SSH workspaces behind a single
// Backend interface so the UI event loop, editor buffers, explorer, search,
// git, LSP, and terminal tabs operate identically over local or remote hosts.
package workspace

import (
	"context"
	"os"
	"strings"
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

// SearchCacheInvalidator is an optional Backend extension implemented by
// LocalBackend so agent file writes and UI watcher events synchronously
// invalidate warm in-memory workspace search/tree caches.
type SearchCacheInvalidator interface {
	InvalidateSearchCache(paths []string, treeDirty bool)
	InvalidateSearchCachePrefix(dirPath string)
	InvalidateSearchCacheAll()
}

// ConnState describes the live connection state of a workspace backend.
type ConnState string

const (
	StateLocal        ConnState = "local"
	StateConnecting   ConnState = "connecting"
	StateConnected    ConnState = "connected"
	StateReconnecting ConnState = "reconnecting"
	StateDisconnected ConnState = "disconnected"
)

// Target identifies where a workspace runs.
type Target struct {
	IsRemote      bool     `json:"isRemote,omitempty"`
	Host          string   `json:"host,omitempty"`
	DisplayHost   string   `json:"displayHost,omitempty"`
	User          string   `json:"user,omitempty"`
	Port          int      `json:"port,omitempty"`
	OS            string   `json:"os,omitempty"`
	Arch          string   `json:"arch,omitempty"`
	Home          string   `json:"home,omitempty"`
	Shell         string   `json:"shell,omitempty"`
	ServerVersion string   `json:"serverVersion,omitempty"`
	ServerPID     int      `json:"serverPID,omitempty"`
	Capabilities  []string `json:"capabilities,omitempty"`
}

// Authority returns a canonical host identifier suitable for session and
// workspace trust key namespacing (e.g., "alice@devbox:2222" or "devbox").
func (t Target) Authority() string {
	if !t.IsRemote {
		return ""
	}
	if t.DisplayHost != "" {
		return t.DisplayHost
	}
	return t.Host
}

// HostKey returns the SSH host alias/hostname used to index ssh.hosts
// configuration overrides (e.g., "devbox" for "alice@devbox:2222"), or "" for
// local workspaces. Use Authority() for session, trust, and display identity.
func (t Target) HostKey() string {
	if !t.IsRemote {
		return ""
	}
	if h := strings.TrimSpace(t.Host); h != "" {
		return h
	}
	return t.Authority()
}

// FileInfo is a serializable snapshot of os.FileInfo.
type FileInfo struct {
	Name            string          `json:"name"`
	Size            int64           `json:"size"`
	Mode            os.FileMode     `json:"mode"`
	ModTimeUnixNano int64           `json:"modTimeUnixNano"`
	IsDir           bool            `json:"isDir"`
	IsSymlink       bool            `json:"isSymlink"`
	IsRegular       bool            `json:"isRegular"`
	Meta            editor.FileMeta `json:"meta"`
}

func (fi FileInfo) ModTime() time.Time { return time.Unix(0, fi.ModTimeUnixNano) }

func (fi FileInfo) SameFile(other FileInfo) bool {
	return editor.NewDiskState(fi.Meta, [32]byte{}).SameMetadata(editor.NewDiskState(other.Meta, [32]byte{}))
}

// DirEntry describes one child returned by ReadDir.
type DirEntry struct {
	Name      string      `json:"name"`
	IsDir     bool        `json:"isDir"`
	IsSymlink bool        `json:"isSymlink"`
	Mode      os.FileMode `json:"mode"`
}

// TreeEntry describes one flattened row of the Explorer tree.
type TreeEntry struct {
	Path  string `json:"path"`
	Name  string `json:"name"`
	Depth int    `json:"depth"`
	Dir   bool   `json:"dir"`
}

// PreviewData holds bounded file content for Quick Open / Symbols / References preview.
type PreviewData struct {
	Data            []byte `json:"data"`
	Truncated       bool   `json:"truncated"`
	Size            int64  `json:"size"`
	ModTimeUnixNano int64  `json:"modTimeUnixNano"`
}

// DiskInspectRequest requests metadata or full hash inspection for one open file.
type DiskInspectRequest struct {
	Path     string           `json:"path"`
	Previous editor.DiskState `json:"previous"`
	Full     bool             `json:"full"`
}

// DiskInspectResult holds the inspection outcome for one open file.
type DiskInspectResult struct {
	State    editor.DiskState `json:"state"`
	NotExist bool             `json:"notExist,omitempty"`
	Conflict bool             `json:"conflict,omitempty"`
	Error    string           `json:"error,omitempty"`
}

// ReplaceWriteFile describes one closed file to replace atomically if its hash matches.
type ReplaceWriteFile struct {
	Path    string      `json:"path"`
	Hash    [32]byte    `json:"hash"`
	Content []byte      `json:"content"`
	Mode    os.FileMode `json:"mode"`
}

// ReplaceWriteOutcome reports per-file status from BatchReplaceWrite.
type ReplaceWriteOutcome struct {
	Path   string `json:"path"`
	Status string `json:"status"` // "applied", "stale", "failed"
	Error  string `json:"error,omitempty"`
}

// WatchOp is a bitmask of filesystem change kinds reported by Watcher.
type WatchOp uint8

const (
	WatchCreate WatchOp = 1 << iota
	WatchWrite
	WatchRemove
	WatchRename
)

// WatchEntryKind optionally identifies the host-side entry type of a changed
// path (populated by remote watchers at flush time so clients never need local
// os.Stat or synchronous RPCs on the UI thread).
type WatchEntryKind uint8

const (
	WatchEntryUnknown WatchEntryKind = 0
	WatchEntryRegular WatchEntryKind = 1
	WatchEntryDir     WatchEntryKind = 2
	WatchEntryMissing WatchEntryKind = 3
)

// WatchEvent describes coalesced filesystem changes for one path.
type WatchEvent struct {
	Path string
	Op   WatchOp
	Kind WatchEntryKind
}

// WatchBatch delivers a debounced batch of filesystem events to the UI loop.
type WatchBatch struct {
	Events   []WatchEvent
	Overflow bool
}

// WatchSyncSpec groups watched directories by priority tier and allows the host
// backend to resolve Git metadata directories locally (including worktrees).
type WatchSyncSpec struct {
	PriorityDirs []string
	GitRoot      string
	Dirs         []string
}

// WatcherStatus describes the live health and host-resolved Git metadata dirs
// of an asynchronous watcher (such as RemoteWatcher).
type WatcherStatus struct {
	Watched     int
	Degraded    bool
	Unsupported bool
	GitDirs     []string
}

// Watcher observes a bounded set of directories for filesystem changes.
type Watcher interface {
	SyncDirs(dirs []string) (watched int, degraded bool)
	Events() <-chan WatchBatch
	Close() error
}

// SpecWatcher is an optional Watcher extension implemented by remote watchers
// to support non-blocking tiered synchronization, host-side Git dir resolution,
// and async status callbacks.
type SpecWatcher interface {
	Watcher
	SyncSpec(spec WatchSyncSpec) (watched int, degraded bool)
	SetStatusListener(fn func(WatcherStatus))
}

// ToolExecOptions supplies workspace trust and per-host tool overrides for
// LSP servers and dev tools (such as formatters).
type ToolExecOptions struct {
	Trusted       bool              `json:"trusted,omitempty"`
	PythonPath    string            `json:"pythonPath,omitempty"`
	ExtraPaths    []string          `json:"extraPaths,omitempty"`
	ToolOverrides map[string]string `json:"toolOverrides,omitempty"`
}

// FormatRequest describes a generic, shell-free external stdin->stdout
// formatting execution on the workspace host.
type FormatRequest struct {
	Root       string            `json:"root"`
	Filename   string            `json:"filename"`
	Content    string            `json:"content"`
	Command    string            `json:"command"`
	Args       []string          `json:"args,omitempty"`
	Env        map[string]string `json:"env,omitempty"`
	TimeoutSec int               `json:"timeoutSec,omitempty"`
	ExitCodes  []int             `json:"exitCodes,omitempty"`
	Options    ToolExecOptions   `json:"options,omitempty"`
}

// FormatResult reports the outcome of FormatExternal.
type FormatResult struct {
	Output   string `json:"output"`
	Changed  bool   `json:"changed"`
	Stderr   string `json:"stderr,omitempty"`
	ExitCode int    `json:"exitCode"`
	NotFound bool   `json:"notFound,omitempty"`
}

// Backend defines every host-side capability required by the SunBook UI.
type Backend interface {
	Target() Target
	ConnState() ConnState
	SetStateListener(fn func(ConnState, string))
	SessionKey(root string) string
	TrustKey(dir string) string
	HomeDir(ctx context.Context) (string, error)
	Close() error

	// Filesystem & Document storage
	FileStore() editor.FileStore
	Stat(ctx context.Context, path string) (FileInfo, error)
	Lstat(ctx context.Context, path string) (FileInfo, error)
	EvalSymlinks(ctx context.Context, path string) (string, error)
	ReadDir(ctx context.Context, dir string) ([]DirEntry, error)
	ReadTree(ctx context.Context, root string, expanded map[string]bool, limit int) ([]TreeEntry, bool, error)
	ListFiles(ctx context.Context, root string) ([]string, error)
	ReadPreview(ctx context.Context, path string, maxBytes int64) (PreviewData, error)
	BatchInspectDisk(ctx context.Context, reqs []DiskInspectRequest) ([]DiskInspectResult, error)
	CreateFile(ctx context.Context, path string) error
	MkdirAll(ctx context.Context, path string, perm os.FileMode) error
	Rename(ctx context.Context, src, dst string, expected *FileInfo) error
	Copy(ctx context.Context, src, dst string, expected *FileInfo) error
	Remove(ctx context.Context, path string, expected *FileInfo) error
	RemoveAll(ctx context.Context, path string, expected *FileInfo) error
	CountEntries(ctx context.Context, root string, limit int) (int, bool, error)

	// Workspace Search & Replace
	Search(ctx context.Context, root, query string, opts search.Options, onBatch func([]search.Hit)) ([]search.Hit, bool, error)
	BuildReplacePlan(ctx context.Context, root, query, replacement string, opts search.Options, dirtyOpen map[string]string) ([]search.ReplaceFile, error)
	BatchReplaceWrite(ctx context.Context, files []ReplaceWriteFile) ([]ReplaceWriteOutcome, error)

	// Git
	GitReadStatus(ctx context.Context, dir string) (gitservice.Status, error)
	GitBranches(ctx context.Context, root string) ([]gitservice.Branch, error)
	GitValidateBranch(ctx context.Context, root, name string) error
	GitCreateBranch(ctx context.Context, root, name, from string, switchTo, track bool) error
	GitSwitchBranch(ctx context.Context, root, name string) error
	GitRenameBranch(ctx context.Context, root, oldName, newName string) error
	GitDeleteBranch(ctx context.Context, root, name string) error
	GitMergeBranch(ctx context.Context, root, ref string) error
	GitAbortMerge(ctx context.Context, root string) error
	GitMergeInProgress(ctx context.Context, root string) bool
	GitSetUpstream(ctx context.Context, root, name, upstream string) error
	GitStageFile(ctx context.Context, root string, f gitservice.File) error
	GitStageFiles(ctx context.Context, root string, files []gitservice.File) error
	GitStageAll(ctx context.Context, root string) error
	GitUnstageFile(ctx context.Context, root string, f gitservice.File) error
	GitUnstageAll(ctx context.Context, root string) error
	GitCommit(ctx context.Context, root, message string) error
	GitDiff(ctx context.Context, root string, f gitservice.File, staged bool) (string, error)
	GitCompare(ctx context.Context, root string, f gitservice.File, staged bool) (gitservice.Comparison, error)
	GitCompareRevision(ctx context.Context, root, hash string, f gitservice.CommitFile) (gitservice.Comparison, error)
	GitLog(ctx context.Context, root, path string) ([]gitservice.Revision, error)
	GitCommitFiles(ctx context.Context, root, hash string) ([]gitservice.CommitFile, error)
	GitShow(ctx context.Context, root, hash, path string) (string, error)
	GitReadBaseContent(ctx context.Context, root, relPath string) (string, bool, error)
	GitBlameFile(ctx context.Context, root, relPath string) ([]gitservice.BlameLine, error)
	GitStageHunk(ctx context.Context, root string, h gitservice.Hunk) error
	GitUnstageHunk(ctx context.Context, root string, h gitservice.Hunk) error
	GitDiscardHunk(ctx context.Context, root string, h gitservice.Hunk) error
	GitListStashes(ctx context.Context, root string) ([]gitservice.StashEntry, error)
	GitStashPush(ctx context.Context, root, message string) error
	GitStashPop(ctx context.Context, root, ref string) error
	GitStashApply(ctx context.Context, root, ref string) error
	GitStashDrop(ctx context.Context, root, ref string) error

	// Language Servers & Formatting
	StartLSP(ctx context.Context, root string, server config.Server, onDiagnostics func(lsp.Diagnostics), onMessage func(string)) (*lsp.Client, error)
	StartLSPWithOptions(ctx context.Context, root string, server config.Server, opts ToolExecOptions, onDiagnostics func(lsp.Diagnostics), onMessage func(string)) (*lsp.Client, error)
	FormatExternal(ctx context.Context, req FormatRequest) (FormatResult, error)
	FormatRuff(ctx context.Context, root, filename, content string) (string, error)
	FormatRuffWithOptions(ctx context.Context, root, filename, content string, opts ToolExecOptions) (string, error)

	// Native ACP Coding Agents
	StartACP(ctx context.Context, opts acp.StartOptions, handler acp.HostHandler) (*acp.Client, error)

	// Integrated Terminal
	StartTerminal(ctx context.Context, shell, dir string, w, h int, onOutput func([]byte), onExit func(error)) (*terminal.Session, error)
	StartTerminalWithOptions(ctx context.Context, opts terminal.StartOptions) (*terminal.Session, error)

	// Dependency & Environment Check
	Doctor(ctx context.Context, cfg config.Config) (string, error)
	DoctorWithOptions(ctx context.Context, cfg config.Config, opts config.DoctorOptions) (string, error)

	// Layered Tool Resolution & Isolated Managed Tool Installer
	ConfigureTools(cfg toolpath.ResolverConfig, toolsDir string)
	ToolResolver() *toolpath.Resolver
	ResolveTool(ctx context.Context, req toolpath.ResolveRequest) (toolpath.Resolution, error)
	RefreshToolEnv(ctx context.Context) error
	ListManagedTools(ctx context.Context, recipes []toolmgr.Recipe) ([]toolmgr.ToolInfo, error)
	InstallManagedTool(ctx context.Context, recipeID string, recipes []toolmgr.Recipe, useGHProxy bool, onProgress func(toolmgr.ProgressEvent)) (toolmgr.InstalledMeta, error)
	UninstallManagedTool(ctx context.Context, recipeID string) error

	// Host System Metrics, Binary Probing & Optional Remote Network Proxy
	SystemMetrics(ctx context.Context, diskPaths []string) (sysmetrics.Snapshot, error)
	LookPath(ctx context.Context, command string) (string, error)
	RemoteProxyURL(ctx context.Context) (string, error)

	// Event-driven filesystem watching (returns nil, nil when unsupported, e.g. remote polling fallback).
	NewWatcher() (Watcher, error)
}
