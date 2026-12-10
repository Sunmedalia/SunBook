package ui

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	stdpath "path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"sunbook/internal/acp"
	"sunbook/internal/agent"
	"sunbook/internal/agent/harness"
	"sunbook/internal/agent/llm"
	"sunbook/internal/config"
	"sunbook/internal/editor"
	"sunbook/internal/lsp"
	"sunbook/internal/review"
	"sunbook/internal/terminal"
	"sunbook/internal/workspace"
)

func isNativeAgentID(id string) bool {
	return id == config.NativeAgentID
}

// uiAgentHost bridges internal/agent.HostEnv to SunBook's live App event loop,
// open Piece-Tree buffers, Multi-LSP clients, Permission overlay, Review engine,
// and Local/Remote-SSH workspace.Backend.
//
// Harness tools call these methods from worker goroutines, so everything that
// would otherwise read App UI-goroutine state (a.root, a.ws, a.readOnly) is
// snapshotted at session creation. readOnly is kept current by setReadOnly via
// an atomic so a trust toggle takes effect immediately for an in-flight turn.
type uiAgentHost struct {
	app       *App
	laneID    int
	laneTitle string
	targetACP *acpState
	seq       uint64
	root      string
	agentName string
	bridge    *acpHostBridge
	ws        workspace.Backend
	isRemote  bool
	targetOS  string
	readOnly  atomic.Bool
	// secretEnv lists configured provider apiKeyEnv names that agent-run
	// commands must not inherit.
	secretEnv []string
}

// newUIAgentHost snapshots workspace state; it must run on the UI goroutine.
func newUIAgentHost(a *App, seq uint64, agentName string, bridge *acpHostBridge) *uiAgentHost {
	ws := a.workspace()
	target := ws.Target()
	root := a.root
	laneID := 0
	laneTitle := ""
	if lane := a.laneForACPState(a.acp); lane != nil {
		laneID = lane.ID
		laneTitle = a.laneDisplayName(lane)
		root = lane.effectiveRoot(a.root)
	}
	h := &uiAgentHost{
		app:       a,
		laneID:    laneID,
		laneTitle: laneTitle,
		targetACP: a.acp,
		seq:       seq,
		root:      root,
		agentName: agentName,
		bridge:    bridge,
		ws:        ws,
		isRemote:  target.IsRemote,
		targetOS:  runtime.GOOS,
	}
	if target.IsRemote && target.OS != "" {
		h.targetOS = target.OS
	}
	h.readOnly.Store(a.readOnly)
	return h
}

func (h *uiAgentHost) WorkspaceRoot() string      { return h.root }
func (h *uiAgentHost) IsRemote() bool             { return h.isRemote }
func (h *uiAgentHost) ReadOnly() bool             { return h.readOnly.Load() }
func (h *uiAgentHost) Backend() workspace.Backend { return h.ws }
func (h *uiAgentHost) TargetOS() string           { return h.targetOS }

func (h *uiAgentHost) PathGuard() acp.PathGuard {
	ws := h.ws
	return acp.PathGuard{
		Root:     h.root,
		IsRemote: h.isRemote,
		EvalSymlinks: func(ctx context.Context, p string) (string, error) {
			return ws.EvalSymlinks(ctx, p)
		},
	}
}

// relPath renders absPath relative to the snapshotted workspace root without
// touching App state from a worker goroutine.
func (h *uiAgentHost) relPath(absPath string) string {
	if absPath == "" {
		return ""
	}
	if h.root != "" {
		if rel, err := filepath.Rel(h.root, absPath); err == nil && rel != "" && !strings.HasPrefix(rel, "..") {
			return filepath.ToSlash(rel)
		}
	}
	return absPath
}

// encodeAgentWriteBytes re-applies the on-disk file's CRLF line endings and
// UTF-8 BOM to agent-produced LF text so agent edits do not silently convert
// Windows-style files. A BOM supplied by the agent itself is honored too.
func encodeAgentWriteBytes(normalized string, bom, crlf bool) (text string, out []byte, outBOM bool) {
	if strings.HasPrefix(normalized, "\ufeff") {
		normalized = strings.TrimPrefix(normalized, "\ufeff")
		bom = true
	}
	return normalized, agent.EncodeTextLike(normalized, bom, crlf), bom
}

// scrubbedSecretEnv returns NAME= overrides that blank every LLM credential
// variable in this process environment. terminal.StartOptions.Env is appended
// to the inherited environment, so blanking (rather than passing a filtered
// copy) is what actually hides the values from local agent commands.
func scrubbedSecretEnv(extra []string) []string {
	keep := map[string]bool{}
	for _, kv := range agent.SanitizedCommandEnv(extra...) {
		k, _, _ := strings.Cut(kv, "=")
		keep[k] = true
	}
	var out []string
	for _, kv := range os.Environ() {
		if k, _, ok := strings.Cut(kv, "="); ok && k != "" && !keep[k] {
			out = append(out, k+"=")
		}
	}
	return out
}

func (h *uiAgentHost) ReadWorkspaceText(ctx context.Context, absPath string) (string, bool, error) {
	resolved, err := h.PathGuard().ResolveRead(ctx, h.root, absPath)
	if err != nil {
		return "", false, err
	}
	type memSnap struct {
		found   bool
		dirty   bool
		content string
	}
	ch := make(chan memSnap, 1)
	h.app.post(func() {
		for _, d := range h.app.docs {
			if d != nil && d.Buffer != nil && sameCanonicalPath(d.Path, resolved) {
				ch <- memSnap{found: true, dirty: d.Dirty(), content: d.Buffer.String()}
				return
			}
		}
		ch <- memSnap{}
	})
	select {
	case snap := <-ch:
		if snap.found {
			if len(snap.content) > acp.MaxReadFileBytes {
				return "", snap.dirty, acp.ErrFileTooLarge
			}
			return snap.content, snap.dirty, nil
		}
	case <-ctx.Done():
		return "", false, ctx.Err()
	case <-time.After(2 * time.Second):
	}

	ws := h.ws
	if info, serr := ws.Stat(ctx, resolved); serr == nil && info.Size > acp.MaxReadFileBytes {
		return "", false, acp.ErrFileTooLarge
	}
	_, data, exists, _, err := ws.FileStore().OpenData(resolved)
	if err != nil {
		return "", false, err
	}
	if !exists {
		return "", false, os.ErrNotExist
	}
	if len(data) > acp.MaxReadFileBytes {
		return "", false, acp.ErrFileTooLarge
	}
	if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
		return "", false, acp.ErrInvalidTextContent
	}
	decoded, _, _ := editor.DecodeText(data)
	return decoded, false, nil
}

func (h *uiAgentHost) WriteWorkspaceText(ctx context.Context, absPath, content, agentName string) (agent.WriteOutcome, error) {
	return h.WriteWorkspaceTextChecked(ctx, absPath, content, agentName, agent.WriteCondition{})
}

