// Package protocol defines the JSON-RPC 2.0 wire schema, method names, and
// structured error codes shared between SunBook clients and remote servers.
package protocol

import (
	"errors"
	"fmt"
	"os"

	"github.com/sourcegraph/jsonrpc2"
	"sunbook/internal/config"
	"sunbook/internal/editor"
	gitservice "sunbook/internal/git"
	"sunbook/internal/search"
	"sunbook/internal/terminal"
	"sunbook/internal/toolmgr"
	"sunbook/internal/toolpath"
	"sunbook/internal/workspace"
)

const ProtocolVersion = 1

// Additive capability tokens negotiated during auth.hello while preserving
// ProtocolVersion = 1 compatibility with older remote sunbook-server binaries.
const (
	CapWatchV1        = "watch.v1"
	CapNetDialV1      = "net.dial.v1"
	CapNetDialOwnerV1 = "net.dial.owner.v1"
	CapNetPortsV1     = "net.ports.v1"
)

// Structured JSON-RPC error codes preserving OS and editor sentinel semantics.
const (
	CodeNotExist         int64 = -32001
	CodeExist            int64 = -32002
	CodeConflict         int64 = -32003
	CodeFileReplaced     int64 = -32004
	CodeUnauthorized     int64 = -32005
	CodeProtocolMismatch int64 = -32006
	CodePermission       int64 = -32007
	CodeToolNotFound     int64 = -32008
)

// Method names on Stream 0 JSON-RPC 2.0.
const (
	MethodAuthHello      = "auth.hello"
	MethodServerPing     = "server.ping"
	MethodServerShutdown = "server.shutdown"
	MethodDoctorCheck    = "doctor.check"

	MethodFSStat             = "fs.stat"
	MethodFSLstat            = "fs.lstat"
	MethodFSEvalSymlinks     = "fs.evalSymlinks"
	MethodFSReadDir          = "fs.readDir"
	MethodFSReadTree         = "fs.readTree"
	MethodFSListFiles        = "fs.listFiles"
	MethodFSOpenFile         = "fs.openFile"
	MethodFSSaveFile         = "fs.saveFile"
	MethodFSReadPreview      = "fs.readPreview"
	MethodFSBatchInspectDisk = "fs.batchInspectDisk"
	MethodFSCreateFile       = "fs.createFile"
	MethodFSMkdirAll         = "fs.mkdirAll"
	MethodFSRename           = "fs.rename"
	MethodFSCopy             = "fs.copy"
	MethodFSRemove           = "fs.remove"
	MethodFSRemoveAll        = "fs.removeAll"
	MethodFSCountEntries     = "fs.countEntries"

	MethodSearchStart       = "search.start"
	MethodSearchCancel      = "search.cancel"
	NotifySearchBatch       = "search.batch"
	NotifySearchDone        = "search.done"
	MethodReplaceBuildPlan  = "replace.buildPlan"
	MethodReplaceBatchWrite = "replace.batchWrite"

	MethodGitReadStatus      = "git.readStatus"
	MethodGitBranches        = "git.branches"
	MethodGitValidateBranch  = "git.validateBranch"
	MethodGitCreateBranch    = "git.createBranch"
	MethodGitSwitchBranch    = "git.switchBranch"
	MethodGitRenameBranch    = "git.renameBranch"
	MethodGitDeleteBranch    = "git.deleteBranch"
	MethodGitMergeBranch     = "git.mergeBranch"
	MethodGitAbortMerge      = "git.abortMerge"
	MethodGitMergeInProgress = "git.mergeInProgress"
	MethodGitSetUpstream     = "git.setUpstream"
	MethodGitStageFile       = "git.stageFile"
	MethodGitStageFiles      = "git.stageFiles"
	MethodGitStageAll        = "git.stageAll"
	MethodGitUnstageFile     = "git.unstageFile"
	MethodGitUnstageAll      = "git.unstageAll"
	MethodGitCommit          = "git.commit"
	MethodGitDiff            = "git.diff"
	MethodGitCompare         = "git.compare"
	MethodGitCompareRevision = "git.compareRevision"
	MethodGitLog             = "git.log"
	MethodGitCommitFiles     = "git.commitFiles"
	MethodGitShow            = "git.show"
	MethodGitReadBaseContent = "git.readBaseContent"
	MethodGitBlameFile       = "git.blameFile"
	MethodGitStageHunk       = "git.stageHunk"
	MethodGitUnstageHunk     = "git.unstageHunk"
	MethodGitDiscardHunk     = "git.discardHunk"
	MethodGitListStashes     = "git.listStashes"
	MethodGitStashPush       = "git.stashPush"
	MethodGitStashPop        = "git.stashPop"
	MethodGitStashApply      = "git.stashApply"
	MethodGitStashDrop       = "git.stashDrop"

	MethodLSPOpen        = "lsp.open"
	MethodLSPClose       = "lsp.close"
	NotifyLSPStderr      = "lsp.stderr"
	MethodACPOpen        = "acp.open"
	MethodACPClose       = "acp.close"
	NotifyACPStderr      = "acp.stderr"
	MethodFormatRuff     = "format.ruff"
	MethodFormatExternal = "format.external"
	MethodFormatCancel   = "format.cancel"

	MethodPTYOpen    = "pty.open"
	MethodPTYResize  = "pty.resize"
	MethodPTYClose   = "pty.close"
	MethodPTYInspect = "pty.inspect"

	MethodSysMetrics         = "sys.metrics"
	MethodHostLookPath       = "host.lookPath"
	MethodHostConfigureTools = "host.configureTools"
	MethodHostResolveTool    = "host.resolveTool"
	MethodHostRefreshToolEnv = "host.refreshToolEnv"
	MethodToolsList          = "tools.list"
	MethodToolsInstall       = "tools.install"
	MethodToolsCancel        = "tools.cancel"
	MethodToolsUninstall     = "tools.uninstall"
	NotifyToolsProgress      = "tools.progress"
	MethodNetDial            = "net.dial"
	MethodNetListPorts       = "net.listPorts"

	MethodWatchSync   = "watch.sync"
	MethodWatchClose  = "watch.close"
	NotifyWatchEvents = "watch.events"
)

