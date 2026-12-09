package server

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sourcegraph/jsonrpc2"
	"sunbook/internal/config"
	"sunbook/internal/remote/mux"
	"sunbook/internal/remote/protocol"
	"sunbook/internal/search"
	"sunbook/internal/sysmetrics"
	"sunbook/internal/terminal"
	"sunbook/internal/toolmgr"
	"sunbook/internal/toolpath"
	"sunbook/internal/workspace"
)

func unmarshalParams(req *jsonrpc2.Request, dst any) error {
	if req.Params == nil {
		return errors.New("missing params")
	}
	return json.Unmarshal(*req.Params, dst)
}

// Handle dispatches JSON-RPC 2.0 requests on Stream 0.
func (c *clientSession) Handle(ctx context.Context, conn *jsonrpc2.Conn, req *jsonrpc2.Request) {
	result, err := c.dispatch(ctx, req)
	if req.Notif {
		return
	}
	if err != nil {
		_ = conn.ReplyWithError(ctx, req.ID, protocol.EncodeError(err))
		return
	}
	_ = conn.Reply(ctx, req.ID, result)
}

func (c *clientSession) dispatch(ctx context.Context, req *jsonrpc2.Request) (any, error) {
	switch req.Method {
	case protocol.MethodServerPing:
		return protocol.BoolResult{Value: true}, nil
	case protocol.MethodAuthHello:
		var p protocol.AuthHelloParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, &jsonrpc2.Error{Code: jsonrpc2.CodeInvalidParams, Message: err.Error()}
		}
		if p.ProtocolVersion != protocol.ProtocolVersion {
			return nil, &jsonrpc2.Error{
				Code:    protocol.CodeProtocolMismatch,
				Message: fmt.Sprintf("protocol mismatch: client=%d server=%d", p.ProtocolVersion, protocol.ProtocolVersion),
			}
		}
		if subtle.ConstantTimeCompare([]byte(p.Token), []byte(c.srv.token)) != 1 {
			return nil, &jsonrpc2.Error{Code: protocol.CodeUnauthorized, Message: "invalid server authentication token"}
		}
		c.authed.Store(true)
		home, _ := os.UserHomeDir()
		host, _ := os.Hostname()
		caps := []string{
			protocol.CapWatchV1,
			protocol.CapNetDialV1,
			protocol.CapNetPortsV1,
		}
		if c.srv.portProbe != nil && c.srv.portProbe.supportsOwnerVerification() {
			caps = append(caps, protocol.CapNetDialOwnerV1)
		}
		return protocol.AuthHelloResult{
			ProtocolVersion: protocol.ProtocolVersion,
			ServerVersion:   c.srv.opts.Version,
			ServerBuildID:   c.srv.opts.BuildID,
			OS:              runtime.GOOS,
			Arch:            runtime.GOARCH,
			Home:            home,
			Shell:           defaultShell(),
			Hostname:        host,
			PID:             os.Getpid(),
			Capabilities:    caps,
		}, nil
	}

	if !c.authed.Load() {
		return nil, &jsonrpc2.Error{Code: protocol.CodeUnauthorized, Message: "authentication required"}
	}

	local := c.srv.local
	ctx = toolpath.WithResolver(ctx, c.toolResolver())
	switch req.Method {
	case protocol.MethodServerShutdown:
		go c.srv.Close()
		return protocol.BoolResult{Value: true}, nil

	case protocol.MethodDoctorCheck:
		var p protocol.DoctorParams
		_ = unmarshalParams(req, &p)
		if p.Config.Shell == "" {
			p.Config.Shell = defaultShell()
		}
		text, err := local.DoctorWithOptions(ctx, p.Config, config.DoctorOptions{
			WorkspaceRoot: p.Root,
			Trusted:       p.Trusted,
			HostAlias:     p.HostAlias,
		})
		if err != nil {
			return nil, err
		}
		return protocol.StringResult{Value: formatServerDoctor(text, c.srv.opts)}, nil

	// Filesystem
	case protocol.MethodFSStat:
		var p protocol.PathParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		return local.Stat(ctx, p.Path)

	case protocol.MethodFSLstat:
		var p protocol.PathParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		return local.Lstat(ctx, p.Path)

	case protocol.MethodFSEvalSymlinks:
		var p protocol.PathParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		v, err := local.EvalSymlinks(ctx, p.Path)
		return protocol.StringResult{Value: v}, err

	case protocol.MethodFSReadDir:
		var p protocol.PathParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		return local.ReadDir(ctx, p.Path)

	case protocol.MethodFSReadTree:
		var p protocol.ReadTreeParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		entries, truncated, err := local.ReadTree(ctx, p.Root, p.Expanded, p.Limit)
		return protocol.ReadTreeResult{Entries: entries, Truncated: truncated}, err

	case protocol.MethodFSListFiles:
		var p protocol.PathParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		files, err := local.ListFiles(ctx, p.Path)
		return protocol.ListFilesResult{Files: files}, err

	case protocol.MethodFSOpenFile:
		var p protocol.PathParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		resolved, data, exists, state, err := local.FileStore().OpenData(p.Path)
		return protocol.OpenFileResult{ResolvedPath: resolved, Data: data, Exists: exists, State: state}, err

	case protocol.MethodFSSaveFile:
		var p protocol.SaveFileParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		state, err := local.FileStore().SaveData(p.Path, p.Content, p.ExpectedHash, p.Existed, p.Force)
		return protocol.SaveFileResult{State: state}, err

	case protocol.MethodFSReadPreview:
		var p protocol.ReadPreviewParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		return local.ReadPreview(ctx, p.Path, p.MaxBytes)

	case protocol.MethodFSBatchInspectDisk:
		var p protocol.BatchInspectDiskParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		results, err := local.BatchInspectDisk(ctx, p.Requests)
		return protocol.BatchInspectDiskResult{Results: results}, err

	case protocol.MethodFSCreateFile:
		var p protocol.PathParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		return nil, local.CreateFile(ctx, p.Path)

	case protocol.MethodFSMkdirAll:
		var p protocol.MkdirAllParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		return nil, local.MkdirAll(ctx, p.Path, p.Perm)

	case protocol.MethodFSRename:
		var p protocol.SrcDstExpectedParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		return nil, local.Rename(ctx, p.Src, p.Dst, p.Expected)

	case protocol.MethodFSCopy:
		var p protocol.SrcDstExpectedParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		return nil, local.Copy(ctx, p.Src, p.Dst, p.Expected)

	case protocol.MethodFSRemove:
		var p protocol.PathExpectedParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		return nil, local.Remove(ctx, p.Path, p.Expected)

	case protocol.MethodFSRemoveAll:
		var p protocol.PathExpectedParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		return nil, local.RemoveAll(ctx, p.Path, p.Expected)

	case protocol.MethodFSCountEntries:
		var p protocol.CountEntriesParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		count, capped, err := local.CountEntries(ctx, p.Root, p.Limit)
		return protocol.CountEntriesResult{Count: count, Capped: capped}, err

	// Search & Replace
	case protocol.MethodSearchStart:
		var p protocol.SearchStartParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		c.startSearch(p)
		return protocol.BoolResult{Value: true}, nil

	case protocol.MethodSearchCancel:
		var p protocol.SearchCancelParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		c.cancelSearch(p.SearchID)
		return protocol.BoolResult{Value: true}, nil

	case protocol.MethodReplaceBuildPlan:
		var p protocol.ReplaceBuildPlanParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		files, err := local.BuildReplacePlan(ctx, p.Root, p.Query, p.Replacement, p.Options, p.DirtyOpen)
		return protocol.ReplaceBuildPlanResult{Files: files}, err

	case protocol.MethodReplaceBatchWrite:
		var p protocol.ReplaceBatchWriteParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		outcomes, err := local.BatchReplaceWrite(ctx, p.Files)
		return protocol.ReplaceBatchWriteResult{Outcomes: outcomes}, err

	// Git
	case protocol.MethodGitReadStatus:
		var p protocol.GitRootParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		return local.GitReadStatus(ctx, p.Root)

	case protocol.MethodGitBranches:
		var p protocol.GitRootParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		return local.GitBranches(ctx, p.Root)

	case protocol.MethodGitValidateBranch:
		var p protocol.GitNameParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		return nil, local.GitValidateBranch(ctx, p.Root, p.Name)

	case protocol.MethodGitCreateBranch:
		var p protocol.GitCreateBranchParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		return nil, local.GitCreateBranch(ctx, p.Root, p.Name, p.From, p.SwitchTo, p.Track)

	case protocol.MethodGitSwitchBranch:
		var p protocol.GitNameParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		return nil, local.GitSwitchBranch(ctx, p.Root, p.Name)

	case protocol.MethodGitRenameBranch:
		var p protocol.GitRenameBranchParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		return nil, local.GitRenameBranch(ctx, p.Root, p.OldName, p.NewName)

	case protocol.MethodGitDeleteBranch:
		var p protocol.GitNameParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		return nil, local.GitDeleteBranch(ctx, p.Root, p.Name)

	case protocol.MethodGitMergeBranch:
		var p protocol.GitNameParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		return nil, local.GitMergeBranch(ctx, p.Root, p.Name)

	case protocol.MethodGitAbortMerge:
		var p protocol.GitRootParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		return nil, local.GitAbortMerge(ctx, p.Root)

	case protocol.MethodGitMergeInProgress:
		var p protocol.GitRootParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		return protocol.BoolResult{Value: local.GitMergeInProgress(ctx, p.Root)}, nil

	case protocol.MethodGitSetUpstream:
		var p protocol.GitSetUpstreamParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		return nil, local.GitSetUpstream(ctx, p.Root, p.Name, p.Upstream)

	case protocol.MethodGitStageFile:
		var p protocol.GitFileParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		return nil, local.GitStageFile(ctx, p.Root, p.File)

	case protocol.MethodGitStageFiles:
		var p protocol.GitFilesParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		return nil, local.GitStageFiles(ctx, p.Root, p.Files)

	case protocol.MethodGitStageAll:
		var p protocol.GitRootParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		return nil, local.GitStageAll(ctx, p.Root)

	case protocol.MethodGitUnstageFile:
		var p protocol.GitFileParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		return nil, local.GitUnstageFile(ctx, p.Root, p.File)

	case protocol.MethodGitUnstageAll:
		var p protocol.GitRootParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		return nil, local.GitUnstageAll(ctx, p.Root)

	case protocol.MethodGitCommit:
		var p protocol.GitCommitParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		return nil, local.GitCommit(ctx, p.Root, p.Message)

	case protocol.MethodGitDiff:
		var p protocol.GitFileParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		v, err := local.GitDiff(ctx, p.Root, p.File, p.Staged)
		return protocol.StringResult{Value: v}, err

	case protocol.MethodGitCompare:
		var p protocol.GitFileParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		return local.GitCompare(ctx, p.Root, p.File, p.Staged)

	case protocol.MethodGitCompareRevision:
		var p protocol.GitCompareRevisionParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		return local.GitCompareRevision(ctx, p.Root, p.Hash, p.File)

	case protocol.MethodGitLog:
		var p protocol.GitLogParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		return local.GitLog(ctx, p.Root, p.Path)

	case protocol.MethodGitCommitFiles:
		var p protocol.GitNameParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		return local.GitCommitFiles(ctx, p.Root, p.Name)

	case protocol.MethodGitShow:
		var p protocol.GitShowParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		v, err := local.GitShow(ctx, p.Root, p.Hash, p.Path)
		return protocol.StringResult{Value: v}, err

	case protocol.MethodGitReadBaseContent:
		var p protocol.GitRelPathParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		content, tracked, err := local.GitReadBaseContent(ctx, p.Root, p.RelPath)
		return protocol.GitReadBaseResult{Content: content, Tracked: tracked}, err

	case protocol.MethodGitBlameFile:
		var p protocol.GitRelPathParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		return local.GitBlameFile(ctx, p.Root, p.RelPath)

	case protocol.MethodGitStageHunk:
		var p protocol.GitHunkParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		return nil, local.GitStageHunk(ctx, p.Root, p.Hunk)

	case protocol.MethodGitUnstageHunk:
		var p protocol.GitHunkParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		return nil, local.GitUnstageHunk(ctx, p.Root, p.Hunk)

	case protocol.MethodGitDiscardHunk:
		var p protocol.GitHunkParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		return nil, local.GitDiscardHunk(ctx, p.Root, p.Hunk)

	case protocol.MethodGitListStashes:
		var p protocol.GitRootParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		return local.GitListStashes(ctx, p.Root)

	case protocol.MethodGitStashPush:
		var p protocol.GitCommitParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		return nil, local.GitStashPush(ctx, p.Root, p.Message)

	case protocol.MethodGitStashPop:
		var p protocol.GitStashRefParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		return nil, local.GitStashPop(ctx, p.Root, p.Ref)

	case protocol.MethodGitStashApply:
		var p protocol.GitStashRefParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		return nil, local.GitStashApply(ctx, p.Root, p.Ref)

	case protocol.MethodGitStashDrop:
		var p protocol.GitStashRefParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		return nil, local.GitStashDrop(ctx, p.Root, p.Ref)

	// LSP & Formatting
	case protocol.MethodLSPOpen:
		var p protocol.LSPOpenParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		return c.openLSP(p)

	case protocol.MethodLSPClose:
		var p protocol.LSPCloseParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		c.closeLSP(p.ID, p.StreamID)
		return protocol.BoolResult{Value: true}, nil

	case protocol.MethodACPOpen:
		var p protocol.ACPOpenParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		return c.openACP(p)

	case protocol.MethodACPClose:
		var p protocol.ACPCloseParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		c.closeACP(p.ID, p.StreamID)
		return protocol.BoolResult{Value: true}, nil

	case protocol.MethodFormatRuff:
		var p protocol.FormatRuffParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		out, err := local.FormatRuffWithOptions(ctx, p.Root, p.Filename, p.Content, p.Options)
		return protocol.StringResult{Value: out}, err

	case protocol.MethodFormatExternal:
		var p protocol.FormatExternalParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		return c.formatExternal(ctx, local, p)

	case protocol.MethodFormatCancel:
		var p protocol.FormatCancelParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		c.cancelFormat(p.FormatID)
		return protocol.BoolResult{Value: true}, nil

	// PTY
	case protocol.MethodPTYOpen:
		var p protocol.PTYOpenParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		return c.openPTY(p)

	case protocol.MethodPTYResize:
		var p protocol.PTYResizeParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		return nil, c.resizePTY(p)

	case protocol.MethodPTYClose:
		var p protocol.PTYCloseParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		c.closePTY(p.ID)
		return protocol.BoolResult{Value: true}, nil

	case protocol.MethodPTYInspect:
		var p protocol.PTYInspectParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		return c.inspectPTY(p)

	// Host System Metrics, Binary Probing & Network Forwarding
	case protocol.MethodSysMetrics:
		var p protocol.SysMetricsParams
		if req.Params != nil {
			if err := unmarshalParams(req, &p); err != nil {
				return nil, err
			}
		}
		paths, err := sysmetrics.SanitizeDiskPaths(p.DiskPaths)
		if err != nil {
			return nil, err
		}
		return c.srv.metrics.Collect(paths), nil

	case protocol.MethodHostLookPath:
		var p protocol.PathParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		cmd := strings.TrimSpace(p.Path)
		if cmd == "" || len(cmd) > 4096 || !utf8.ValidString(cmd) || strings.IndexFunc(cmd, unicode.IsControl) >= 0 {
			return protocol.LookPathResult{Found: false, Error: "invalid command name"}, nil
		}
		resolved, err := local.LookPath(ctx, cmd)
		if err != nil {
			return protocol.LookPathResult{Found: false, Error: err.Error()}, nil
		}
		return protocol.LookPathResult{Found: true, Path: resolved}, nil

	case protocol.MethodHostConfigureTools:
		var p protocol.HostConfigureToolsParams
		if req.Params != nil {
			if err := unmarshalParams(req, &p); err != nil {
				return nil, err
			}
		}
		if p.ShellProbeMode != "" && !config.ValidToolProbeShell(p.ShellProbeMode) {
			return nil, fmt.Errorf("invalid shellProbeMode %q", p.ShellProbeMode)
		}
		c.configureSessionTools(p)
		return protocol.BoolResult{Value: true}, nil

	case protocol.MethodHostResolveTool:
		var p protocol.ResolveToolParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		cmd := strings.TrimSpace(p.Request.Primary.Command)
		if cmd == "" || len(cmd) > 4096 || !utf8.ValidString(cmd) || strings.IndexFunc(cmd, unicode.IsControl) >= 0 {
			return protocol.ResolveToolResult{Found: false, Error: "invalid command name"}, nil
		}
		res, err := local.ResolveTool(ctx, p.Request)
		if err != nil {
			out := protocol.ResolveToolResult{Found: false, Error: err.Error()}
			var nf *toolpath.NotFoundError
			if errors.As(err, &nf) {
				out.NotFound = true
				out.Candidates = nf.Candidates
				out.Attempts = nf.Attempts
			}
			return out, nil
		}
		return protocol.ResolveToolResult{Found: true, Resolution: res}, nil

	case protocol.MethodHostRefreshToolEnv:
		_ = local.RefreshToolEnv(ctx)
		return protocol.BoolResult{Value: true}, nil

	case protocol.MethodToolsList:
		var p protocol.ToolsListParams
		if req.Params != nil {
			if err := unmarshalParams(req, &p); err != nil {
				return nil, err
			}
		}
		recipes := p.Recipes
		if !p.RecipesProvided && len(recipes) == 0 {
			recipes = toolmgr.BuiltinRecipes()
		}
		list, err := local.ListManagedTools(ctx, recipes)
		if err != nil {
			return nil, err
		}
		return protocol.ToolsListResult{Tools: list}, nil

	case protocol.MethodToolsInstall:
		var p protocol.ToolsInstallParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		recipes := p.Recipes
		if !p.RecipesProvided && len(recipes) == 0 {
			recipes = toolmgr.BuiltinRecipes()
		}
		return c.installManagedTool(local, p, recipes)

	case protocol.MethodToolsCancel:
		var p protocol.ToolsCancelParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		c.cancelManagedToolInstall(p.InstallID)
		return protocol.BoolResult{Value: true}, nil

	case protocol.MethodToolsUninstall:
		var p protocol.ToolsUninstallParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		if err := local.UninstallManagedTool(ctx, p.RecipeID); err != nil {
			return nil, err
		}
		return protocol.BoolResult{Value: true}, nil

	case protocol.MethodNetDial:
		var p protocol.NetDialParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		return c.openNetDial(ctx, p)

	case protocol.MethodNetListPorts:
		var p protocol.NetListPortsParams
		if req.Params != nil {
			if err := unmarshalParams(req, &p); err != nil {
				return nil, err
			}
		}
		return c.srv.portProbe.list(ctx, p.IncludeSystem), nil

	// Remote Filesystem Watching
	case protocol.MethodWatchSync:
		var p protocol.WatchSyncParams
		if err := unmarshalParams(req, &p); err != nil {
			return nil, err
		}
		return c.syncWatch(p)

	case protocol.MethodWatchClose:
		var p protocol.WatchCloseParams
		if req.Params != nil {
			if err := unmarshalParams(req, &p); err != nil {
				return nil, err
			}
		}
		c.closeWatch(p)
		return protocol.BoolResult{Value: true}, nil
	}

	return nil, &jsonrpc2.Error{Code: jsonrpc2.CodeMethodNotFound, Message: "unknown method: " + req.Method}
}