func (h *uiAgentHost) WriteWorkspaceTextChecked(ctx context.Context, absPath, content, agentName string, cond agent.WriteCondition) (agent.WriteOutcome, error) {
	if h.ReadOnly() {
		return agent.WriteOutcome{}, errors.New("workspace is read-only")
	}
	if err := acp.ValidateTextPayload(content, acp.MaxWriteFileBytes); err != nil {
		return agent.WriteOutcome{}, err
	}
	resolved, err := h.PathGuard().ResolveWrite(ctx, h.root, absPath)
	if err != nil {
		return agent.WriteOutcome{}, err
	}
	if cond.MustNotExist {
		openCh := make(chan bool, 1)
		h.app.post(func() {
			for _, d := range h.app.docs {
				if d != nil && d.Buffer != nil && sameCanonicalPath(d.Path, resolved) {
					openCh <- true
					return
				}
			}
			openCh <- false
		})
		select {
		case hasOpen := <-openCh:
			if hasOpen {
				return agent.WriteOutcome{}, fmt.Errorf("%w: %s", agent.ErrFileExists, absPath)
			}
		case <-ctx.Done():
			return agent.WriteOutcome{}, ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
	ws := h.ws
	parentDir := filepath.Dir(resolved)
	if h.isRemote {
		parentDir = stdpath.Dir(resolved)
	}
	if parentDir != "" && parentDir != "." && parentDir != "/" {
		if err := ws.MkdirAll(ctx, parentDir, 0755); err != nil {
			return agent.WriteOutcome{}, err
		}
	}

	var (
		diskBase      string
		diskExists    bool
		diskBaseValid = true
		diskState     editor.DiskState
		diskBOM       bool
		diskCRLF      bool
	)
	_, data, exists, st, err := ws.FileStore().OpenData(resolved)
	if err != nil {
		return agent.WriteOutcome{}, err
	}
	if cond.MustNotExist && exists {
		return agent.WriteOutcome{}, fmt.Errorf("%w: %s", agent.ErrFileExists, absPath)
	}
	if cond.RequireOldState {
		if exists != cond.ExpectedOldExist {
			return agent.WriteOutcome{}, fmt.Errorf("%w: %s", agent.ErrWriteConflict, absPath)
		}
		if exists {
			if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
				return agent.WriteOutcome{}, fmt.Errorf("%w: %s", acp.ErrInvalidTextContent, absPath)
			}
			if cond.HasExpectedHash && st.Hash != cond.ExpectedOldHash {
				return agent.WriteOutcome{}, fmt.Errorf("%w: %s", agent.ErrWriteConflict, absPath)
			}
		}
	}
	if exists {
		diskExists = true
		diskState = st
		if bytes.IndexByte(data, 0) < 0 && utf8.Valid(data) {
			diskBase, diskBOM, diskCRLF = editor.DecodeText(data)
		} else {
			diskBaseValid = false
		}
	}

	// Keep OldText/NewText LF-normalized for diffs/review, but write bytes back
	// with the existing file's CRLF/BOM conventions.
	decodedText, writtenBytes, savedBOM := encodeAgentWriteBytes(strings.ReplaceAll(content, "\r\n", "\n"), diskBOM, diskCRLF)
	savedCRLF := diskCRLF
	h.app.recordSelfWriteFingerprint(resolved, writtenBytes)

	savedState, err := ws.FileStore().SaveData(resolved, writtenBytes, diskState.Hash, diskExists, false)
	if err != nil {
		if errors.Is(err, editor.ErrConflict) {
			if cond.MustNotExist {
				return agent.WriteOutcome{}, fmt.Errorf("%w: %s", agent.ErrFileExists, absPath)
			}
			return agent.WriteOutcome{}, fmt.Errorf("%w: %s", agent.ErrWriteConflict, absPath)
		}
		return agent.WriteOutcome{}, err
	}
	if inv, ok := ws.(workspace.SearchCacheInvalidator); ok {
		inv.InvalidateSearchCache([]string{resolved}, !diskExists)
	}
	diffRes := review.ComputeDiff(diskBase, decodedText, 1)

	doneCh := make(chan struct{}, 1)
	h.app.post(func() {
		defer func() { doneCh <- struct{}{} }()
		h.app.withACPSession(h.targetACP, func() {
			conflictNotice := h.app.checkSharedLaneWriteConflict(resolved, h.laneID, h.laneTitle)
			h.app.onACPFileWrittenWithState(resolved, diskBase, diskExists, diskBaseValid, decodedText, savedBOM, savedCRLF, agentName, savedState)
			_, revSt, _ := h.app.reviewTargetForCurrentACP()
			if revSt != nil && revSt.Session != nil {
				if rf := revSt.Session.FileByPath(h.app.canonicalReviewPath(resolved)); rf != nil {
					rf.Source = review.SourceNativeAgent
					if conflictNotice != "" {
						rf.ExternalConflict = true
					}
				}
				if conflictNotice != "" && h.app.reviewingAgent() {
					h.app.rebuildReviewRows()
				}
			}
			if conflictNotice != "" {
				h.app.appendACPSystemBlockKind("error", conflictNotice)
				h.app.notify(conflictNotice)
			}
		})
	})
	select {
	case <-doneCh:
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
	}
	return agent.WriteOutcome{
		AbsPath:   resolved,
		OldText:   diskBase,
		OldExists: diskExists,
		NewText:   decodedText,
		Added:     diffRes.Added,
		Removed:   diffRes.Removed,
	}, nil
}

func (h *uiAgentHost) ActiveDiagnostics(ctx context.Context, absPath string) ([]agent.DiagnosticItem, error) {
	ch := make(chan []agent.DiagnosticItem, 1)
	h.app.post(func() {
		var out []agent.DiagnosticItem
		targetURI := ""
		if strings.TrimSpace(absPath) != "" {
			targetURI = lsp.URI(absPath)
		}
		for uri, bundle := range h.app.diagnostics {
			if targetURI != "" && uri != targetURI {
				continue
			}
			p := lsp.Path(uri)
			if p == "" {
				p = uri
			}
			for _, d := range bundle.Diagnostics {
				out = append(out, agent.DiagnosticItem{
					Path:     p,
					Line:     d.Range.Start.Line + 1,
					Col:      d.Range.Start.Character + 1,
					Severity: lspSeverityLabel(d.Severity),
					Source:   d.Source,
					Message:  strings.TrimSpace(d.Message),
				})
			}
		}
		ch <- out
	})
	select {
	case res := <-ch:
		return res, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(2 * time.Second):
		return nil, nil
	}
}

func diagnosticsFingerprint(diags []lsp.Diagnostic) string {
	if len(diags) == 0 {
		return ""
	}
	var sb strings.Builder
	for _, d := range diags {
		fmt.Fprintf(&sb, "%d:%d:%d:%s\n", d.Range.Start.Line, d.Range.Start.Character, d.Severity, strings.TrimSpace(d.Message))
	}
	return sb.String()
}

func (h *uiAgentHost) WaitDiagnosticsAfterEdit(ctx context.Context, absPath string, wait time.Duration) ([]agent.DiagnosticItem, error) {
	if wait <= 0 {
		wait = 400 * time.Millisecond
	}
	// Check whether an active LSP client actually covers this file's language;
	// skip waiting completely (0ms) for markdown/JSON/config or unattached files.
	type lspProbe struct {
		covered bool
		fp      string
	}
	targetURI := ""
	if strings.TrimSpace(absPath) != "" {
		targetURI = lsp.URI(absPath)
	}
	probeCh := make(chan lspProbe, 1)
	h.app.post(func() {
		covered := false
		if absPath != "" {
			for _, rl := range h.app.resolveLanguages(absPath) {
				if h.app.clients[rl.ServerKey] != nil {
					covered = true
					break
				}
			}
		} else {
			covered = len(h.app.clients) > 0
		}
		fp := ""
		if covered && targetURI != "" {
			if bundle, ok := h.app.diagnostics[targetURI]; ok {
				fp = diagnosticsFingerprint(bundle.Diagnostics)
			}
		}
		probeCh <- lspProbe{covered: covered, fp: fp}
	})
	var initProbe lspProbe
	select {
	case initProbe = <-probeCh:
		if !initProbe.covered {
			return nil, nil
		}
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(500 * time.Millisecond):
		return nil, nil
	}

	// Reactive short polling: return early as soon as diagnostics for absPath update,
	// rather than blindly sleeping the full wait duration on every single edit.
	deadline := time.Now().Add(wait)
	pollInterval := 40 * time.Millisecond
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
		}
		if targetURI == "" {
			continue
		}
		curCh := make(chan string, 1)
		h.app.post(func() {
			if bundle, ok := h.app.diagnostics[targetURI]; ok {
				curCh <- diagnosticsFingerprint(bundle.Diagnostics)
				return
			}
			curCh <- ""
		})
		select {
		case curFP := <-curCh:
			if curFP != initProbe.fp {
				return h.ActiveDiagnostics(ctx, absPath)
			}
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	return h.ActiveDiagnostics(ctx, absPath)
}

func (h *uiAgentHost) QueryLSP(ctx context.Context, req agent.LSPQuery) (agent.LSPQueryResult, error) {
	type clientPick struct {
		client *lsp.Client
	}
	pickCh := make(chan clientPick, 1)
	h.app.post(func() {
		var chosen *lsp.Client
		if req.Path != "" {
			for _, rl := range h.app.resolveLanguages(req.Path) {
				if c := h.app.clients[rl.ServerKey]; c != nil {
					chosen = c
					break
				}
			}
		}
		if chosen == nil {
			for _, c := range h.app.clients {
				if c != nil {
					chosen = c
					break
				}
			}
		}
		pickCh <- clientPick{client: chosen}
	})
	var cl *lsp.Client
	select {
	case p := <-pickCh:
		cl = p.client
	case <-ctx.Done():
		return agent.LSPQueryResult{}, ctx.Err()
	case <-time.After(2 * time.Second):
		return agent.LSPQueryResult{}, errors.New("timed out resolving active LSP client")
	}
	if cl == nil {
		return agent.LSPQueryResult{}, errors.New("no active LSP server running for this file (open a file of this language first or use search_files/code_intel outline)")
	}

	callCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()

	type rpcResp struct {
		raw json.RawMessage
		err error
	}
	done := make(chan rpcResp, 1)

	var method string
	var params any
	switch req.Action {
	case "definition":
		method = "textDocument/definition"
		params = map[string]any{
			"textDocument": map[string]string{"uri": lsp.URI(req.Path)},
			"position":     lsp.Position{Line: max(0, req.Line-1), Character: max(0, req.Col-1)},
		}
	case "references":
		method = "textDocument/references"
		params = map[string]any{
			"textDocument": map[string]string{"uri": lsp.URI(req.Path)},
			"position":     lsp.Position{Line: max(0, req.Line-1), Character: max(0, req.Col-1)},
			"context":      map[string]bool{"includeDeclaration": true},
		}
	case "hover":
		method = "textDocument/hover"
		params = map[string]any{
			"textDocument": map[string]string{"uri": lsp.URI(req.Path)},
			"position":     lsp.Position{Line: max(0, req.Line-1), Character: max(0, req.Col-1)},
		}
	case "workspace_symbols":
		method = "workspace/symbol"
		params = map[string]any{"query": req.Query}
	default:
		return agent.LSPQueryResult{}, fmt.Errorf("unsupported LSP query %q", req.Action)
	}

	cl.Request(callCtx, method, params, func(raw json.RawMessage, err error) {
		done <- rpcResp{raw: raw, err: err}
	})

	var resp rpcResp
	select {
	case resp = <-done:
	case <-callCtx.Done():
		return agent.LSPQueryResult{}, callCtx.Err()
	}
	if resp.err != nil {
		return agent.LSPQueryResult{}, resp.err
	}

	switch req.Action {
	case "definition", "references":
		locs, err := lsp.ParseLocations(resp.raw)
		if err != nil {
			return agent.LSPQueryResult{}, err
		}
		if len(locs) == 0 {
			return agent.LSPQueryResult{Summary: fmt.Sprintf("No %s found.", req.Action)}, nil
		}
		var sb strings.Builder
		var acpLocs []acp.ToolCallLocation
		fmt.Fprintf(&sb, "LSP %s (%d result(s)):\n", req.Action, len(locs))
		limit := min(len(locs), 40)
		for i := 0; i < limit; i++ {
			l := locs[i]
			uri := l.TargetURI
			r := l.TargetSelectionRange
			if uri == "" {
				uri = l.URI
				r = l.Range
			}
			p := lsp.Path(uri)
			if p == "" {
				p = uri
			}
			ln := r.Start.Line + 1
			fmt.Fprintf(&sb, "  - %s:%d:%d\n", h.relPath(p), ln, r.Start.Character+1)
			if len(acpLocs) < 12 {
				lnCopy := ln
				acpLocs = append(acpLocs, acp.ToolCallLocation{Path: p, Line: &lnCopy})
			}
		}
		return agent.LSPQueryResult{Summary: sb.String(), Locations: acpLocs}, nil

	case "hover":
		hov, err := lsp.ParseHover(resp.raw)
		if err != nil {
			return agent.LSPQueryResult{}, err
		}
		if strings.TrimSpace(hov.Markdown) == "" {
			return agent.LSPQueryResult{Summary: "No hover documentation available at that position."}, nil
		}
		return agent.LSPQueryResult{Summary: hov.Markdown}, nil

	case "workspace_symbols":
		syms, err := lsp.ParseWorkspaceSymbols(resp.raw)
		if err != nil {
			return agent.LSPQueryResult{}, err
		}
		if len(syms) == 0 {
			return agent.LSPQueryResult{Summary: fmt.Sprintf("No workspace symbols matched %q.", req.Query)}, nil
		}
		var sb strings.Builder
		var acpLocs []acp.ToolCallLocation
		fmt.Fprintf(&sb, "Workspace symbols matching %q (%d):\n", req.Query, len(syms))
		limit := min(len(syms), 40)
		for i := 0; i < limit; i++ {
			s := syms[i]
			p := lsp.Path(s.URI)
			if p == "" {
				p = s.URI
			}
			ln := s.Range.Start.Line + 1
			fmt.Fprintf(&sb, "  - [%s] %s — %s:%d\n", lsp.SymbolKindName(s.Kind), s.Name, h.relPath(p), ln)
			if len(acpLocs) < 12 {
				lnCopy := ln
				acpLocs = append(acpLocs, acp.ToolCallLocation{Path: p, Line: &lnCopy})
			}
		}
		return agent.LSPQueryResult{Summary: sb.String(), Locations: acpLocs}, nil
	}
	return agent.LSPQueryResult{}, nil
}

func (h *uiAgentHost) RequestPermission(ctx context.Context, req acp.RequestPermissionParams) (acp.RequestPermissionResult, error) {
	return h.bridge.RequestPermission(ctx, req)
}

func (h *uiAgentHost) RunHostCommand(ctx context.Context, req agent.CommandRequest, onOutput func([]byte)) (agent.CommandResult, error) {
	if h.ReadOnly() {
		// Shell commands can mutate the workspace arbitrarily; refuse them in
		// Read-Only (untrusted) mode just like WriteWorkspaceText.
		return agent.CommandResult{}, errors.New("workspace is read-only: running commands is disabled until the folder is trusted")
	}
	if !h.IsRemote() {
		// Execute local agent commands over direct pipes + OS process-tree isolation
		// (macOS Seatbelt / Unix pgid / Windows Job Object + IOCP) instead of spinning
		// up an interactive PTY/ConPTY + VT emulator per command.
		local := agent.NewLocalHostEnv(h.root, false, true)
		local.SecretEnv = h.secretEnv
		return local.RunHostCommand(ctx, req, onOutput)
	}
	ws := h.ws
	cwd, err := h.PathGuard().ResolveDir(ctx, req.CWD)
	if err != nil {
		return agent.CommandResult{}, err
	}
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	shellBin := "/bin/sh"
	shellArgs := []string{"-c", req.Command}

	capBytes := req.OutputCap
	if capBytes <= 0 {
		capBytes = 256 * 1024
	}
	var (
		mu        sync.Mutex
		outBuf    bytes.Buffer
		truncated bool
		exitCode  = -1
		exitDone  = make(chan struct{})
		exitOnce  sync.Once
	)
	start := time.Now()
	var cmdEnv []string
	if !h.isRemote {
		// Remote shells never inherit this process's environment.
		cmdEnv = scrubbedSecretEnv(h.secretEnv)
	}
	sess, err := ws.StartTerminalWithOptions(runCtx, terminal.StartOptions{
		Shell:  shellBin,
		Args:   shellArgs,
		Env:    cmdEnv,
		Dir:    cwd,
		Width:  120,
		Height: 30,
		OnOutput: func(p []byte) {
			if len(p) == 0 {
				return
			}
			mu.Lock()
			if outBuf.Len()+len(p) <= capBytes {
				outBuf.Write(p)
			} else {
				truncated = true
				rem := capBytes - outBuf.Len()
				if rem > 0 {
					outBuf.Write(p[:rem])
				}
			}
			mu.Unlock()
			if onOutput != nil {
				onOutput(append([]byte(nil), p...))
			}
		},
		OnExited: func(info terminal.ExitInfo) {
			exitOnce.Do(func() {
				mu.Lock()
				exitCode = info.Code
				mu.Unlock()
				close(exitDone)
			})
		},
	})
	if err != nil {
		return agent.CommandResult{}, err
	}
	defer sess.Close()

	timedOut := false
	select {
	case <-exitDone:
	case <-runCtx.Done():
		timedOut = errors.Is(runCtx.Err(), context.DeadlineExceeded)
		sess.Close()
	}
	elapsed := time.Since(start)
	mu.Lock()
	out := outBuf.String()
	code := exitCode
	trunc := truncated
	mu.Unlock()
	if timedOut {
		code = -1
	}
	return agent.CommandResult{
		Output:    out,
		ExitCode:  code,
		TimedOut:  timedOut,
		Truncated: trunc,
		Duration:  elapsed,
	}, nil
}

func (h *uiAgentHost) RemoteProxyURL(ctx context.Context) (string, error) {
	return h.ws.RemoteProxyURL(ctx)
}

func lspSeverityLabel(sev int) string {
	switch sev {
	case 1:
		return "error"
	case 2:
		return "warning"
	case 3:
		return "info"
	default:
		return "hint"
	}
}

// --- Native Agent Session Lifecycle in Unified Agent Panel ---

// resolveNativeProxyURL returns the SSH-tunnelled proxy URL for a provider that
// opted into useSSHNetwork on a remote workspace. When the user explicitly asked
// for SSH networking but the proxy is unavailable, it fails closed instead of
// silently falling back to a direct connection from this machine.
func resolveNativeProxyURL(ctx context.Context, ws workspace.Backend, cfg config.LLMProviderConfig) (string, error) {
	if !cfg.UseSSHNetwork || ws == nil || !ws.Target().IsRemote {
		return "", nil
	}
	pu, err := ws.RemoteProxyURL(ctx)
	if err != nil {
		return "", fmt.Errorf("useSSHNetwork is enabled but the SSH network proxy is unavailable (refusing direct connection): %w", err)
	}
	if strings.TrimSpace(pu) == "" {
		return "", errors.New("useSSHNetwork is enabled but the SSH network proxy returned no URL (refusing direct connection)")
	}
	return pu, nil
}

func (a *App) newNativeProvider(id string, cfg config.LLMProviderConfig, apiKey, proxyURL string) (llm.Provider, error) {
	if a.nativeProviderFactory != nil {
		return a.nativeProviderFactory(id, cfg, apiKey, proxyURL)
	}
	return llm.NewProvider(id, cfg, apiKey, proxyURL)
}

// nativeProviderFingerprint summarizes every setting that is baked into a live
// Native Agent provider (active provider, kind, model, endpoint, headers,
// network routing, timeout, and a hash of the resolved API key) so config hot
// reload can detect when the running session is stale.
func nativeProviderFingerprint(na config.NativeAgentConfig, secrets map[string]string) string {
	if len(na.Providers) == 0 {
		na.Providers = config.DefaultNativeAgentProviders()
	}
	pid, pc, model := config.ResolveActiveNativeProvider(na, secrets)
	key, _ := config.ResolveProviderAPIKey(pid, pc, secrets)
	keySum := sha256.Sum256([]byte(key))
	hdrKeys := make([]string, 0, len(pc.Headers))
	for k := range pc.Headers {
		hdrKeys = append(hdrKeys, k)
	}
	sort.Strings(hdrKeys)
	var sb strings.Builder
	fmt.Fprintf(&sb, "%s|%s|%s|%s|%t|%d|%x", pid, strings.ToLower(pc.Kind), model, strings.TrimRight(strings.TrimSpace(pc.BaseURL), "/"), pc.UseSSHNetwork, pc.EffectiveTimeoutSec(), keySum[:8])
	for _, k := range hdrKeys {
		hs := sha256.Sum256([]byte(pc.Headers[k]))
		fmt.Fprintf(&sb, "|%s=%x", strings.ToLower(k), hs[:4])
	}
	fmt.Fprintf(&sb, "|sub=%s/%s", strings.TrimSpace(na.SubagentProvider), strings.TrimSpace(na.SubagentModel))
	return sb.String()
}

// nativeSessionStaleReason reports why the current native session must be
// rebuilt before it can accept a new prompt ("" when it is still valid).
func (a *App) nativeSessionStaleReason() string {
	st := a.acp
	if st == nil || st.nativeSession == nil {
		return ""
	}
	expectedRoot := a.root
	if lane := a.laneForACPState(st); lane != nil {
		expectedRoot = lane.effectiveRoot(a.root)
	}
	switch {
	case st.nativeHost == nil:
		return "session host missing"
	case st.nativeHost.root != expectedRoot:
		return "workspace changed"
	case a.readOnly || st.nativeHost.ReadOnly():
		return "workspace trust changed"
	case st.nativeConfigStale != "":
		return st.nativeConfigStale
	case st.nativeFingerprint != "" && st.nativeFingerprint != nativeProviderFingerprint(a.cfg.NativeAgent, a.cfg.AgentSecrets):
		// Covers in-app config edits that mutate a.cfg directly without a reload diff.
		return "provider configuration changed"
	}
	return ""
}

// onNativeAgentConfigReloaded is called after a config hot reload. When the
// provider/model/endpoint/key of the live native session changed, it tells the
// user and rebuilds the session immediately if idle (resuming the same
// transcript), or marks it stale so the next prompt rebuilds it.
// Changes to Skills or MCP servers are applied live without restarting the session.
func (a *App) onNativeAgentConfigReloaded() {
	st := a.acp
	if st == nil {
		return
	}
	st.skillsCacheLoaded = false
	a.invalidateWorkspaceMCPCache(st.nativeSession == nil && st.open)
	if st.nativeSession == nil {
		if isNativeAgentID(st.agentID) {
			a.syncNativeAgentIdleMetadata()
			if st.modes == nil {
				st.modes = harness.AvailableModes(a.cfg.NativeAgent.EffectiveMode())
			}
		}
		return
	}
	fingerprintChanged := st.nativeFingerprint != nativeProviderFingerprint(a.cfg.NativeAgent, a.cfg.AgentSecrets)
	if fingerprintChanged && !(st.turnActive || st.state == acp.StateCancelling) {
		resumeID := st.lastSessionID
		a.appendACPSystemBlock("Native Agent provider/model/endpoint/key changed · rebuilding session…")
		a.stopACPSession(false)
		a.startNativeAgentSession(resumeID)
		return
	}
	sess := st.nativeSession
	seq := st.connectSeq
	// Hot-apply context window, max output, and AutoCompact settings without restarting session.
	naCfg := config.CloneNativeAgentConfig(a.cfg.NativeAgent)
	if !fingerprintChanged {
		provCfg := naCfg.Providers[st.nativeProviderID]
		sess.UpdateRuntimeConfig(naCfg, provCfg)
		st.nativeCtxWindow = llm.ResolveModelInfoWithOverrides(st.nativeModel, provCfg, naCfg.ContextWindow, naCfg.MaxOutputTokens).ContextWindow
	}
	// Refresh skills live.
	st.skillsCache = sess.ReloadSkills(a.ctx, a.cfg.NativeAgent.Skills)
	st.skillsCacheLoaded = true
	// Reconcile MCP servers live in background using an immutable deep snapshot and
	// a UI-allocated monotonic revision so slower discoveries can never overwrite newer saves.
	mcpSecrets := config.CloneAgentMCPSecrets(a.cfg.AgentMCPSecrets)
	rev := sess.AllocateMCPRevision()
	runCtx := st.nativeCtx
	if runCtx == nil {
		runCtx = a.ctx
	}
	go func() {
		notes, applied := sess.ReconcileMCPServersWithRevision(runCtx, rev, naCfg, mcpSecrets)
		if !applied {
			return
		}
		statuses := sess.MCPStatus()
		a.post(func() {
			a.withACPSession(st, func() {
				if a.acp == nil || a.acp.connectSeq != seq || rev < a.acp.mcpAppliedRev {
					return
				}
				a.acp.mcpAppliedRev = rev
				a.acp.mcpStatuses = statuses
				for _, n := range notes {
					a.appendACPSystemBlockKind("mcp", n)
				}
				a.invalidate()
			})
		})
	}()
	if !fingerprintChanged {
		return
	}
	const reason = "provider configuration changed"
	st.nativeConfigStale = reason
	a.appendACPSystemBlock("Native Agent provider/model/endpoint/key changed · the session will be rebuilt before the next prompt")
	a.invalidate()
}

func (a *App) startNativeAgentSession(resumeSessionID string) {
	if a.readOnly {
		a.notify("Read-Only workspace · trust folder before starting SunBook Native Agent")
		a.promptTrustFolder(a.root, true)
		return
	}
	// Only replay a resumed transcript into an empty panel; rebuilding a session
	// in place (stop → prompt, config reload) keeps the visible transcript.
	st := a.ensureACP()
	replayTranscript := len(st.blocks) == 0
	a.stopACPSession(false)

	st.connectSeq++
	seq := st.connectSeq
	st.agentID = config.NativeAgentID
	st.lastError = ""
	st.stderrTail = ""
	st.state = acp.StateStarting

	naCfg := a.cfg.NativeAgent
	if len(naCfg.Providers) == 0 {
		naCfg.Providers = config.DefaultNativeAgentProviders()
	}
	providerID, providerCfg, model := config.ResolveActiveNativeProvider(naCfg, a.cfg.AgentSecrets)
	if providerID == "" || model == "" {
		st.agentName = "SunBook Native"
		st.state = acp.StateError
		st.lastError = "No LLM provider configured"
		a.appendACPSystemBlock("SunBook Native Agent: no LLM provider/model configured. Click Cfg or run Agent: Configure Native Agent…")
		a.invalidate()
		return
	}

	apiKey, keySrc := config.ResolveProviderAPIKey(providerID, providerCfg, a.cfg.AgentSecrets)
	var provider llm.Provider
	proxyURL, provErr := resolveNativeProxyURL(a.ctx, a.workspace(), providerCfg)
	if provErr == nil {
		provider, provErr = a.newNativeProvider(providerID, providerCfg, apiKey, proxyURL)
	}
	if provErr != nil {
		st.agentName = "SunBook Native"
		st.state = acp.StateError
		st.lastError = provErr.Error()
		a.appendACPSystemBlock("Failed to initialize provider " + providerID + ": " + provErr.Error())
		a.invalidate()
		return
	}

	// Optional fast subagent provider/model routing.
	var subProv llm.Provider
	subModel := strings.TrimSpace(naCfg.SubagentModel)
	if subPID := strings.TrimSpace(naCfg.SubagentProvider); subPID != "" {
		if spCfg, ok := naCfg.Providers[subPID]; ok && !spCfg.Disabled {
			sk, _ := config.ResolveProviderAPIKey(subPID, spCfg, a.cfg.AgentSecrets)
			subProxy, perr := resolveNativeProxyURL(a.ctx, a.workspace(), spCfg)
			if perr == nil {
				subProv, perr = a.newNativeProvider(subPID, spCfg, sk, subProxy)
			}
			if perr != nil {
				subProv = nil
				a.appendACPSystemBlock("Subagent provider " + subPID + " unavailable (using main provider): " + perr.Error())
			} else if subModel == "" {
				subModel = spCfg.DefaultModel
			}
		}
	}

	agName := "SunBook Native"
	lane := a.laneForACPState(st)
	root := a.root
	laneID := 0
	laneTitle := ""
	if lane != nil {
		root = lane.effectiveRoot(a.root)
		laneID = lane.ID
		laneTitle = a.laneDisplayName(lane)
	}
	bridge := &acpHostBridge{
		app:       a,
		targetACP: st,
		laneID:    laneID,
		laneTitle: laneTitle,
		seq:       seq,
		root:      root,
		agentName: agName,
		agentCfg: config.AgentConfig{
			Name:                 agName,
			PermissionTimeoutSec: naCfg.EffectivePermissionTimeoutSec(),
			SensitiveFilePolicy:  naCfg.EffectiveSensitiveFilePolicy(),
		},
	}
	host := newUIAgentHost(a, seq, agName, bridge)
	host.secretEnv = agent.ProviderSecretEnvNames(naCfg)

	wsKey := a.workspace().SessionKey(root)
	if wsKey == "" {
		wsKey = root
	}
	sessDir := ""
	cpDir := ""
	cfgDir := a.agentSkillsConfigDir()
	if a.cfg.FilePath != "" {
		dir := filepath.Dir(a.cfg.FilePath)
		sessDir = filepath.Join(dir, "agent-sessions")
		cpDir = filepath.Join(dir, "agent-checkpoints")
	}

	sess, err := harness.NewSession(harness.Options{
		AgentName:           agName,
		WorkspaceKey:        wsKey,
		SessionID:           resumeSessionID,
		SessionDir:          sessDir,
		CheckpointDir:       cpDir,
		ConfigDir:           cfgDir,
		Config:              config.CloneNativeAgentConfig(naCfg),
		MCPSecrets:          config.CloneAgentMCPSecrets(a.cfg.AgentMCPSecrets),
		WorkspaceMCPTrusted: !a.readOnly,
		ProviderID:          providerID,
		ProviderCfg:         providerCfg,
		Provider:            provider,
		Model:               model,
		SubagentProvider:    subProv,
		SubagentModel:       subModel,
		Host:                host,
		OnEvent: func(ev harness.Event) {
			a.post(func() {
				a.withACPSession(st, func() {
					if a.acp == nil || a.acp.connectSeq != seq {
						return
					}
					a.applyNativeAgentEvent(ev)
					a.touchADELaneActivity(st, ev.IsError)
				})
			})
		},
	})
	if err != nil {
		st.agentName = "SunBook Native"
		st.state = acp.StateError
		st.lastError = err.Error()
		a.appendACPSystemBlock("Failed to start Native Agent session: " + err.Error())
		a.invalidate()
		return
	}

	baseCtx := a.ctx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	sessCtx, sessCancel := context.WithCancel(baseCtx)
	st.nativeSession = sess
	st.nativeHost = host
	st.nativeCtx = sessCtx
	st.nativeCancel = sessCancel
	st.nativeConfigStale = ""
	st.nativeFingerprint = nativeProviderFingerprint(naCfg, a.cfg.AgentSecrets)
	st.nativeProviderID = providerID
	st.nativeModel = model
	st.nativeUsage = llm.Usage{}
	st.nativeLastPrompt = 0
	st.nativeCtxWindow = llm.ResolveModelInfoWithOverrides(model, providerCfg, naCfg.ContextWindow, naCfg.MaxOutputTokens).ContextWindow
	st.agentName = agName
	st.sessionID = sess.SessionID()
	st.lastSessionID = sess.SessionID()
	st.modes = harness.AvailableModes(sess.Mode())
	st.availableCommands = harness.AvailableCommands()
	st.skillsCache = sess.Skills(a.ctx)
	st.skillsCacheLoaded = true
	st.mcpAppliedRev = 0
	st.mcpStatuses = sess.MCPStatus()
	st.state = acp.StateReady
	st.lastError = ""

	keyStatus := "no API key set"
	if keySrc != "" {
		keyStatus = "key via " + keySrc
	} else if providerID == "ollama" {
		keyStatus = "local endpoint"
	}
	a.appendACPSystemBlock(fmt.Sprintf("SunBook Native ready · %s / %s (%s) · session %s",
		providerCfg.EffectiveName(providerID), model, keyStatus, shortID(sess.SessionID())))
	if keySrc == "" && providerID != "ollama" {
		a.appendACPSystemBlock("Tip: click Cfg (or F1 → Agent: Configure Native Agent…) to add an API key or switch to Ollama.")
	}
	if resumeSessionID != "" && replayTranscript {
		a.replayNativeSessionTranscript(sess)
	}
	a.invalidate()
	a.syncDaemonState(false)

	// Connect configured global and trusted-workspace MCP servers asynchronously so UI never stalls.
	// Allocate revision synchronously on the UI goroutine so any immediate config save takes precedence.
	initRev := sess.AllocateMCPRevision()
	go func() {
		notes, applied := sess.ConnectMCPServersWithRevision(sessCtx, initRev)
		if !applied {
			return
		}
		statuses := sess.MCPStatus()
		if len(notes) == 0 && len(statuses) == 0 {
			return
		}
		a.post(func() {
			a.withACPSession(st, func() {
				if a.acp == nil || a.acp.connectSeq != seq || initRev < a.acp.mcpAppliedRev {
					return
				}
				a.acp.mcpAppliedRev = initRev
				a.acp.mcpStatuses = statuses
				for _, n := range notes {
					a.appendACPSystemBlockKind("mcp", n)
				}
				a.invalidate()
			})
		})
	}()
}

// replayNativeSessionTranscript reconstructs the full active branch from disk
// (User prompts, Thinking chains, Tool calls + results, Assistant markdown,
// Compactions, Checkpoints, and cumulative token/cost telemetry).
func (a *App) replayNativeSessionTranscript(sess *harness.Session) {
	if sess == nil {
		return
	}
	st := a.ensureACP()
	nodes := sess.Store().ActiveLineageNodes()
	toolBlocksByID := make(map[string]*acpTranscriptBlock)
	var totalUsage llm.Usage
	lastPrompt := 0

	for _, n := range nodes {
		if n.Usage != nil {
			totalUsage.Add(*n.Usage)
			if tp := n.Usage.TotalPromptTokens(); tp > 0 {
				lastPrompt = tp
			}
		}
		switch n.Kind {
		case harness.NodeCompaction:
			if strings.TrimSpace(n.Summary) != "" {
				blk := a.newACPBlock(acpBlockSystem)
				blk.SystemKind = "compaction"
				blk.CreatedAt = n.Timestamp
				blk.Text.WriteString("Context compacted into structured handoff")
				blk.Rev++
			}
		case harness.NodeCheckpoint:
			lbl := fmt.Sprintf("Checkpoint %s", n.CheckpointID)
			if n.Label != "" {
				lbl += " · " + n.Label
			}
			blk := a.newACPBlock(acpBlockSystem)
			blk.SystemKind = "checkpoint"
			blk.CreatedAt = n.Timestamp
			blk.Text.WriteString(lbl)
			blk.Rev++
		case harness.NodeMessage:
			if n.Message == nil {
				continue
			}
			m := n.Message
			switch m.Role {
			case llm.RoleUser:
				// Only display the final user prompt part (earlier parts are attached workspace context).
				promptText := ""
				var chips []string
				for i, p := range m.Parts {
					if p.Type != "text" || strings.TrimSpace(p.Text) == "" {
						continue
					}
					if i == len(m.Parts)-1 {
						promptText = p.Text
					} else if strings.HasPrefix(p.Text, "[Attached ") {
						if end := strings.IndexByte(p.Text, ']'); end > 10 {
							chips = append(chips, "file:"+filepath.Base(p.Text[10:end]))
						}
					} else if strings.HasPrefix(p.Text, "<active_skill name=\"") {
						rest := strings.TrimPrefix(p.Text, "<active_skill name=\"")
						if name, _, ok := strings.Cut(rest, "\""); ok && name != "" {
							chips = append(chips, "skill:"+name)
						}
					}
				}
				if promptText == "" {
					for _, p := range m.Parts {
						if p.Type == "text" && strings.TrimSpace(p.Text) != "" {
							promptText = p.Text
							break
						}
					}
				}
				if promptText != "" {
					blk := a.newACPBlock(acpBlockUser)
					blk.CreatedAt = n.Timestamp
					blk.Chips = chips
					blk.Text.WriteString(promptText)
					blk.Rev++
				}

			case llm.RoleAssistant:
				var textBuf strings.Builder
				for _, p := range m.Parts {
					switch p.Type {
					case "thinking":
						if strings.TrimSpace(p.Text) != "" {
							blk := a.newACPBlock(acpBlockThought)
							blk.CreatedAt = n.Timestamp
							blk.Collapsed = true
							blk.Text.WriteString(p.Text)
							blk.Rev++
						}
					case "redacted_thinking":
						blk := a.newACPBlock(acpBlockThought)
						blk.CreatedAt = n.Timestamp
						blk.Collapsed = true
						blk.RedactedThinking = true
						blk.Rev++
					case "text":
						textBuf.WriteString(p.Text)
					case "tool_use":
						// Flush any preceding text before tool calls as intermediate process narration.
						if textBuf.Len() > 0 {
							ab := a.newACPBlock(acpBlockAssistant)
							ab.CreatedAt = n.Timestamp
							ab.Model = n.Model
							ab.Intermediate = true
							a.appendToACPBlock(ab, textBuf.String())
							textBuf.Reset()
						}
						a.markTurnAssistantsIntermediate()
						tb := a.newACPBlock(acpBlockToolCall)
						tb.CreatedAt = n.Timestamp
						tb.ToolCallID = p.ToolCallID
						tb.ToolName = p.ToolName
						tb.Title = p.ToolName
						tb.ToolKind = inferToolKindFromName(p.ToolName)
						if strings.HasPrefix(p.ToolName, "mcp__") {
							parts := strings.SplitN(strings.TrimPrefix(p.ToolName, "mcp__"), "__", 2)
							if len(parts) == 2 {
								tb.MCPServer = parts[0]
								tb.Title = fmt.Sprintf("MCP %s/%s", parts[0], parts[1])
							}
						}
						tb.Status = "completed"
						tb.Collapsed = true
						if len(p.Input) > 0 {
							tb.RawInput = append(json.RawMessage(nil), p.Input...)
							tb.ArgSummary = summarizeToolArgs(p.ToolName, p.Input)
						}
						tb.Rev++
						if p.ToolCallID != "" {
							toolBlocksByID[p.ToolCallID] = tb
						}
					}
				}
				if textBuf.Len() > 0 {
					ab := a.newACPBlock(acpBlockAssistant)
					ab.CreatedAt = n.Timestamp
					ab.Model = n.Model
					ab.HasPriorProcess = a.turnHasPriorProcess(ab)
					if n.Usage != nil {
						uCopy := *n.Usage
						ab.Usage = &uCopy
					}
					a.appendToACPBlock(ab, textBuf.String())
				}

			case llm.RoleTool:
				for _, p := range m.Parts {
					if p.Type != "tool_result" {
						continue
					}
					tb := toolBlocksByID[p.ToolCallID]
					if tb == nil {
						continue
					}
					if p.IsError {
						tb.Status = "failed"
						tb.IsError = true
					}
					if p.Text != "" {
						a.appendToACPBlock(tb, p.Text)
					}
					tb.Rev++
				}
			}
		}
	}
	if totalUsage.TotalPromptTokens() > 0 || totalUsage.OutputTokens > 0 {
		st.nativeUsage = totalUsage
		st.nativeLastPrompt = lastPrompt
	}
}

func inferToolKindFromName(name string) string {
	switch name {
	case "read_file", "list_files", "load_skill", "mcp_read_resource":
		return "read"
	case "search_files", "code_intel", "git_inspect":
		return "search"
	case "edit_file", "write_file":
		return "edit"
	case "run_command":
		return "execute"
	case "spawn_subagent", "update_plan":
		return "think"
	default:
		return "other"
	}
}

func (a *App) sendNativeAgentPrompt(promptText string) {
	a.sendNativeAgentPromptMode(promptText, false)
}

// nativePromptExtras converts collected ACP context blocks (excluding the final
// prompt block) into Native Agent extra context strings and focus paths.
func nativePromptExtras(blocks []acp.ContentBlock) (extraCtx, focusPaths []string) {
	for i := 0; i < len(blocks)-1; i++ {
		b := blocks[i]
		if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
			// Native Agent already embeds Workspace root & OS in the cached system prompt.
			if i == 0 && strings.HasPrefix(b.Text, "Workspace root: ") {
				continue
			}
			extraCtx = append(extraCtx, b.Text)
		} else if b.Type == "resource" && b.Resource != nil && b.Resource.Text != "" {
			extraCtx = append(extraCtx, fmt.Sprintf("[Attached %s]\n%s", b.Resource.URI, b.Resource.Text))
			if p := lsp.Path(b.Resource.URI); p != "" {
				focusPaths = append(focusPaths, p)
			}
		} else if b.Type == "resource_link" && b.URI != "" {
			name := b.Name
			if name == "" {
				name = b.URI
			}
			extraCtx = append(extraCtx, fmt.Sprintf("[Attached workspace file: %s (%s)]", name, b.URI))
			if p := lsp.Path(b.URI); p != "" {
				focusPaths = append(focusPaths, p)
			}
		}
	}
	return extraCtx, focusPaths
}