// EncodeError maps Go sentinel errors to structured jsonrpc2.Error values.
func EncodeError(err error) *jsonrpc2.Error {
	if err == nil {
		return nil
	}
	var rpcErr *jsonrpc2.Error
	if errors.As(err, &rpcErr) {
		return rpcErr
	}
	code := int64(jsonrpc2.CodeInternalError)
	switch {
	case errors.Is(err, os.ErrNotExist):
		code = CodeNotExist
	case errors.Is(err, os.ErrExist):
		code = CodeExist
	case errors.Is(err, os.ErrPermission):
		code = CodePermission
	case errors.Is(err, editor.ErrConflict):
		code = CodeConflict
	case errors.Is(err, workspace.ErrFileReplaced):
		code = CodeFileReplaced
	case errors.Is(err, toolpath.ErrNotFound):
		code = CodeToolNotFound
	}
	return &jsonrpc2.Error{Code: code, Message: err.Error()}
}

// DecodeError restores Go sentinel errors from a jsonrpc2.Error response.
func DecodeError(err error) error {
	if err == nil {
		return nil
	}
	var rpcErr *jsonrpc2.Error
	if !errors.As(err, &rpcErr) {
		return err
	}
	switch rpcErr.Code {
	case jsonrpc2.CodeMethodNotFound:
		return fmt.Errorf("%s: %w", rpcErr.Message, workspace.ErrUnsupported)
	case CodeNotExist:
		return &os.PathError{Op: "remote", Path: rpcErr.Message, Err: os.ErrNotExist}
	case CodeExist:
		return &os.PathError{Op: "remote", Path: rpcErr.Message, Err: os.ErrExist}
	case CodePermission:
		return &os.PathError{Op: "remote", Path: rpcErr.Message, Err: os.ErrPermission}
	case CodeConflict:
		return editor.ErrConflict
	case CodeFileReplaced:
		return workspace.ErrFileReplaced
	case CodeToolNotFound:
		return &toolpath.NotFoundError{Primary: rpcErr.Message}
	}
	return errors.New(rpcErr.Message)
}

// Handshake
type AuthHelloParams struct {
	ProtocolVersion int      `json:"protocolVersion"`
	ClientBuildID   string   `json:"clientBuildID"`
	Token           string   `json:"token"`
	Capabilities    []string `json:"capabilities,omitempty"`
}