func (c *clientSession) startSearch(p protocol.SearchStartParams) {
	sctx, cancel := context.WithCancel(toolpath.WithResolver(c.ctx, c.toolResolver()))
	c.mu.Lock()
	if old, ok := c.searches[p.SearchID]; ok {
		old()
	}
	c.searches[p.SearchID] = cancel
	c.mu.Unlock()

	go func() {
		defer func() {
			cancel()
			c.mu.Lock()
			delete(c.searches, p.SearchID)
			c.mu.Unlock()
		}()
		hits, truncated, err := c.srv.local.Search(sctx, p.Root, p.Query, p.Options, func(batch []search.Hit) {
			c.notify(protocol.NotifySearchBatch, protocol.SearchBatchNotification{
				SearchID: p.SearchID,
				Hits:     batch,
			})
		})
		errMsg := ""
		if err != nil && sctx.Err() == nil {
			errMsg = err.Error()
		}
		c.notify(protocol.NotifySearchDone, protocol.SearchDoneNotification{
			SearchID:  p.SearchID,
			Hits:      hits,
			Truncated: truncated,
			Error:     errMsg,
		})
	}()
}

func (c *clientSession) cancelSearch(id uint64) {
	c.mu.Lock()
	cancel := c.searches[id]
	delete(c.searches, id)
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (c *clientSession) formatExternal(ctx context.Context, local interface {
	FormatExternal(context.Context, workspace.FormatRequest) (workspace.FormatResult, error)
}, p protocol.FormatExternalParams) (protocol.FormatExternalResult, error) {
	if strings.HasPrefix(p.Command, "./") || strings.HasPrefix(p.Command, "../") {
		return protocol.FormatExternalResult{}, errors.New("relative formatter command is not supported on Remote-SSH")
	}
	fctx, cancel := context.WithCancel(ctx)
	if p.FormatID != 0 {
		c.mu.Lock()
		if c.closed {
			c.mu.Unlock()
			cancel()
			return protocol.FormatExternalResult{}, context.Canceled
		}
		if _, canceled := c.canceledFormats[p.FormatID]; canceled {
			delete(c.canceledFormats, p.FormatID)
			c.mu.Unlock()
			cancel()
			return protocol.FormatExternalResult{}, context.Canceled
		}
		if c.formats == nil {
			c.formats = make(map[uint64]context.CancelFunc)
		}
		if old, ok := c.formats[p.FormatID]; ok {
			old()
		}
		c.formats[p.FormatID] = cancel
		c.mu.Unlock()
		defer func() {
			cancel()
			c.mu.Lock()
			delete(c.formats, p.FormatID)
			delete(c.canceledFormats, p.FormatID)
			c.mu.Unlock()
		}()
	} else {
		defer cancel()
	}
	return local.FormatExternal(fctx, p.FormatRequest)
}

func (c *clientSession) cancelFormat(id uint64) {
	if id == 0 {
		return
	}
	c.mu.Lock()
	cancel, active := c.formats[id]
	if !active && !c.closed {
		if c.canceledFormats == nil {
			c.canceledFormats = make(map[uint64]struct{})
		} else if len(c.canceledFormats) > 256 {
			clear(c.canceledFormats)
		}
		c.canceledFormats[id] = struct{}{}
	}
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (c *clientSession) configureSessionTools(p protocol.HostConfigureToolsParams) {
	var baseCfg toolpath.ResolverConfig
	if c != nil && c.srv != nil && c.srv.local != nil {
		baseCfg = c.srv.local.ToolResolver().Config()
	}
	cfg := baseCfg
	cfg.ExtraPaths = append([]string(nil), p.ExtraPaths...)
	if len(p.ToolOverrides) > 0 {
		copied := make(map[string]string, len(p.ToolOverrides))
		for k, v := range p.ToolOverrides {
			copied[k] = v
		}
		cfg.ToolOverrides = copied
	} else {
		cfg.ToolOverrides = nil
	}
	if mode := strings.TrimSpace(p.ShellProbeMode); mode != "" {
		cfg.ShellProbeMode = mode
	}
	if p.DetectMason != nil {
		cfg.DetectMason = *p.DetectMason
	}
	c.mu.Lock()
	if c.sessionResolver == nil {
		c.sessionResolver = toolpath.NewResolver(cfg)
	} else {
		c.sessionResolver.Configure(cfg)
	}
	sr := c.sessionResolver
	c.mu.Unlock()
	if sr != nil {
		sr.StartBackgroundProbe()
	}
}

func (c *clientSession) toolResolver() *toolpath.Resolver {
	if c != nil {
		c.mu.Lock()
		sr := c.sessionResolver
		c.mu.Unlock()
		if sr != nil {
			return sr
		}
		if c.srv != nil && c.srv.local != nil {
			return c.srv.local.ToolResolver()
		}
	}
	return toolpath.FromContext(context.Background())
}

func (c *clientSession) installManagedTool(local interface {
	InstallManagedTool(context.Context, string, []toolmgr.Recipe, bool, func(toolmgr.ProgressEvent)) (toolmgr.InstalledMeta, error)
}, p protocol.ToolsInstallParams, recipes []toolmgr.Recipe) (protocol.ToolsInstallResult, error) {
	ictx, cancel := context.WithCancel(toolpath.WithResolver(c.ctx, c.toolResolver()))
	if p.InstallID != 0 {
		c.mu.Lock()
		if c.closed {
			c.mu.Unlock()
			cancel()
			return protocol.ToolsInstallResult{}, context.Canceled
		}
		if _, canceled := c.canceledToolInstalls[p.InstallID]; canceled {
			delete(c.canceledToolInstalls, p.InstallID)
			c.mu.Unlock()
			cancel()
			return protocol.ToolsInstallResult{}, context.Canceled
		}
		if c.toolInstalls == nil {
			c.toolInstalls = make(map[uint64]context.CancelFunc)
		}
		if old, ok := c.toolInstalls[p.InstallID]; ok {
			old()
		}
		c.toolInstalls[p.InstallID] = cancel
		c.mu.Unlock()
		defer func() {
			cancel()
			c.mu.Lock()
			delete(c.toolInstalls, p.InstallID)
			delete(c.canceledToolInstalls, p.InstallID)
			c.mu.Unlock()
		}()
	} else {
		defer cancel()
	}

	meta, err := local.InstallManagedTool(ictx, p.RecipeID, recipes, p.UseGHProxy, func(ev toolmgr.ProgressEvent) {
		if p.InstallID != 0 {
			c.notify(protocol.NotifyToolsProgress, protocol.ToolsProgressNotification{
				InstallID: p.InstallID,
				Event:     ev,
			})
		}
	})
	if err != nil {
		return protocol.ToolsInstallResult{}, err
	}
	return protocol.ToolsInstallResult{Meta: meta}, nil
}

func (c *clientSession) cancelManagedToolInstall(id uint64) {
	if id == 0 {
		return
	}
	c.mu.Lock()
	cancel, active := c.toolInstalls[id]
	if !active && !c.closed {
		if c.canceledToolInstalls == nil {
			c.canceledToolInstalls = make(map[uint64]struct{})
		}
		c.canceledToolInstalls[id] = struct{}{}
	}
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (c *clientSession) openLSP(p protocol.LSPOpenParams) (protocol.LSPOpenResult, error) {
	if p.StreamID == 0 || strings.TrimSpace(p.Server.Command) == "" {
		return protocol.LSPOpenResult{}, errors.New("invalid lsp.open parameters")
	}
	if strings.HasPrefix(strings.TrimSpace(p.Server.Command), "./") {
		return protocol.LSPOpenResult{}, errors.New("plugin-bundled relative LSP command is not supported on Remote-SSH; configure a remote binary path")
	}

	lctx, cancel := context.WithCancel(c.ctx)
	op := &openingLSPState{cancel: cancel, done: make(chan struct{})}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		cancel()
		return protocol.LSPOpenResult{}, context.Canceled
	}
	if _, canceled := c.canceledLSPStreams[p.StreamID]; canceled {
		delete(c.canceledLSPStreams, p.StreamID)
		c.mu.Unlock()
		cancel()
		return protocol.LSPOpenResult{}, context.Canceled
	}
	if c.openingLSP == nil {
		c.openingLSP = make(map[uint32]*openingLSPState)
	}
	if c.lspsByStream == nil {
		c.lspsByStream = make(map[uint32]*managedLSP)
	}
	c.openingLSP[p.StreamID] = op
	c.mu.Unlock()

	openingCleared := false
	finishOpening := func() {
		if !openingCleared {
			openingCleared = true
			c.mu.Lock()
			if c.openingLSP[p.StreamID] == op {
				delete(c.openingLSP, p.StreamID)
			}
			c.mu.Unlock()
		}
		close(op.done)
	}
	defer finishOpening()

	resolver := c.toolResolver()
	primary, fallbacks := p.Server.ToCandidates()
	resolvedTool, err := resolver.Resolve(toolpath.ResolveRequest{
		Primary:           primary,
		Fallbacks:         fallbacks,
		WorkspaceRoot:     p.Root,
		Trusted:           p.Options.Trusted,
		AllowProjectLocal: true,
		PythonPath:        p.Options.PythonPath,
		ExtraPaths:        p.Options.ExtraPaths,
		ToolOverrides:     p.Options.ToolOverrides,
	})
	if err != nil {
		cancel()
		return protocol.LSPOpenResult{}, err
	}

	chosen := p.Server
	chosen.Command = resolvedTool.Path
	chosen.Args = append([]string(nil), resolvedTool.Args...)
	expanded, cacheDir, err := config.ExpandServerTemplates(p.Root, chosen, "")
	if err != nil {
		cancel()
		return protocol.LSPOpenResult{}, err
	}
	if err := toolpath.ValidateBatchExec(expanded.Command, expanded.Args); err != nil {
		cancel()
		return protocol.LSPOpenResult{}, err
	}
	if cacheDir != "" {
		if err := os.MkdirAll(cacheDir, 0700); err != nil {
			cancel()
			return protocol.LSPOpenResult{}, fmt.Errorf("create remote LSP cache directory: %w", err)
		}
	}
	chosen = expanded
	st, err := c.mux.GetOrCreateStream(p.StreamID)
	if err != nil {
		cancel()
		return protocol.LSPOpenResult{}, err
	}
	if st.IsRemoteClosed() || lctx.Err() != nil {
		cancel()
		_ = st.Close()
		return protocol.LSPOpenResult{}, context.Canceled
	}
	cmd := exec.CommandContext(lctx, chosen.Command, chosen.Args...)
	cmd.Dir = p.Root
	cmd.Env = toolpath.ApplyEnv(os.Environ(), resolvedTool.EnvPATH, resolver.ClientEnv(), chosen.Env)
	setProcessGroup(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		_ = st.Close()
		return protocol.LSPOpenResult{}, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		cancel()
		_ = st.Close()
		return protocol.LSPOpenResult{}, err
	}
	stderrWriter := newRemoteLSPStderrWriter(p.StreamID, c)
	cmd.Stderr = stderrWriter
	if err := cmd.Start(); err != nil {
		stderrWriter.Close()
		_ = stdin.Close()
		_ = stdout.Close()
		cancel()
		_ = st.Close()
		return protocol.LSPOpenResult{}, err
	}

	c.mu.Lock()
	aborted := c.closed || op.canceled || lctx.Err() != nil || st.IsRemoteClosed()
	if aborted {
		if c.openingLSP[p.StreamID] == op {
			delete(c.openingLSP, p.StreamID)
		}
		openingCleared = true
		c.mu.Unlock()
		cancel()
		_ = stdin.Close()
		_ = stdout.Close()
		_ = st.Close()
		var pid int
		if cmd.Process != nil {
			pid = cmd.Process.Pid
			signalProcessGroupKILL(pid)
			_ = cmd.Process.Kill()
		}
		waitDone := make(chan struct{})
		go func() {
			_ = cmd.Wait()
			close(waitDone)
		}()
		waitProcessGroupGone(pid, waitDone, 500*time.Millisecond)
		stderrWriter.Close()
		return protocol.LSPOpenResult{}, context.Canceled
	}
	c.nextID++
	id := c.nextID
	ml := &managedLSP{
		id:       id,
		streamID: p.StreamID,
		cmd:      cmd,
		stream:   st,
		cancel:   cancel,
		done:     make(chan struct{}),
		stopped:  make(chan struct{}),
	}
	c.lsps[id] = ml
	c.lspsByStream[p.StreamID] = ml
	if c.openingLSP[p.StreamID] == op {
		delete(c.openingLSP, p.StreamID)
	}
	openingCleared = true
	c.mu.Unlock()

	go func() {
		_, _ = io.Copy(stdin, st)
		_ = stdin.Close()
		ml.stop()
	}()
	go func() {
		_, _ = io.Copy(st, stdout)
		_ = cmd.Wait()
		stderrWriter.Close()
		close(ml.done)
		ml.stop()
		c.mu.Lock()
		if c.lsps[id] == ml {
			delete(c.lsps, id)
		}
		if c.lspsByStream[p.StreamID] == ml {
			delete(c.lspsByStream, p.StreamID)
		}
		c.mu.Unlock()
	}()

	return protocol.LSPOpenResult{
		ID:              id,
		ResolvedPath:    resolvedTool.Path,
		ResolvedSource:  resolvedTool.Source,
		ResolvedDetail:  resolvedTool.SourceDetail,
		ResolvedCommand: resolvedTool.Command,
		UsedFallback:    resolvedTool.UsedFallback,
	}, nil
}

func (c *clientSession) closeLSP(id uint64, streamID uint32) {
	if id != 0 {
		c.mu.Lock()
		ml := c.lsps[id]
		if ml != nil {
			delete(c.lsps, id)
			if c.lspsByStream[ml.streamID] == ml {
				delete(c.lspsByStream, ml.streamID)
			}
		}
		c.mu.Unlock()
		if ml != nil {
			ml.stop()
		}
		return
	}
	if streamID == 0 {
		return
	}
	c.mu.Lock()
	if ml := c.lspsByStream[streamID]; ml != nil {
		delete(c.lspsByStream, streamID)
		if c.lsps[ml.id] == ml {
			delete(c.lsps, ml.id)
		}
		c.mu.Unlock()
		ml.stop()
		return
	}
	if op := c.openingLSP[streamID]; op != nil {
		op.canceled = true
		cancel := op.cancel
		done := op.done
		c.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		<-done
		// In case openLSP transitioned into lspsByStream just before cancellation,
		// ensure it is stopped as well.
		c.mu.Lock()
		ml := c.lspsByStream[streamID]
		if ml != nil {
			delete(c.lspsByStream, streamID)
			if c.lsps[ml.id] == ml {
				delete(c.lsps, ml.id)
			}
		}
		c.mu.Unlock()
		if ml != nil {
			ml.stop()
		}
		return
	}
	if c.canceledLSPStreams == nil {
		c.canceledLSPStreams = make(map[uint32]struct{})
	}
	if len(c.canceledLSPStreams) >= 256 {
		clear(c.canceledLSPStreams)
	}
	c.canceledLSPStreams[streamID] = struct{}{}
	c.mu.Unlock()
}

func isUnsafeRemoteEnvKey(k string) bool {
	u := strings.ToUpper(strings.TrimSpace(k))
	switch u {
	case "LD_PRELOAD", "LD_LIBRARY_PATH", "LD_AUDIT", "DYLD_INSERT_LIBRARIES", "DYLD_LIBRARY_PATH", "DYLD_FRAMEWORK_PATH", "BASH_ENV", "ENV", "ZDOTDIR", "IFS", "PROMPT_COMMAND":
		return true
	}
	return strings.HasPrefix(u, "DYLD_") || strings.HasPrefix(u, "LD_")
}

func (c *clientSession) openACP(p protocol.ACPOpenParams) (protocol.ACPOpenResult, error) {
	if p.StreamID == 0 || strings.TrimSpace(p.Command) == "" {
		return protocol.ACPOpenResult{}, errors.New("invalid acp.open parameters")
	}
	if strings.ContainsRune(p.Command, 0) || !utf8.ValidString(p.Command) {
		return protocol.ACPOpenResult{}, errors.New("invalid acp command")
	}
	if strings.HasPrefix(p.Command, "./") || strings.HasPrefix(p.Command, "../") || strings.Contains(p.Command, "/../") {
		return protocol.ACPOpenResult{}, errors.New("relative traversal acp command is not allowed")
	}
	var rootDir string
	if p.Root != "" {
		if strings.ContainsRune(p.Root, 0) || !utf8.ValidString(p.Root) || !filepath.IsAbs(p.Root) {
			return protocol.ACPOpenResult{}, errors.New("invalid acp root path")
		}
		rootDir = filepath.Clean(p.Root)
		if info, err := os.Stat(rootDir); err != nil || !info.IsDir() {
			return protocol.ACPOpenResult{}, fmt.Errorf("invalid acp root directory: %s", rootDir)
		}
	}
	for k, v := range p.Env {
		if k == "" || strings.ContainsAny(k, "=\x00") || strings.ContainsRune(v, 0) {
			return protocol.ACPOpenResult{}, fmt.Errorf("invalid acp env variable %q", k)
		}
		if isUnsafeRemoteEnvKey(k) {
			return protocol.ACPOpenResult{}, fmt.Errorf("disallowed acp env variable %q", k)
		}
	}

	actx, cancel := context.WithCancel(c.ctx)
	op := &openingLSPState{cancel: cancel, done: make(chan struct{})}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		cancel()
		return protocol.ACPOpenResult{}, context.Canceled
	}
	if _, canceled := c.canceledACPStreams[p.StreamID]; canceled {
		delete(c.canceledACPStreams, p.StreamID)
		c.mu.Unlock()
		cancel()
		return protocol.ACPOpenResult{}, context.Canceled
	}
	if c.openingACP == nil {
		c.openingACP = make(map[uint32]*openingLSPState)
	}
	if c.acpsByStream == nil {
		c.acpsByStream = make(map[uint32]*managedLSP)
	}
	c.openingACP[p.StreamID] = op
	c.mu.Unlock()

	openingCleared := false
	finishOpening := func() {
		if !openingCleared {
			openingCleared = true
			c.mu.Lock()
			if c.openingACP[p.StreamID] == op {
				delete(c.openingACP, p.StreamID)
			}
			c.mu.Unlock()
		}
		close(op.done)
	}
	defer finishOpening()

	st, err := c.mux.GetOrCreateStream(p.StreamID)
	if err != nil {
		cancel()
		return protocol.ACPOpenResult{}, err
	}
	if st.IsRemoteClosed() || actx.Err() != nil {
		cancel()
		_ = st.Close()
		return protocol.ACPOpenResult{}, context.Canceled
	}
	cmd := exec.CommandContext(actx, p.Command, p.Args...)
	if rootDir != "" {
		cmd.Dir = rootDir
	}
	if len(p.Env) > 0 {
		env := append([]string(nil), os.Environ()...)
		for k, v := range p.Env {
			env = append(env, k+"="+v)
		}
		cmd.Env = env
	}
	setProcessGroup(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		_ = st.Close()
		return protocol.ACPOpenResult{}, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		cancel()
		_ = st.Close()
		return protocol.ACPOpenResult{}, err
	}
	stderrWriter := newRemoteStderrWriter(p.StreamID, c, protocol.NotifyACPStderr)
	cmd.Stderr = stderrWriter
	if err := cmd.Start(); err != nil {
		stderrWriter.Close()
		_ = stdin.Close()
		_ = stdout.Close()
		cancel()
		_ = st.Close()
		return protocol.ACPOpenResult{}, err
	}

	c.mu.Lock()
	aborted := c.closed || op.canceled || actx.Err() != nil || st.IsRemoteClosed()
	if aborted {
		if c.openingACP[p.StreamID] == op {
			delete(c.openingACP, p.StreamID)
		}
		openingCleared = true
		c.mu.Unlock()
		cancel()
		_ = stdin.Close()
		_ = stdout.Close()
		_ = st.Close()
		var pid int
		if cmd.Process != nil {
			pid = cmd.Process.Pid
			signalProcessGroupKILL(pid)
			_ = cmd.Process.Kill()
		}
		waitDone := make(chan struct{})
		go func() {
			_ = cmd.Wait()
			close(waitDone)
		}()
		waitProcessGroupGone(pid, waitDone, 500*time.Millisecond)
		stderrWriter.Close()
		return protocol.ACPOpenResult{}, context.Canceled
	}
	c.nextID++
	id := c.nextID
	ma := &managedLSP{
		id:       id,
		streamID: p.StreamID,
		cmd:      cmd,
		stream:   st,
		cancel:   cancel,
		done:     make(chan struct{}),
		stopped:  make(chan struct{}),
	}
	c.acps[id] = ma
	c.acpsByStream[p.StreamID] = ma
	if c.openingACP[p.StreamID] == op {
		delete(c.openingACP, p.StreamID)
	}
	openingCleared = true
	c.mu.Unlock()

	go func() {
		_, _ = io.Copy(stdin, st)
		_ = stdin.Close()
		ma.stop()
	}()
	go func() {
		_, _ = io.Copy(st, stdout)
		_ = cmd.Wait()
		stderrWriter.Close()
		close(ma.done)
		ma.stop()
		c.mu.Lock()
		if c.acps[id] == ma {
			delete(c.acps, id)
		}
		if c.acpsByStream[p.StreamID] == ma {
			delete(c.acpsByStream, p.StreamID)
		}
		c.mu.Unlock()
	}()

	return protocol.ACPOpenResult{ID: id}, nil
}

func (c *clientSession) closeACP(id uint64, streamID uint32) {
	if id != 0 {
		c.mu.Lock()
		ma := c.acps[id]
		if ma != nil {
			delete(c.acps, id)
			if c.acpsByStream[ma.streamID] == ma {
				delete(c.acpsByStream, ma.streamID)
			}
		}
		c.mu.Unlock()
		if ma != nil {
			ma.stop()
		}
		return
	}
	if streamID == 0 {
		return
	}
	c.mu.Lock()
	if ma := c.acpsByStream[streamID]; ma != nil {
		delete(c.acpsByStream, streamID)
		if c.acps[ma.id] == ma {
			delete(c.acps, ma.id)
		}
		c.mu.Unlock()
		ma.stop()
		return
	}
	if op := c.openingACP[streamID]; op != nil {
		op.canceled = true
		cancel := op.cancel
		done := op.done
		c.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		<-done
		c.mu.Lock()
		ma := c.acpsByStream[streamID]
		if ma != nil {
			delete(c.acpsByStream, streamID)
			if c.acps[ma.id] == ma {
				delete(c.acps, ma.id)
			}
		}
		c.mu.Unlock()
		if ma != nil {
			ma.stop()
		}
		return
	}
	if c.canceledACPStreams == nil {
		c.canceledACPStreams = make(map[uint32]struct{})
	}
	if len(c.canceledACPStreams) >= 256 {
		clear(c.canceledACPStreams)
	}
	c.canceledACPStreams[streamID] = struct{}{}
	c.mu.Unlock()
}

func (c *clientSession) openPTY(p protocol.PTYOpenParams) (protocol.PTYOpenResult, error) {
	if p.StreamID == 0 {
		return protocol.PTYOpenResult{}, errors.New("invalid pty.open streamID")
	}
	st, err := c.mux.GetOrCreateStream(p.StreamID)
	if err != nil {
		return protocol.PTYOpenResult{}, err
	}
	shell := strings.TrimSpace(p.Shell)
	if shell == "" {
		shell = defaultShell()
	} else if len(p.Args) == 0 {
		if _, err := exec.LookPath(shell); err != nil {
			shell = defaultShell()
		}
	}
	w := max(1, p.Width)
	h := max(1, p.Height)
	cmd := exec.Command(shell, p.Args...)
	if p.Dir != "" {
		cmd.Dir = p.Dir
	}
	hasPiOSC52 := false
	for _, v := range os.Environ() {
		if strings.HasPrefix(v, "TERM=") || strings.HasPrefix(v, "COLORTERM=") || strings.HasPrefix(v, "TERM_PROGRAM=") {
			continue
		}
		if strings.HasPrefix(v, "PI_CLIPBOARD_OSC52=") {
			hasPiOSC52 = true
		}
		cmd.Env = append(cmd.Env, v)
	}
	cmd.Env = append(cmd.Env, "TERM=xterm-256color", "COLORTERM=truecolor", "TERM_PROGRAM=SunBook")
	if !hasPiOSC52 {
		cmd.Env = append(cmd.Env, "PI_CLIPBOARD_OSC52=1")
	}
	for _, kv := range p.Env {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" || strings.ContainsRune(k, 0) || strings.ContainsRune(v, 0) || isUnsafeRemoteEnvKey(k) {
			continue
		}
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	ptmx, err := startServerPTY(cmd, w, h)
	if err != nil {
		_ = st.Close()
		return protocol.PTYOpenResult{}, err
	}

	c.mu.Lock()
	c.nextID++
	id := c.nextID
	mp := &managedPTY{
		id:     id,
		shell:  shell,
		cmd:    cmd,
		ptmx:   ptmx,
		stream: st,
		done:   make(chan struct{}),
	}
	c.ptys[id] = mp
	c.mu.Unlock()

	go func() {
		_, _ = io.Copy(ptmx, st)
	}()
	go func() {
		buf := make([]byte, 32768)
		for {
			n, err := ptmx.Read(buf)
			if n > 0 {
				if _, werr := st.Write(buf[:n]); werr != nil {
					break
				}
			}
			if err != nil {
				break
			}
		}
		_ = cmd.Wait()
		close(mp.done)
		_ = st.Close()
		_ = ptmx.Close()
		c.mu.Lock()
		delete(c.ptys, id)
		c.mu.Unlock()
	}()

	return protocol.PTYOpenResult{ID: id, Shell: shell}, nil
}

func (c *clientSession) resizePTY(p protocol.PTYResizeParams) error {
	c.mu.Lock()
	mp := c.ptys[p.ID]
	c.mu.Unlock()
	if mp == nil {
		return errors.New("pty session not found")
	}
	mp.mu.Lock()
	defer mp.mu.Unlock()
	if mp.closed || mp.ptmx == nil {
		return errors.New("pty session closed")
	}
	w := max(1, min(p.Width, 65535))
	h := max(1, min(p.Height, 65535))
	return resizeServerPTY(mp.ptmx, w, h)
}

func (c *clientSession) closePTY(id uint64) {
	c.mu.Lock()
	mp := c.ptys[id]
	delete(c.ptys, id)
	c.mu.Unlock()
	if mp != nil {
		mp.stop()
	}
}

func (c *clientSession) inspectPTY(p protocol.PTYInspectParams) (protocol.PTYInspectResult, error) {
	c.mu.Lock()
	mp := c.ptys[p.ID]
	c.mu.Unlock()
	if mp == nil {
		return protocol.PTYInspectResult{}, errors.New("pty session not found")
	}
	mp.mu.Lock()
	defer mp.mu.Unlock()
	if mp.closed || mp.ptmx == nil || mp.cmd == nil || mp.cmd.Process == nil {
		return protocol.PTYInspectResult{}, errors.New("pty session closed")
	}
	sh := p.Shell
	if sh == "" {
		sh = mp.shell
	}
	return protocol.PTYInspectResult{
		Inspection: terminal.InspectPTY(mp.ptmx.Fd(), mp.cmd.Process.Pid, sh, p.Title),
	}, nil
}

const (
	remoteLSPStderrMaxPending     = 16 * 1024
	remoteLSPStderrMaxChunk       = 4 * 1024
	remoteLSPStderrMaxBytesPerSec = 64 * 1024
	maxRemoteNetTunnels           = 128
)

// remoteLSPStderrWriter forwards bounded, rate-limited stderr chunks from a
// remote LSP process back to the client over Stream 0 without blocking cmd.Stderr.
type remoteLSPStderrWriter struct {
	streamID uint32
	session  *clientSession
	method   string

	mu       sync.Mutex
	pending  []byte
	closed   bool
	winStart time.Time
	winBytes int

	wake chan struct{}
	done chan struct{}
	once sync.Once
}

func newRemoteLSPStderrWriter(streamID uint32, session *clientSession) *remoteLSPStderrWriter {
	return newRemoteStderrWriter(streamID, session, protocol.NotifyLSPStderr)
}

func newRemoteStderrWriter(streamID uint32, session *clientSession, method string) *remoteLSPStderrWriter {
	w := &remoteLSPStderrWriter{
		streamID: streamID,
		session:  session,
		method:   method,
		wake:     make(chan struct{}, 1),
		done:     make(chan struct{}),
	}
	go w.loop()
	return w
}

func (w *remoteLSPStderrWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	w.mu.Lock()
	if !w.closed {
		if len(p) >= remoteLSPStderrMaxPending {
			w.pending = append(w.pending[:0], p[len(p)-remoteLSPStderrMaxPending:]...)
		} else {
			if excess := len(w.pending) + len(p) - remoteLSPStderrMaxPending; excess > 0 {
				copy(w.pending, w.pending[excess:])
				w.pending = w.pending[:len(w.pending)-excess]
			}
			w.pending = append(w.pending, p...)
		}
		select {
		case w.wake <- struct{}{}:
		default:
		}
	}
	w.mu.Unlock()
	return len(p), nil
}

func (w *remoteLSPStderrWriter) flushChunks(force bool) {
	for {
		w.mu.Lock()
		if len(w.pending) == 0 {
			w.mu.Unlock()
			return
		}
		now := time.Now()
		if now.Sub(w.winStart) >= time.Second {
			w.winStart = now
			w.winBytes = 0
		}
		if !force && w.winBytes >= remoteLSPStderrMaxBytesPerSec {
			// Retain only the newest tail when rate-limited so Stream 0 stays responsive.
			if len(w.pending) > remoteLSPStderrMaxChunk {
				w.pending = append(w.pending[:0], w.pending[len(w.pending)-remoteLSPStderrMaxChunk:]...)
			}
			w.mu.Unlock()
			return
		}
		n := len(w.pending)
		if n > remoteLSPStderrMaxChunk {
			n = remoteLSPStderrMaxChunk
		}
		chunk := string(w.pending[:n])
		copy(w.pending, w.pending[n:])
		w.pending = w.pending[:len(w.pending)-n]
		w.winBytes += n
		w.mu.Unlock()

		notifyMethod := w.method
		if notifyMethod == "" {
			notifyMethod = protocol.NotifyLSPStderr
		}
		w.session.notify(notifyMethod, protocol.LSPStderrNotification{
			StreamID: w.streamID,
			Data:     strings.ToValidUTF8(chunk, "\ufffd"),
		})
	}
}

func (w *remoteLSPStderrWriter) loop() {
	defer close(w.done)
	for {
		select {
		case <-w.session.ctx.Done():
			return
		case <-w.wake:
			w.flushChunks(false)
			w.mu.Lock()
			done := w.closed && len(w.pending) == 0
			w.mu.Unlock()
			if done {
				return
			}
			// Coalesce bursts briefly while keeping startup errors near-instant.
			select {
			case <-time.After(25 * time.Millisecond):
			case <-w.session.ctx.Done():
				return
			}
			w.flushChunks(false)
			w.mu.Lock()
			if w.closed {
				w.mu.Unlock()
				w.flushChunks(true)
				return
			}
			w.mu.Unlock()
		}
	}
}

func (w *remoteLSPStderrWriter) Close() {
	w.once.Do(func() {
		w.mu.Lock()
		w.closed = true
		w.mu.Unlock()
		select {
		case w.wake <- struct{}{}:
		default:
		}
		select {
		case <-w.done:
		case <-time.After(500 * time.Millisecond):
		}
	})
}

func (c *clientSession) openNetDial(ctx context.Context, p protocol.NetDialParams) (protocol.BoolResult, error) {
	if p.StreamID == 0 {
		return protocol.BoolResult{}, errors.New("invalid net.dial streamID")
	}
	netw := strings.TrimSpace(p.Network)
	if netw == "" {
		netw = "tcp"
	}
	switch netw {
	case "tcp", "tcp4", "tcp6":
	default:
		return protocol.BoolResult{}, fmt.Errorf("unsupported network %q", netw)
	}
	addr := strings.TrimSpace(p.Address)
	if addr == "" || len(addr) > 512 || !utf8.ValidString(addr) || strings.IndexFunc(addr, unicode.IsControl) >= 0 {
		return protocol.BoolResult{}, errors.New("invalid dial address")
	}
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil || host == "" {
		return protocol.BoolResult{}, errors.New("invalid dial host:port")
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return protocol.BoolResult{}, errors.New("invalid dial port")
	}

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return protocol.BoolResult{}, context.Canceled
	}
	if len(c.tunnels) >= maxRemoteNetTunnels {
		c.mu.Unlock()
		return protocol.BoolResult{}, errors.New("too many concurrent remote network tunnels")
	}
	c.mu.Unlock()

	st, err := c.mux.GetOrCreateStream(p.StreamID)
	if err != nil {
		if errors.Is(err, mux.ErrStreamClosed) {
			return protocol.BoolResult{}, context.Canceled
		}
		return protocol.BoolResult{}, err
	}
	if st.IsRemoteClosed() || c.ctx.Err() != nil {
		_ = st.Reset()
		return protocol.BoolResult{}, context.Canceled
	}

	dialCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	dialDone := make(chan struct{})
	go func() {
		select {
		case <-st.ResetNotify():
			cancel()
		case <-dialDone:
		}
	}()
	if p.RequireOwnedBySelf {
		if err := c.srv.portProbe.verifyEndpointOwnedBySelf(dialCtx, host, port); err != nil {
			close(dialDone)
			cancel()
			_ = st.Reset()
			return protocol.BoolResult{}, err
		}
	}
	conn, err := (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext(dialCtx, netw, addr)
	if err == nil && p.RequireOwnedBySelf {
		if vErr := c.srv.portProbe.verifyEstablishedConnOwnedBySelf(dialCtx, conn, host, port); vErr != nil {
			_ = conn.Close()
			conn = nil
			err = vErr
		}
	}
	close(dialDone)
	cancel()
	if err != nil {
		_ = st.Reset()
		return protocol.BoolResult{}, err
	}
	if st.IsRemoteClosed() || c.ctx.Err() != nil {
		_ = conn.Close()
		_ = st.Reset()
		return protocol.BoolResult{}, context.Canceled
	}

	tun := &managedTunnel{streamID: p.StreamID, conn: conn, stream: st}
	c.mu.Lock()
	if c.closed || len(c.tunnels) >= maxRemoteNetTunnels {
		c.mu.Unlock()
		tun.stop()
		return protocol.BoolResult{}, errors.New("remote network tunnel limit reached or session closed")
	}
	c.tunnels[p.StreamID] = tun
	c.mu.Unlock()

	cleanup := func() {
		tun.stop()
		c.mu.Lock()
		if c.tunnels[p.StreamID] == tun {
			delete(c.tunnels, p.StreamID)
		}
		c.mu.Unlock()
	}

	bridgeDone := make(chan struct{})
	go func() {
		select {
		case <-st.ResetNotify():
			cleanup()
		case <-bridgeDone:
		}
	}()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, err := io.Copy(conn, st)
		if err != nil {
			cleanup()
			return
		}
		if tc, ok := conn.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
	}()
	go func() {
		defer wg.Done()
		_, err := io.Copy(st, conn)
		if err != nil {
			cleanup()
			return
		}
		_ = st.CloseWrite()
	}()
	go func() {
		wg.Wait()
		close(bridgeDone)
		cleanup()
	}()

	return protocol.BoolResult{Value: true}, nil
}