// queueNativeAgentInput delivers input typed while a Native Agent turn is
// running as a Pi-style steering message (Enter) or queued follow-up
// (Alt+Enter). It reports whether the input was consumed.
func (a *App) queueNativeAgentInput(st *acpState, promptText string, followUp bool) bool {
	if st.nativeSession == nil || st.state == acp.StateCancelling {
		return false
	}
	if strings.HasPrefix(strings.TrimSpace(promptText), "/") {
		a.notify("Slash commands run between turns; wait for the agent to finish or press Esc to cancel")
		return true
	}
	blocks, chipLabels := a.collectACPContextBlocks(promptText, true)
	extraCtx, _ := nativePromptExtras(blocks)
	pinned := append([]acpContextChip(nil), st.pinnedChips...)
	in := harness.QueuedInput{
		Text:         promptText,
		ExtraContext: extraCtx,
		Labels:       chipLabels,
		Meta:         pinned,
	}
	var ok bool
	if followUp {
		ok = st.nativeSession.FollowUpInput(in)
	} else {
		ok = st.nativeSession.SteerInput(in)
	}
	if !ok {
		return false
	}
	st.input = ""
	st.inputCursor = 0
	st.inputScroll = 0
	st.mentionOpen = false
	st.pinnedChips = nil
	st.autoFollow = true
	a.pushACPInputHistory(promptText)
	if followUp {
		a.notify("Follow-up queued · runs when the agent finishes this step")
	} else {
		a.notify("Steering sent · agent will adjust after the current tool")
	}
	a.invalidate()
	return true
}