type AuthHelloResult struct {
	ProtocolVersion int      `json:"protocolVersion"`
	ServerVersion   string   `json:"serverVersion"`
	ServerBuildID   string   `json:"serverBuildID"`
	OS              string   `json:"os"`
	Arch            string   `json:"arch"`
	Home            string   `json:"home"`
	Shell           string   `json:"shell"`
	Hostname        string   `json:"hostname"`
	PID             int      `json:"pid"`
	Capabilities    []string `json:"capabilities,omitempty"`
}

// Filesystem payloads
type PathParams struct {
	Path string `json:"path"`
}

type StringResult struct {
	Value string `json:"value"`
}

type BoolResult struct {
	Value bool `json:"value"`
}

type ReadTreeParams struct {
	Root     string          `json:"root"`
	Expanded map[string]bool `json:"expanded"`
	Limit    int             `json:"limit"`
}

type ReadTreeResult struct {
	Entries   []workspace.TreeEntry `json:"entries"`
	Truncated bool                  `json:"truncated"`
}

type ListFilesResult struct {
	Files []string `json:"files"`
}

type OpenFileResult struct {
	ResolvedPath string           `json:"resolvedPath"`
	Data         []byte           `json:"data"`
	Exists       bool             `json:"exists"`
	State        editor.DiskState `json:"state"`
}

type SaveFileParams struct {
	Path         string   `json:"path"`
	Content      []byte   `json:"content"`
	ExpectedHash [32]byte `json:"expectedHash"`
	Existed      bool     `json:"existed"`
	Force        bool     `json:"force"`
}

type SaveFileResult struct {
	State editor.DiskState `json:"state"`
}

type ReadPreviewParams struct {
	Path     string `json:"path"`
	MaxBytes int64  `json:"maxBytes"`
}

type BatchInspectDiskParams struct {
	Requests []workspace.DiskInspectRequest `json:"requests"`
}

type BatchInspectDiskResult struct {
	Results []workspace.DiskInspectResult `json:"results"`
}

type MkdirAllParams struct {
	Path string      `json:"path"`
	Perm os.FileMode `json:"perm"`
}

type SrcDstExpectedParams struct {
	Src      string              `json:"src"`
	Dst      string              `json:"dst"`
	Expected *workspace.FileInfo `json:"expected,omitempty"`
}

type PathExpectedParams struct {
	Path     string              `json:"path"`
	Expected *workspace.FileInfo `json:"expected,omitempty"`
}

type CountEntriesParams struct {
	Root  string `json:"root"`
	Limit int    `json:"limit"`
}

type CountEntriesResult struct {
	Count  int  `json:"count"`
	Capped bool `json:"capped"`
}

// Search & Replace payloads
type SearchStartParams struct {
	SearchID uint64         `json:"searchID"`
	Root     string         `json:"root"`
	Query    string         `json:"query"`
	Options  search.Options `json:"options"`
}

type SearchCancelParams struct {
	SearchID uint64 `json:"searchID"`
}

type SearchBatchNotification struct {
	SearchID uint64       `json:"searchID"`
	Hits     []search.Hit `json:"hits"`
}

type SearchDoneNotification struct {
	SearchID  uint64       `json:"searchID"`
	Hits      []search.Hit `json:"hits"`
	Truncated bool         `json:"truncated"`
	Error     string       `json:"error,omitempty"`
}

type ReplaceBuildPlanParams struct {
	Root        string            `json:"root"`
	Query       string            `json:"query"`
	Replacement string            `json:"replacement"`
	Options     search.Options    `json:"options"`
	DirtyOpen   map[string]string `json:"dirtyOpen,omitempty"`
}

type ReplaceBuildPlanResult struct {
	Files []search.ReplaceFile `json:"files"`
}

type ReplaceBatchWriteParams struct {
	Files []workspace.ReplaceWriteFile `json:"files"`
}

type ReplaceBatchWriteResult struct {
	Outcomes []workspace.ReplaceWriteOutcome `json:"outcomes"`
}

// Git payloads
type GitRootParams struct {
	Root string `json:"root"`
}

type GitNameParams struct {
	Root string `json:"root"`
	Name string `json:"name"`
}

type GitCreateBranchParams struct {
	Root     string `json:"root"`
	Name     string `json:"name"`
	From     string `json:"from"`
	SwitchTo bool   `json:"switchTo"`
	Track    bool   `json:"track"`
}

type GitRenameBranchParams struct {
	Root    string `json:"root"`
	OldName string `json:"oldName"`
	NewName string `json:"newName"`
}