// restoreQueuedNativeDrafts puts undelivered steering / follow-up messages
// (left over after a cancelled or paused turn) and their pinned attachments
// back into the composer.
func (a *App) restoreQueuedNativeDrafts(steering, followUp []harness.QueuedInput) {
	var texts []string
	var restoredChips []acpContextChip
	for _, in := range append(append([]harness.QueuedInput(nil), steering...), followUp...) {
		if t := strings.TrimSpace(in.Text); t != "" {
			texts = append(texts, t)
		}
		if chips, ok := in.Meta.([]acpContextChip); ok && len(chips) > 0 {
			restoredChips = append(restoredChips, chips...)
		}
	}
	if (len(texts) == 0 && len(restoredChips) == 0) || a.acp == nil {
		return
	}
	st := a.acp
	if len(texts) > 0 {
		draft := strings.Join(texts, "\n\n")
		if cur := strings.TrimSpace(st.input); cur != "" {
			draft += "\n\n" + st.input
		}
		st.input = draft
		st.inputCursor = len(st.input)
		st.historyIdx = -1
	}
	for _, chip := range restoredChips {
		dup := false
		for _, existing := range st.pinnedChips {
			if existing.Kind == chip.Kind && existing.Path == chip.Path && existing.SkillID == chip.SkillID && existing.ServerID == chip.ServerID {
				dup = true
				break
			}
		}
		if !dup {
			st.pinnedChips = append(st.pinnedChips, chip)
		}
	}
	if len(texts) > 0 {
		a.notify(fmt.Sprintf("Restored %d undelivered queued message(s) to the input box", len(texts)))
	}
}

func (a *App) sendNativeAgentPromptMode(promptText string, followUp bool) {
	st := a.ensureACP()
	if st.turnActive || st.state == acp.StateCancelling {
		if st.turnActive && a.queueNativeAgentInput(st, promptText, followUp) {
			return
		}
		if st.state == acp.StateCancelling {
			a.notify("Waiting for agent to finish cancelling the current turn…")
		} else {
			a.notify("Agent is finishing the current turn; press Enter again in a moment")
		}
		return
	}
	// Pure-UI slash shortcuts open interactive management modals directly.
	switch strings.ToLower(strings.TrimSpace(promptText)) {
	case "/history":
		st.input, st.inputCursor, st.inputScroll, st.mentionOpen = "", 0, 0, false
		a.chooseNativeAgentSessions()
		return
	case "/config":
		st.input, st.inputCursor, st.inputScroll, st.mentionOpen = "", 0, 0, false
		a.configureNativeAgent()
		return
	}
	if reason := a.nativeSessionStaleReason(); reason != "" {
		resumeID := st.lastSessionID
		expectedRoot := a.root
		if lane := a.laneForACPState(st); lane != nil {
			expectedRoot = lane.effectiveRoot(a.root)
		}
		if st.nativeHost == nil || st.nativeHost.root != expectedRoot {
			// Never resume a transcript (or reuse a host) bound to another workspace root.
			resumeID = ""
		}
		a.appendACPSystemBlock("Rebuilding Native Agent session (" + reason + ")…")
		a.stopACPSession(false)
		a.startNativeAgentSession(resumeID)
		if st.nativeSession == nil {
			return
		}
	}
	if st.nativeSession == nil || st.state == acp.StateStopped || st.state == acp.StateError {
		a.startNativeAgentSession(st.lastSessionID)
		if st.nativeSession == nil {
			return
		}
	}

	blocks, chipLabels := a.collectACPContextBlocks(promptText, true)
	extraCtx, focusPaths := nativePromptExtras(blocks)

	st.input = ""
	st.inputCursor = 0
	st.inputScroll = 0
	st.mentionOpen = false
	st.pinnedChips = nil
	st.autoFollow = true

	a.pushACPInputHistory(promptText)
	a.appendACPUserBlock(promptText, chipLabels)
	st.turnSeq++
	turnSeq := st.turnSeq
	connSeq := st.connectSeq
	turnCtx, cancel := context.WithCancel(a.ctx)
	st.turnCancel = cancel
	st.turnActive = true
	st.turnStartedAt = time.Now()
	st.state = acp.StatePrompting
	st.lastError = ""
	usageBefore := st.nativeUsage
	a.onACPTurnStarted(st.agentName, fmt.Sprintf("native-turn-%d", turnSeq))
	a.invalidate()
	a.syncDaemonState(false)

	sess := st.nativeSession
	go func() {
		defer cancel()
		stopReason, err := sess.Prompt(turnCtx, promptText, extraCtx, focusPaths)
		a.post(func() {
			a.withACPSession(st, func() {
				if a.acp == nil || a.acp.connectSeq != connSeq || a.acp.turnSeq != turnSeq {
					return
				}
				a.acp.turnActive = false
				a.acp.turnCancel = nil
				a.acp.state = acp.StateReady
				if steer, follow := sess.ClearQueues(); len(steer)+len(follow) > 0 {
					a.restoreQueuedNativeDrafts(steer, follow)
				}
				a.finalizeStreamingThoughts()
				a.finalizeStreamingAssistants()
				// Attach turn usage delta + duration to the last assistant block of this turn.
				turnElapsedMs := time.Since(a.acp.turnStartedAt).Milliseconds()
				turnDelta := llm.Usage{
					InputTokens:       max(0, a.acp.nativeUsage.InputTokens-usageBefore.InputTokens),
					OutputTokens:      max(0, a.acp.nativeUsage.OutputTokens-usageBefore.OutputTokens),
					CacheReadTokens:   max(0, a.acp.nativeUsage.CacheReadTokens-usageBefore.CacheReadTokens),
					CacheWriteTokens:  max(0, a.acp.nativeUsage.CacheWriteTokens-usageBefore.CacheWriteTokens),
					ReasoningTokens:   max(0, a.acp.nativeUsage.ReasoningTokens-usageBefore.ReasoningTokens),
					EstimatedCostNano: max(int64(0), a.acp.nativeUsage.EstimatedCostNano-usageBefore.EstimatedCostNano),
				}
				for i := len(a.acp.blocks) - 1; i >= 0; i-- {
					b := a.acp.blocks[i]
					if b.Kind == acpBlockUser {
						break
					}
					if b.Kind == acpBlockAssistant {
						if turnDelta.TotalPromptTokens() > 0 || turnDelta.OutputTokens > 0 {
							uCopy := turnDelta
							b.Usage = &uCopy
						}
						b.DurationMs = turnElapsedMs
						b.Rev++
						break
					}
				}
				if err != nil {
					if errors.Is(err, context.Canceled) {
						a.appendACPSystemBlock("Turn cancelled")
					} else {
						a.acp.lastError = err.Error()
						a.appendACPSystemBlockKind("error", "Native Agent error: "+err.Error())
					}
				} else if stopReason != "" && stopReason != acp.StopReasonEndTurn {
					a.appendACPSystemBlock("Stopped: " + stopReason)
				}
				a.touchADELaneActivity(st, true)
				a.onACPTurnFinished(a.acp.agentName)
				a.invalidate()
				a.syncDaemonState(false)
			})
		})
	}()
}