type GitSetUpstreamParams struct {
	Root     string `json:"root"`
	Name     string `json:"name"`
	Upstream string `json:"upstream"`
}

type GitFileParams struct {
	Root   string          `json:"root"`
	File   gitservice.File `json:"file"`
	Staged bool            `json:"staged,omitempty"`
}

type GitFilesParams struct {
	Root  string            `json:"root"`
	Files []gitservice.File `json:"files"`
}

type GitCommitParams struct {
	Root    string `json:"root"`
	Message string `json:"message"`
}

type GitCompareRevisionParams struct {
	Root string                `json:"root"`
	Hash string                `json:"hash"`
	File gitservice.CommitFile `json:"file"`
}

type GitLogParams struct {
	Root string `json:"root"`
	Path string `json:"path"`
}

type GitShowParams struct {
	Root string `json:"root"`
	Hash string `json:"hash"`
	Path string `json:"path"`
}

type GitRelPathParams struct {
	Root    string `json:"root"`
	RelPath string `json:"relPath"`
}

type GitReadBaseResult struct {
	Content string `json:"content"`
	Tracked bool   `json:"tracked"`
}

type GitHunkParams struct {
	Root string          `json:"root"`
	Hunk gitservice.Hunk `json:"hunk"`
}

type GitStashRefParams struct {
	Root string `json:"root"`
	Ref  string `json:"ref"`
}

// LSP & Format payloads
type LSPOpenParams struct {
	StreamID uint32                    `json:"streamID"`
	Root     string                    `json:"root"`
	Server   config.Server             `json:"server"`
	Options  workspace.ToolExecOptions `json:"options,omitempty"`
}

type LSPOpenResult struct {
	ID              uint64          `json:"id"`
	ResolvedPath    string          `json:"resolvedPath,omitempty"`
	ResolvedSource  toolpath.Source `json:"resolvedSource,omitempty"`
	ResolvedDetail  string          `json:"resolvedDetail,omitempty"`
	ResolvedCommand string          `json:"resolvedCommand,omitempty"`
	UsedFallback    bool            `json:"usedFallback,omitempty"`
}

type LSPCloseParams struct {
	ID       uint64 `json:"id,omitempty"`
	StreamID uint32 `json:"streamID,omitempty"`
}

type LSPStderrNotification struct {
	StreamID uint32 `json:"streamID"`
	Data     string `json:"data"`
}

// ACP payloads
type ACPOpenParams struct {
	StreamID uint32            `json:"streamID"`
	Root     string            `json:"root"`
	Command  string            `json:"command"`
	Args     []string          `json:"args,omitempty"`
	Env      map[string]string `json:"env,omitempty"`
}

type ACPOpenResult struct {
	ID uint64 `json:"id"`
}

type ACPCloseParams struct {
	ID       uint64 `json:"id,omitempty"`
	StreamID uint32 `json:"streamID,omitempty"`
}

type ACPStderrNotification struct {
	StreamID uint32 `json:"streamID"`
	Data     string `json:"data"`
}

type FormatRuffParams struct {
	Root     string                    `json:"root"`
	Filename string                    `json:"filename"`
	Content  string                    `json:"content"`
	Options  workspace.ToolExecOptions `json:"options,omitempty"`
}

type FormatExternalParams struct {
	FormatID uint64 `json:"formatID,omitempty"`
	workspace.FormatRequest
}

type FormatCancelParams struct {
	FormatID uint64 `json:"formatID"`
}

type FormatExternalResult = workspace.FormatResult

// PTY payloads
type PTYOpenParams struct {
	StreamID uint32   `json:"streamID"`
	Shell    string   `json:"shell"`
	Args     []string `json:"args,omitempty"`
	Env      []string `json:"env,omitempty"`
	Dir      string   `json:"dir"`
	Width    int      `json:"width"`
	Height   int      `json:"height"`
}

type PTYOpenResult struct {
	ID    uint64 `json:"id"`
	Shell string `json:"shell"`
}