func (a *App) applyNativeAgentEvent(ev harness.Event) {
	st := a.ensureACP()
	switch ev.Kind {
	case harness.EventTextDelta:
		if ev.Text != "" {
			a.finalizeStreamingThoughts()
			blk := a.ensureStreamingACPBlock(acpBlockAssistant, ev.MessageID)
			blk.Streaming = true
			if !blk.HasPriorProcess && a.turnHasPriorProcess(blk) {
				blk.HasPriorProcess = true
			}
			if blk.StartedAt.IsZero() {
				blk.StartedAt = time.Now()
			}
			if blk.Model == "" {
				blk.Model = st.nativeModel
			}
			a.appendToACPBlock(blk, ev.Text)
			a.scheduleACPRender()
		}
	case harness.EventThinkingDelta:
		if ev.Text != "" {
			blk := a.ensureStreamingACPBlock(acpBlockThought, ev.MessageID)
			if blk.StartedAt.IsZero() {
				blk.StartedAt = time.Now()
			}
			blk.Streaming = true
			a.appendToACPBlock(blk, ev.Text)
			a.scheduleACPRender()
		}
	case harness.EventThinkingDone:
		if ev.Redacted {
			blk := a.newACPBlock(acpBlockThought)
			blk.MessageID = ev.MessageID
			blk.RedactedThinking = true
			blk.Collapsed = true
			blk.Rev++
			a.invalidate()
			return
		}
		autoCollapse := a.cfg.NativeAgent.UI.EffectiveThinkingDisplay() == config.ThinkingDisplayStreamCollapse
		for i := len(st.blocks) - 1; i >= 0; i-- {
			b := st.blocks[i]
			if b.Kind == acpBlockThought && (ev.MessageID == "" || b.MessageID == ev.MessageID) {
				b.Streaming = false
				b.FinishedAt = time.Now()
				if ev.DurationMs > 0 {
					b.DurationMs = ev.DurationMs
				}
				if autoCollapse && !b.UserToggled {
					b.Collapsed = true
				}
				b.Rev++
				break
			}
		}
		a.invalidate()
	case harness.EventPlanUpdate:
		a.applyACPSessionUpdate(st.sessionID, acp.ParsedUpdate{
			Kind: acp.UpdatePlan,
			Plan: ev.Plan,
		})
	case harness.EventModeChanged:
		if st.modes == nil {
			st.modes = harness.AvailableModes(ev.Mode)
		} else {
			st.modes.CurrentModeID = ev.Mode
		}
		a.invalidate()
	case harness.EventToolStart, harness.EventToolUpdate, harness.EventToolDone:
		a.finalizeStreamingThoughts()
		if ev.Kind == harness.EventToolStart {
			a.markTurnAssistantsIntermediate()
		}
		title := ev.Title
		kind := ev.ToolKind
		status := ev.Status
		tc := &acp.ToolCallUpdatePayload{
			ToolCallID: ev.ToolCallID,
			Title:      &title,
			Kind:       &kind,
			Status:     &status,
			Locations:  ev.Locations,
			RawInput:   ev.RawInput,
		}
		for _, d := range ev.Diffs {
			var oldPtr *string
			if d.OldExists {
				oc := d.OldText
				oldPtr = &oc
			}
			tc.Content = append(tc.Content, acp.ToolCallContent{
				Type:    "diff",
				Path:    d.Path,
				OldText: oldPtr,
				NewText: d.NewText,
			})
		}
		if ev.Kind == harness.EventToolDone && ev.Text != "" && len(ev.Diffs) == 0 {
			tc.Content = append(tc.Content, acp.ToolCallContent{
				Type:    "content",
				Content: &acp.ContentBlock{Type: "text", Text: ev.Text},
			})
		}
		a.applyACPToolCallUpdate(tc)
		for i := len(st.blocks) - 1; i >= 0; i-- {
			b := st.blocks[i]
			if b.Kind == acpBlockToolCall && b.ToolCallID == ev.ToolCallID {
				if ev.ToolName != "" {
					b.ToolName = ev.ToolName
				}
				if ev.MCPServer != "" {
					b.MCPServer = ev.MCPServer
				}
				if len(ev.RawInput) > 0 {
					b.RawInput = append(json.RawMessage(nil), ev.RawInput...)
					b.ArgSummary = summarizeToolArgs(b.ToolName, b.RawInput)
				}
				if ev.SpillPath != "" {
					b.SpillPath = ev.SpillPath
				}
				if ev.DurationMs > 0 {
					b.DurationMs = ev.DurationMs
				}
				if ev.IsError {
					b.IsError = true
				}
				if ev.TermTail != "" {
					b.TermTail = ev.TermTail
				}
				b.Rev++
				break
			}
		}
		a.invalidate()
	case harness.EventSubagentStart:
		a.finalizeStreamingThoughts()
		a.markTurnAssistantsIntermediate()
		blk := a.newACPBlock(acpBlockToolCall)
		blk.ToolCallID = ev.SubagentID
		blk.ToolName = "spawn_subagent"
		blk.SubagentRole = ev.SubagentRole
		blk.Title = ev.Title
		blk.ToolKind = "think"
		blk.Status = "in_progress"
		blk.StartedAt = time.Now()
		blk.Collapsed = true
		if ev.Text != "" {
			a.appendToACPBlock(blk, "Task: "+ev.Text)
		}
		a.invalidate()
	case harness.EventSubagentDone:
		for i := len(st.blocks) - 1; i >= 0; i-- {
			if st.blocks[i].Kind == acpBlockToolCall && st.blocks[i].ToolCallID == ev.SubagentID {
				blk := st.blocks[i]
				if ev.Title != "" {
					blk.Title = ev.Title
				}
				blk.FinishedAt = time.Now()
				if ev.IsError {
					blk.Status = "failed"
					blk.IsError = true
				} else {
					blk.Status = "completed"
				}
				if ev.Text != "" {
					a.appendToACPBlock(blk, "\n"+ev.Text)
				}
				blk.Rev++
				break
			}
		}
		a.invalidate()
	case harness.EventUsageUpdate:
		if ev.TotalUsage != nil {
			st.nativeUsage = *ev.TotalUsage
		}
		if ev.LastPromptTokens > 0 || ev.TotalUsage != nil {
			st.nativeLastPrompt = ev.LastPromptTokens
		}
		if ev.ContextWindow > 0 {
			st.nativeCtxWindow = ev.ContextWindow
		}
		a.invalidate()
	case harness.EventMCPStatusChanged:
		st.mcpStatuses = ev.MCPServers
		a.invalidate()
	case harness.EventCompacted:
		if ev.Text != "" {
			a.appendACPSystemBlockKind("compaction", ev.Text)
			a.invalidate()
		}
	case harness.EventCheckpointCreated:
		if ev.Text != "" {
			a.appendACPSystemBlockKind("checkpoint", ev.Text)
			a.invalidate()
		}
	case harness.EventUserMessageInjected:
		// A queued steering / follow-up message entered the running turn: close
		// the current streaming blocks so the transcript stays chronological.
		a.finalizeStreamingThoughts()
		a.finalizeStreamingAssistants()
		tag := "steer"
		if ev.SystemKind == "follow_up" {
			tag = "follow-up"
		}
		a.appendACPUserBlock(ev.Text, append([]string{tag}, ev.Labels...))
		st.autoFollow = true
		a.invalidate()
	case harness.EventSystemNotice:
		if ev.Text != "" {
			kind := ev.SystemKind
			if kind == "" {
				if ev.IsError {
					kind = "error"
				} else {
					a.appendACPSystemBlock(ev.Text)
					a.invalidate()
					return
				}
			}
			a.appendACPSystemBlockKind(kind, ev.Text)
			a.invalidate()
		}
	}
}

func formatNativeTelemetryStrip(st *acpState) string {
	if st == nil || !isNativeAgentID(st.agentID) {
		return ""
	}
	var parts []string
	if st.nativeCtxWindow > 0 {
		pct := min(100, st.nativeLastPrompt*100/st.nativeCtxWindow)
		parts = append(parts, fmt.Sprintf("CTX %d%%", pct))
	}
	if hit := st.nativeUsage.CacheHitRatio(); hit > 0 {
		parts = append(parts, fmt.Sprintf("Cache %.0f%%", hit*100))
	}
	if cost := st.nativeUsage.EstimatedCostUSD(); cost > 0 {
		parts = append(parts, fmt.Sprintf("$%.3f", cost))
	}
	if len(parts) == 0 && st.nativeModel != "" {
		return st.nativeModel
	}
	return strings.Join(parts, " · ")
}