type PTYResizeParams struct {
	ID     uint64 `json:"id"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

type PTYCloseParams struct {
	ID uint64 `json:"id"`
}

type PTYInspectParams struct {
	ID    uint64 `json:"id"`
	Shell string `json:"shell"`
	Title string `json:"title,omitempty"`
}

type PTYInspectResult struct {
	Inspection terminal.Inspection `json:"inspection"`
}

// Host System Metrics, Binary Probing & Network Forwarding payloads
type SysMetricsParams struct {
	DiskPaths []string `json:"diskPaths,omitempty"`
}

type LookPathResult struct {
	Found bool   `json:"found"`
	Path  string `json:"path,omitempty"`
	Error string `json:"error,omitempty"`
}

type HostConfigureToolsParams struct {
	ExtraPaths     []string          `json:"extraPaths,omitempty"`
	ToolOverrides  map[string]string `json:"toolOverrides,omitempty"`
	ShellProbeMode string            `json:"shellProbeMode,omitempty"`
	DetectMason    *bool             `json:"detectMason,omitempty"`
}

type ResolveToolParams struct {
	Request toolpath.ResolveRequest `json:"request"`
}

type ResolveToolResult struct {
	Found      bool                `json:"found"`
	Resolution toolpath.Resolution `json:"resolution,omitempty"`
	Error      string              `json:"error,omitempty"`
	NotFound   bool                `json:"notFound,omitempty"`
	Candidates []string            `json:"candidates,omitempty"`
	Attempts   []toolpath.Attempt  `json:"attempts,omitempty"`
}

type ToolsListParams struct {
	Recipes         []toolmgr.Recipe `json:"recipes,omitempty"`
	RecipesProvided bool             `json:"recipesProvided,omitempty"`
}

type ToolsListResult struct {
	Tools []toolmgr.ToolInfo `json:"tools"`
}

type ToolsInstallParams struct {
	InstallID       uint64           `json:"installID"`
	RecipeID        string           `json:"recipeID"`
	Recipes         []toolmgr.Recipe `json:"recipes,omitempty"`
	RecipesProvided bool             `json:"recipesProvided,omitempty"`
	UseGHProxy      bool             `json:"useGHProxy,omitempty"`
}

type ToolsCancelParams struct {
	InstallID uint64 `json:"installID"`
}

type ToolsInstallResult struct {
	Meta toolmgr.InstalledMeta `json:"meta"`
}

type ToolsUninstallParams struct {
	RecipeID string `json:"recipeID"`
}

type ToolsProgressNotification struct {
	InstallID uint64                `json:"installID"`
	Event     toolmgr.ProgressEvent `json:"event"`
}

type NetDialParams struct {
	StreamID           uint32 `json:"streamID"`
	Network            string `json:"network"`
	Address            string `json:"address"`
	RequireOwnedBySelf bool   `json:"requireOwnedBySelf,omitempty"`
}

type NetListPortsParams struct {
	IncludeSystem bool `json:"includeSystem,omitempty"`
}

type NetListPortsResult struct {
	Ports   []workspace.RemoteListeningPort `json:"ports"`
	Source  string                          `json:"source,omitempty"`
	Limited bool                            `json:"limited,omitempty"`
}

// Remote Filesystem Watching payloads
type WatchSyncParams struct {
	WatcherID    uint64   `json:"watcherID,omitempty"`
	SyncID       uint64   `json:"syncID"`
	PriorityDirs []string `json:"priorityDirs,omitempty"`
	GitRoot      string   `json:"gitRoot,omitempty"`
	Dirs         []string `json:"dirs,omitempty"`
}

type WatchCloseParams struct {
	WatcherID uint64 `json:"watcherID,omitempty"`
	SyncID    uint64 `json:"syncID,omitempty"`
}

type WatchSyncResult struct {
	SyncID   uint64   `json:"syncID"`
	Watched  int      `json:"watched"`
	Degraded bool     `json:"degraded"`
	MaxDirs  int      `json:"maxDirs"`
	GitDirs  []string `json:"gitDirs,omitempty"`
}

type WatchWireEvent struct {
	Path string                   `json:"path"`
	Op   workspace.WatchOp        `json:"op"`
	Kind workspace.WatchEntryKind `json:"kind,omitempty"`
}

type WatchEventsNotification struct {
	Seq      uint64           `json:"seq"`
	Events   []WatchWireEvent `json:"events,omitempty"`
	Overflow bool             `json:"overflow,omitempty"`
	Degraded bool             `json:"degraded,omitempty"`
}

// Doctor
type DoctorParams struct {
	Config    config.Config `json:"config"`
	Root      string        `json:"root,omitempty"`
	Trusted   bool          `json:"trusted,omitempty"`
	HostAlias string        `json:"hostAlias,omitempty"`
}
