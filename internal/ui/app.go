// Package ui owns application state on one event loop. Workers only post closures
// back to that loop; they never mutate documents, views or modal dialogs directly.
package ui

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/odvcencio/gotreesitter"
	"sunbook/internal/clipboard"
	"sunbook/internal/config"
	"sunbook/internal/editor"
	gitservice "sunbook/internal/git"
	"sunbook/internal/lsp"
	"sunbook/internal/plugin"
	"sunbook/internal/syntax"
	"sunbook/internal/terminal"
	"sunbook/internal/text"
	"sunbook/internal/workspace"
)

type rect struct{ X, Y, W, H int }

func (r rect) contains(x, y int) bool { return x >= r.X && x < r.X+r.W && y >= r.Y && y < r.Y+r.H }

type treeEntry struct {
	Path, Name string
	Depth      int
	Dir        bool
}
type button struct {
	rect
	Command, Hint string
	Disabled      bool
}
type item struct {
	Label, Detail string
	Search        string
	Badge         string
	BadgeKind     string
	Icon          string
	IconColor     tcell.Color
	IconSlot      int
	Path          string
	Line          int
	Dir           bool
	Action        func()
	Swatch        [3]string
	FontPreset    string
	IconTheme     string
	ThemePreset   string
	Matches       []int
}
type modal struct {
	FindNavigate                 func(bool)
	Open                         *openPicker
	Preview                      *pickerPreview
	Store                        *pluginStoreModal
	FontPreview                  *fontDisplayPreview
	IconPreview                  *iconPreview
	ThemePreview                 *themePreview
	Subtitle, Placeholder, Empty string
	Accept                       func(bool)
	Complete, Parent             func()
	Title, Input, Hint           string
	InputRect                    rect
	InputOffset                  int
	Cursor                       int
	Items, Visible               []item
	Selected, Top                int
	InputEnabled, Filter         bool
	Secret                       bool
	ClearSecret                  func()
	Compact                      bool
	AutoHeight                   bool
	ExitPrompt                   bool
	Body                         []string
	BodyTop, BodyH, ListY, ListH int
	ListW                        int
	BodyLeft                     int
	Submit                       func(string, int)
	Changed                      func(string)
	Cancel                       func()
}
type command struct {
	ID, Label, Key string
	Run            func()
}
type tokenSpan struct {
	Start, End int
	Style      tcell.Style
}
type highlights struct {
	Version int
	Spans   []tokenSpan
}
type docSyntaxState struct {
	doc          *syntax.Document
	path         string
	buffer       *text.Buffer
	pendingEdits []gotreesitter.InputEdit
	needsFull    bool
	folds        []syntax.FoldRange
	symbols      []syntax.CompletionSymbol
	lastSymbols  []syntax.SymbolCrumb
	closed       bool
}
type App struct {
	screen                                                tcell.Screen
	cfg                                                   config.Config
	ws                                                    workspace.Backend
	remote                                                *remoteUIState
	localRoot                                             string
	root                                                  string
	readOnly                                              bool
	sessionTrusted                                        []string
	plugins                                               *plugin.Manager
	pluginStatuses                                        []plugin.Status
	pluginSelected, pluginTop                             int
	pluginSelectID                                        string
	pluginFilter                                          string
	pluginFilterCursor, pluginFilterOffset                int
	pluginFilterRect                                      rect
	pluginListRect                                        rect
	pluginListSlots                                       int
	pluginCommandHits                                     []pluginCommandHit
	pluginCommandHover                                    string
	pluginStatusBars                                      map[pluginStatusBarKey]*pluginStatusBarState
	pluginSettingsVersion                                 map[string]uint64
	lastPluginResult                                      *pluginOutcome
	markdownPreview                                       *pluginSplitPreview
	pluginStoreCancel                                     context.CancelFunc
	pluginStoreGeneration                                 uint64
	pluginStoreLoading                                    bool
	pluginStoreInstalling                                 bool
	pluginStoreInstallingID                               string
	pluginStoreFilter                                     string
	pluginStoreError                                      string
	pluginStoreHTTP                                       *http.Client
	pluginCatalog                                         []plugin.StorePlugin
	pluginRefreshing                                      bool
	pluginRefreshPending                                  bool
	pluginReviewAfterRefresh                              string
	ctx                                                   context.Context
	cancel                                                context.CancelFunc
	updates                                               chan func()
	repaint                                               bool
	lastDraw, nextDisk                                    time.Time
	nextPluginScan                                        time.Time
	maintenanceDue                                        map[*editor.Document]time.Time
	maintenanceRunning                                    map[*text.Buffer]bool
	docs                                                  []*editor.Document
	preview                                               *editor.Document
	previewSourcePath                                     string
	previewSearch                                         previewSearchHit
	views                                                 [2]*editor.View
	viewCache                                             [2]map[*editor.Document]*editor.View
	active                                                int
	split                                                 bool
	splitRatio                                            float64
	zen, zenSavedSidebar, zenSavedPanel                   bool
	sidebar                                               bool
	sidebarView                                           string
	activityRect                                          rect
	sideHits                                              []sideHit
	sidebarWidth, panelHeight                             int
	panelWidth                                            int
	panelDock                                             string
	editorArea, panelDivider                              rect
	tabDrag                                               *tabDragState
	focus, panel                                          string
	panelVisible                                          bool
	tree                                                  []treeEntry
	treeAll                                               []treeEntry
	treeQuery                                             string
	treeQueryCursor, treeQueryOffset                      int
	treeFilterRect                                        rect
	treeFiles                                             fileIndex
	treeMatchQuery                                        string
	treeMatches                                           []int
	treeIndexReady, treeIndexLoading                      bool
	treeIndexSeq                                          int
	treeIndexCancel                                       context.CancelFunc
	treeSelected, treeTop                                 int
	treePath, newFileDir                                  string
	newFileDirs                                           map[*editor.Document]string
	expanded                                              map[string]bool
	treeSeq                                               int
	treeCancel                                            context.CancelFunc
	modal                                                 *modal
	pickerCache                                           *pickerPreviewCache
	replaceSeq                                            int
	overlays                                              overlayCompositor
	commands                                              []command
	bindings                                              map[string]string
	message                                               string
	prefix                                                string
	termPrefix                                            string
	messageUntil                                          time.Time
	quit                                                  bool
	clipboard                                             clipboard.Clipboard
	clipboardJobs                                         []func()
	clients                                               map[string]*lsp.Client
	clientConfigs                                         map[string]string
	clientStderrs                                         map[string]string
	starting                                              map[string]bool
	startCancels                                          map[string]context.CancelFunc
	startDones                                            map[string]chan struct{}
	stopping                                              map[string]chan struct{}
	languageSeq                                           int
	languageKeySeq                                        map[string]int
	serverErrors                                          map[string]string
	opened                                                map[*editor.Document]*lsp.Client
	diagnostics                                           map[string]lsp.Diagnostics
	diagnosticCache                                       map[*editor.Document]*diagnosticCache
	highlight                                             map[*editor.Document]highlights
	highlightPending                                      map[*editor.Document]int
	highlightDue                                          map[*editor.Document]time.Time
	highlightRunning                                      map[*editor.Document]bool
	syntaxDocs                                            map[*editor.Document]*docSyntaxState
	completionCancel                                      context.CancelFunc
	completionAcceptCancel                                context.CancelFunc
	completionAcceptSeq                                   uint64
	completionReq                                         *completionRequestState
	completion                                            *completionState
	completionDue                                         time.Time
	completionTriggerKind                                 int
	completionTriggerChar                                 string
	completionPreserving                                  bool
	inlineCompletion                                      *inlineCompletionState
	inlineCompletionDue                                   time.Time
	inlineCompletionPollDue                               time.Time
	inlineCompletionPending                               *inlineCompletionPending
	inlineCompletionInFlight                              bool
	inlineCompletionReqID                                 uint64
	inlineCompletionPreserving                            bool
	ghostVirtual                                          [2]ghostVirtualSpan
	inlineDiagnosticsDisabled                             bool
	hoverFloat                                            *hoverFloatState
	sigFloat                                              *signatureFloatState
	sigCancel                                             context.CancelFunc
	wsSymbolCancel                                        context.CancelFunc
	wsSymbolSeq                                           int
	jumpList                                              jumpHistory
	semanticSel                                           semanticSelectionState
	git                                                   gitservice.Status
	branches                                              []gitservice.Branch
	branchBase                                            gitservice.Status
	branchSeq                                             int
	mergeInProgress                                       bool
	gitError                                              string
	gitSelected, gitTop, problemSelected, problemTop      int
	gitBusy                                               bool
	gitReading                                            bool
	gitSeq                                                int
	gitMessage, gitFilter                                 string
	gitMessageCursor, gitMessageTop                       int
	gitGroupFocus                                         string
	gitCollapsed                                          map[string]bool
	gitFilterCursor, gitFilterOffset                      int
	gitMessageRect, gitFilterRect                         rect
	gitListY                                              int
	gitOperation                                          string
	gitActionError                                        string
	gitViewSeq                                            int
	comparison                                            *gitComparison
	gitLog                                                []gitservice.Revision
	gitLogPath, gitLogError                               string
	gitLogSelected, gitLogTop, gitLogSeq                  int
	gitLogNode                                            string
	gitLogOpen, gitLogCollapsed                           map[string]bool
	gitLogHeight                                          int
	gitLogReading, gitLogLoaded, gitLogExpanded           bool
	gitLogRefreshed                                       time.Time
	gitChangesRect, gitLogRect, gitLogHeader              rect
	gitUX                                                 *gitUXState
	term                                                  *terminal.Session
	termOffset                                            int
	termScrollTop                                         int
	termExited                                            bool
	termSeq                                               int
	terminals                                             []*terminalTab
	terminalActive                                        *terminalTab
	terminalMenu                                          *terminalMenu
	termFind                                              *terminalFind
	termPasteReady                                        bool
	termCopySeq                                           int
	termFocusedSession                                    *terminal.Session
	termInspecting                                        bool
	termWake                                              chan struct{}
	panelMaximized                                        bool
	panelHeaderRect, panelScrollRect                      rect
	windowFocused                                         bool
	lastCursorStyle                                       tcell.CursorStyle
	closingTerminals                                      sync.WaitGroup
	themeSyntax                                           string
	terminalColors                                        terminal.DefaultColors
	iconCaps                                              terminal.IconCapabilities
	themeColorCache                                       map[tcell.Color]tcell.Color
	fileCheck                                             bool
	fileCheckForce                                        bool
	fileStates                                            map[*editor.Document]filePollState
	searchCancel                                          context.CancelFunc
	findQuery                                             string
	searchQuery                                           string
	searchCursor, searchOffset, searchSelected, searchTop int
	searchInputRect                                       rect
	searchResults                                         []searchHit
	searchRunning                                         bool
	searchError                                           string
	searchSeq                                             int
	searchDue                                             time.Time
	searchOptions                                         searchOptions
	searchIncludeCursor, searchIncludeOffset              int
	searchExcludeCursor, searchExcludeOffset              int
	searchIncludeRect, searchExcludeRect                  rect
	searchPathsVisible, searchTruncated                   bool
	searchCollapsed                                       map[string]bool
	searchGroupHits                                       []searchGroupHit
	recentFiles                                           []string
	rects                                                 [2]rect
	editorRows                                            [2][]editor.DisplayRow
	sideRect, panelRect                                   rect
	tabs                                                  []struct {
		rect
		Doc *editor.Document
	}
	modalRect                             rect
	buttons                               []button
	hoverCommand, hoverHint               string
	pressedCommand                        string
	pressedUntil                          time.Time
	drag                                  string
	dragGroup                             int
	lastButtons                           tcell.ButtonMask
	clickTime                             time.Time
	clickX, clickY, clickCount            int
	mouseClicks                           uint64
	themeSeq                              int
	scrollbars                            []contentScrollbar
	scrollDrag                            *scrollbarDrag
	daemon                                *DaemonHost
	detachedScreen                        *detachedScreen
	attached                              bool
	hasEverAttached                       bool
	shuttingDown                          atomic.Bool
	clientHandle                          DaemonClientHandle
	lastDaemonSnap                        DaemonSnapshot
	configChangeNotifier                  func(context.Context)
	mouseCaptureSync                      mouseCaptureFileState
	mouseCaptureSaveFailed                bool
	mouseCaptureFailedDisk                mouseCaptureFileState
	treeRevealPath                        string
	inPaste                               bool
	pasteBuf                              strings.Builder
	base, muted, accent, chrome, selected tcell.Style
	colors                                palette
}

func (a *App) Root() string { return a.root }

// SetConfigChangeNotifier installs a callback invoked after saving shared
// configuration so standalone and Remote-SSH instances can notify sibling
// background daemons immediately.
func (a *App) SetConfigChangeNotifier(fn func(context.Context)) {
	a.configChangeNotifier = fn
}

func New(screen tcell.Screen, cfg config.Config, path string) (*App, error) {
	root, e := os.Getwd()
	if e != nil {
		return nil, e
	}
	var file string
	if path != "" {
		path, e = filepath.Abs(path)
		if e != nil {
			return nil, e
		}
		st, err := os.Stat(path)
		if err == nil && st.IsDir() {
			root = path
		} else if err == nil || os.IsNotExist(err) {
			root = filepath.Dir(path)
			file = path
		} else {
			return nil, err
		}
	}
	// Match the canonical paths used by editor.Open so recent files and indexes agree.
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}
	ctx, cancel := context.WithCancel(context.Background())
	a := &App{screen: screen, cfg: cfg, ws: workspace.NewLocalBackend(), localRoot: root, root: root, ctx: ctx, cancel: cancel, updates: make(chan func(), 256), termWake: make(chan struct{}, 1), sidebar: true, sidebarWidth: 26, panelHeight: 12, panelWidth: 40, focus: "editor", panel: "Terminal", splitRatio: .5, windowFocused: true, expanded: map[string]bool{root: true}, clients: map[string]*lsp.Client{}, clientConfigs: map[string]string{}, clientStderrs: map[string]string{}, starting: map[string]bool{}, startCancels: map[string]context.CancelFunc{}, startDones: map[string]chan struct{}{}, stopping: map[string]chan struct{}{}, languageKeySeq: map[string]int{}, serverErrors: map[string]string{}, opened: map[*editor.Document]*lsp.Client{}, diagnostics: map[string]lsp.Diagnostics{}, highlight: map[*editor.Document]highlights{}, highlightPending: map[*editor.Document]int{}}
	if !a.isFolderTrusted(root) {
		a.sessionTrusted = []string{a.canonicalFolderPath(root)}
	}
	for i := range a.viewCache {
		a.viewCache[i] = map[*editor.Document]*editor.View{}
	}
	a.highlightDue = map[*editor.Document]time.Time{}
	a.sidebarView = "Explorer"
	a.searchOptions.Regex = true
	a.highlightRunning = map[*editor.Document]bool{}
	a.syntaxDocs = map[*editor.Document]*docSyntaxState{}
	a.pluginStatusBars = map[pluginStatusBarKey]*pluginStatusBarState{}
	a.pluginSettingsVersion = map[string]uint64{}
	a.overlays = newOverlayCompositor()
	a.iconCaps = terminal.DetectCurrentIconCapabilities()
	a.plugins = plugin.NewManager(ctx, a.pluginDirectory())
	a.initTheme()
	a.screen.SetStyle(a.base)
	a.registerCommands()
	if file != "" {
		if e = a.open(file); e != nil {
			cancel()
			return nil, e
		}
	} else if !a.restoreSession() {
		a.addDocument(editor.New())
	}
	return a, nil
}
func (a *App) workspace() workspace.Backend {
	if a.ws == nil {
		a.ws = workspace.NewLocalBackend()
	}
	return a.ws
}

func (a *App) isRemote() bool {
	return a.workspace().Target().IsRemote
}

func (a *App) effectiveShell() string {
	ws := a.workspace()
	if t := ws.Target(); t.IsRemote {
		if hc, ok := a.cfg.SSH.Hosts[t.Host]; ok && strings.TrimSpace(hc.Shell) != "" {
			return hc.Shell
		}
		if t.Shell != "" {
			return t.Shell
		}
		return "/bin/sh"
	}
	return a.cfg.Shell
}

func (a *App) view() *editor.View { return a.views[a.active] }
func (a *App) post(f func()) {
	select {
	case a.updates <- func() { f(); a.invalidate() }:
	case <-a.ctx.Done():
	}
}
func (a *App) notify(s string) {
	a.message = s
	a.messageUntil = time.Now().Add(8 * time.Second)
	a.invalidate()
}
func (a *App) showError(err error) {
	if err != nil {
		a.notify(err.Error())
	}
}
func (a *App) Run() error {
	defer a.Close()
	a.reloadMouseCaptureFromDisk(false)
	a.applyMouseCapture()
	a.screen.EnablePaste()
	a.screen.EnableFocus()
	a.updateWindowTitle()
	a.setCursorStyle(tcell.CursorStyleSteadyBar)
	a.scanTree()
	a.refreshPlugins()
	a.refreshGit()
	for _, d := range a.docs {
		a.startLanguage(d)
		a.scheduleHighlight(d)
	}
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	a.nextDisk = time.Now().Add(2 * time.Second)
	a.nextPluginScan = time.Now().Add(30 * time.Second)
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(sigs)
	if !a.isDetached() {
		a.draw()
		a.repaint = false
		a.lastDraw = time.Now()
	}
	a.startPendingRemoteConnect()
	var attachCh <-chan AttachEvent
	var reloadConfigCh <-chan struct{}
	var shutdownCh <-chan struct{}
	if a.daemon != nil {
		attachCh = a.daemon.AttachCh
		reloadConfigCh = a.daemon.ReloadConfigCh
		shutdownCh = a.daemon.ShutdownCh
	}
	pasteOverflow := false
	for !a.quit {
		now := time.Now()
		a.runScheduled(now)
		a.paintIfDue(now)
		a.detachIfClientDisconnected()
		timer.Reset(time.Until(a.nextWake(time.Now())))
		screenEvents := a.screen.EventQ()
		var clientDisc <-chan struct{}
		if a.attached && a.clientHandle != nil {
			clientDisc = a.clientHandle.Disconnected()
		}
		select {
		case <-a.ctx.Done():
			return nil
		case ev := <-attachCh:
			a.attachClient(ev)
		case <-reloadConfigCh:
			a.syncMouseCaptureFromDisk(true, true)
		case <-shutdownCh:
			a.shutdownFromDaemon("SunBook daemon stopped")
		case <-clientDisc:
			a.detachClient("disconnect", "", 0, true)
		case <-sigs:
			if a.daemon != nil {
				a.shutdownFromDaemon("SunBook daemon stopped")
			} else {
				a.confirmExit()
			}
		case <-a.plugins.Changes:
			a.updatePluginCommands()
		case f := <-a.updates:
			f()
		case <-a.termWake:
			a.drainPendingTerminals()
		case <-timer.C:
		case ev, ok := <-screenEvents:
			if !ok {
				if a.daemon != nil {
					a.detachClient("disconnect", "", 0, true)
					continue
				}
				return nil
			}
			switch e := ev.(type) {
			case *tcell.EventError:
				if a.daemon != nil {
					a.detachClient("disconnect", "", 0, true)
					continue
				}
				return nil
			case *tcell.EventResize:
				a.invalidate()
				a.tabDrag = nil
				a.scrollDrag = nil
				a.screen.Sync()
				if a.previewingTerminalTheme() {
					a.requestTerminalColors()
				}
			case *terminal.EventInputOverflow:
				if a.inPaste {
					pasteOverflow = true
				} else {
					a.notify("Terminal input exceeded capacity. Some keys were dropped.")
				}
			case *tcell.EventPaste:
				if e.Start() {
					pasteOverflow = false
					a.inPaste = true
					a.pasteBuf.Reset()
				}
				if e.End() {
					a.inPaste = false
					a.paste(a.pasteBuf.String())
					if pasteOverflow {
						a.notify("Paste exceeded input capacity. Check for missing text before saving.")
					}
					a.invalidate()
					a.pasteBuf.Reset()
				}
			case *tcell.EventKey:
				if !e.Pressed() {
					break
				}
				if a.inPaste {
					a.pasteBuf.WriteString(pasteText(e))
				} else {
					a.key(e)
					a.invalidate()
				}
			case *tcell.EventMouse:
				a.mouse(e)
				a.invalidate()
			case *tcell.EventFocus:
				a.windowFocused = e.Focused
				a.cancelCompletion()
				if e.Focused {
					a.syncMouseCaptureFromDisk(false, true)
					a.requestTerminalColors()
					a.checkFiles()
				}
				a.syncTerminalFocus()
			}
		}
		if !a.isDetached() {
			// Keep PTY dimensions in step with layout before the next input event;
			// frame coalescing must not delay shell resize behind subsequent keys.
			a.layout()
			if a.term != nil && a.panel == "Terminal" && a.panelRect.H > 0 {
				_ = a.term.Resize(max(1, a.panelRect.W), max(1, a.panelRect.H))
			}
			a.syncTerminalFocus()
			a.refreshTerminalTheme()
			a.detachIfClientDisconnected()
		}
		a.syncDaemonState(false)
	}
	if a.daemon != nil {
		a.shuttingDown.Store(true)
		if a.daemon.OnShutdownBegin != nil {
			a.daemon.OnShutdownBegin()
		}
		if a.attached {
			a.detachClient("shutdown", "", 0, false)
		}
	}
	return nil
}
func (a *App) Close() {
	a.shuttingDown.Store(true)
	a.cancel()
	if a.plugins != nil {
		a.plugins.Close()
	}
	if a.treeCancel != nil {
		a.treeCancel()
	}
	if a.treeIndexCancel != nil {
		a.treeIndexCancel()
	}
	if a.searchCancel != nil {
		a.searchCancel()
	}
	a.cancelLSPNavigation()
	a.closeTerminals()
	for _, c := range a.clients {
		c.Close()
	}
	for _, st := range a.syntaxDocs {
		st.closed = true
		if st.doc != nil {
			st.doc.Close()
			st.doc = nil
		}
	}
	if a.remote != nil && a.remote.connectCancel != nil {
		a.remote.connectCancel()
	}
	if a.ws != nil {
		_ = a.ws.Close()
	}
}
func (a *App) addDocument(d *editor.Document) {
	a.docs = append(a.docs, d)
	a.activate(d)
	a.scheduleHighlight(d)
}
func (a *App) activate(d *editor.Document) {
	a.cancelCompletion()
	a.clearLSPFloats()
	a.semanticSel = semanticSelectionState{}
	if a.split && a.views[1-a.active] != nil && a.views[1-a.active].Doc == d {
		a.keepDocument(d)
	}
	a.rememberFile(d.Path)
	a.gitViewSeq++
	if a.comparison != nil {
		a.comparison.Active = false
	}
	v := a.viewCache[a.active][d]
	if v == nil {
		v = editor.NewView(d)
		a.viewCache[a.active][d] = v
	}
	a.views[a.active] = v
	a.focus = "editor"
	a.completion = nil
	a.onGitDocumentActivated(d)
}
func (a *App) open(path string) error {
	return a.openFile(path, false)
}
func (a *App) openFile(path string, preview bool) error {
	return a.openResolvedFile(a.resolveOpenDocPath(path), preview)
}

// openNavigate jumps to path without promoting an already-open read-only
// preview tab. Files that are not open yet are opened normally.
func (a *App) openNavigate(path string) error {
	resolved := a.resolveOpenDocPath(path)
	for _, d := range a.docs {
		if d.Path == resolved {
			a.activate(d)
			return nil
		}
	}
	return a.openResolvedFile(resolved, false)
}
func (a *App) openResolvedFile(path string, preview bool) error {
	ws := a.workspace()
	for _, d := range a.docs {
		if d.Path == path {
			wasPreview := a.isPreviewDoc(d)
			if !preview {
				a.keepDocument(d)
			}
			a.activate(d)
			if !preview && wasPreview {
				a.notifyPreviewPromoted(d)
			}
			return nil
		}
	}
	d, e := editor.OpenWith(ws.FileStore(), path)
	if e != nil {
		return e
	}
	// Read successfully before replacing a preview. A failed open must leave
	// the current document and its selection intact.
	old, slot := a.preview, len(a.docs)
	if preview && old != nil {
		if old.Dirty() || a.split && a.views[1-a.active] != nil && a.views[1-a.active].Doc == old {
			a.keepDocument(old)
			old = nil
		} else {
			for i, doc := range a.docs {
				if doc == old {
					slot = i
					break
				}
			}
		}
	}
	a.addDocument(d)
	if preview {
		if old != nil {
			// The new document is already active, so closing the clean preview
			// neither prompts nor creates an intermediate untitled document.
			a.closeDocument(old)
			a.reorderDocument(d, slot)
		}
		a.preview = d
		a.previewSourcePath = path
		a.previewSearch = previewSearchHit{}
	}
	a.startLanguage(d)
	return nil
}
func (a *App) changed(d *editor.Document) {
	a.syncDocumentChange(d, true)
}
func (a *App) reloadedDocument(d *editor.Document) {
	a.syncDocumentChange(d, false)
}
func (a *App) syncDocumentChange(d *editor.Document, promotePreview bool) {
	if p := a.markdownPreview; p != nil && p.StaticBuffer == nil && p.Outcome.doc == d {
		p.Due = time.Now().Add(100 * time.Millisecond)
	}
	a.scheduleMaintenance(d)
	a.hoverFloat = nil
	a.semanticSel = semanticSelectionState{}
	if promotePreview {
		a.keepDocument(d)
	}
	for _, cache := range a.viewCache {
		if v := cache[d]; v != nil {
			if v != a.view() {
				for i, s := range v.Selections {
					v.Selections[i] = text.Selection{Anchor: mapOffset(s.Anchor, d.Buffer.LastEdits), Head: mapOffset(s.Head, d.Buffer.LastEdits)}
				}
			}
			v.Clamp()
		}
	}
	if c := a.opened[d]; c != nil {
		c.SyncBuffer(d.Path, d.Buffer)
	}
	delete(a.diagnostics, lsp.URI(d.Path))
	delete(a.diagnosticCache, d)
	// Keep the previous colours, shifted through this edit, until the new
	// snapshot is tokenized; otherwise every keystroke blanks the file.
	if hl := a.highlight[d]; hl.Version == d.Buffer.Version-1 && len(d.Buffer.LastEdits) > 0 {
		a.highlight[d] = highlights{d.Buffer.Version, shiftSpans(hl.Spans, d.Buffer.LastEdits)}
	}
	if st := a.syntaxDocs[d]; st != nil {
		if st.buffer != d.Buffer || st.path != d.Path {
			st.needsFull = true
			st.pendingEdits = nil
			st.buffer = d.Buffer
			st.path = d.Path
		} else if edits, ok := syntax.InputEdits(d.Buffer); ok {
			st.pendingEdits = append(st.pendingEdits, edits...)
		} else {
			st.needsFull = true
			st.pendingEdits = nil
		}
	}
	a.scheduleHighlight(d)
	a.onGitDocumentChanged(d)
	a.onCompletionBufferChanged(d)
	if !a.inlineCompletionPreserving || (a.inlineCompletion != nil && a.inlineCompletion.Doc != d) {
		a.clearInlineCompletion()
	}
}
func (a *App) apply(edits []text.Edit) bool {
	if a.requireEditorWritable() {
		return false
	}
	edits = append([]text.Edit(nil), edits...)
	sort.SliceStable(edits, func(i, j int) bool { return edits[i].Start < edits[j].Start })
	v := a.view()
	before := append([]text.Selection(nil), v.Selections...)
	after := append([]text.Selection(nil), before...)
	// Map every caret through each edit using offsets in the original document.
	for i, s := range after {
		after[i] = text.Selection{Anchor: mapOffset(s.Anchor, edits), Head: mapOffset(s.Head, edits)}
	}
	if v.Doc.Buffer.Apply(edits, before, after) {
		v.Selections = after
		a.changed(v.Doc)
		return true
	}
	return false
}
func mapOffset(p int, edits []text.Edit) int {
	delta := 0
	for _, e := range edits {
		if p < e.Start {
			continue
		}
		if p <= e.End {
			return e.Start + delta + len(e.Text)
		}
		delta += len(e.Text) - (e.End - e.Start)
	}
	return p + delta
}
func (a *App) splitEditor() {
	if a.pluginPreview() != nil {
		a.closePluginSplit()
		return
	}
	if a.comparison != nil {
		a.comparison.Active = false
	}
	if a.split {
		a.split = false
		a.active = 0
	} else {
		a.keepDocument(a.views[0].Doc)
		a.split = true
		a.active = 1
		a.activate(a.views[0].Doc)
	}
	a.focus = "editor"
}
func (a *App) setCursorStyle(cs tcell.CursorStyle) {
	if a.lastCursorStyle == cs {
		return
	}
	a.lastCursorStyle = cs
	a.screen.SetCursorStyle(cs)
}

func (a *App) toggleTerminal() {
	a.termPrefix = ""
	a.panelVisible = true
	a.panel = "Terminal"
	if a.focus == "terminal" {
		a.panelMaximized = false
		a.termFind = nil
		a.focus = "editor"
	} else {
		a.focus = "terminal"
		a.startTerminal()
	}
	a.syncTerminalFocus()
}
func (a *App) showTerminal() {
	a.panelVisible = true
	a.panel = "Terminal"
	a.focus = "terminal"
	a.startTerminal()
	a.syncTerminalFocus()
}
func (a *App) hidePanel() {
	a.termPrefix = ""
	a.panelVisible = false
	a.panelMaximized = false
	a.termFind = nil
	if a.focus == "terminal" || a.focus == "problems" {
		a.focus = "editor"
	}
	a.syncTerminalFocus()
}
func (a *App) togglePanelMaximize() {
	if !a.panelVisible {
		a.panelVisible = true
	}
	a.panelMaximized = !a.panelMaximized
	if a.panelMaximized && a.panel == "Terminal" {
		a.focus = "terminal"
	}
	a.invalidate()
}
func (a *App) killTerminal() {
	a.removeTerminal(a.terminalActive)
}
func (a *App) startTerminal() {
	if a.term != nil {
		return
	}
	a.newTerminal()
}
func (a *App) save(d *editor.Document, done func()) {
	if a.requireDocumentWritable(d) {
		return
	}
	if d.Path == "" {
		a.saveAs(d, done)
		return
	}
	if e := d.Save(false); e == editor.ErrConflict {
		a.choose("File changed on disk", []item{{Label: "Reload disk version (discard buffer)", Action: func() {
			fresh, err := editor.OpenWith(a.workspace().FileStore(), d.Path)
			if err != nil {
				a.showError(err)
				return
			}
			version := d.Buffer.Version
			*d = *fresh
			d.Buffer.Version = version + 1
			a.changed(d)
		}}, {Label: "Overwrite disk with editor version", Action: func() { a.saveForce(d, done) }}, {Label: "Cancel"}})
		return
	} else if e != nil {
		a.showError(e)
		return
	}
	a.saved(d)
	if done != nil {
		done()
	}
}
func (a *App) saveForce(d *editor.Document, done func()) {
	if a.requireDocumentWritable(d) {
		return
	}
	if e := d.Save(true); e != nil {
		a.showError(e)
		return
	}
	a.saved(d)
	if done != nil {
		done()
	}
}
func (a *App) saved(d *editor.Document) {
	delete(a.newFileDirs, d)
	delete(a.fileStates, d)
	a.keepDocument(d)
	a.rememberFile(d.Path)
	a.notify("Saved " + d.Name())
	a.invalidatePickerPreview(d.Path)
	if c := a.opened[d]; c != nil {
		c.Notify("textDocument/didSave", map[string]any{"textDocument": map[string]string{"uri": lsp.URI(d.Path)}, "text": d.Buffer.String()})
	} else {
		a.startLanguage(d)
	}
	a.scanTree()
	a.onGitDocumentSaved(d)
	a.refreshGit()
	if a.isConfigFilePath(d.Path) {
		a.mouseCaptureSaveFailed = false
		a.mouseCaptureFailedDisk = mouseCaptureFileState{}
		a.syncMouseCaptureFromDisk(true, true)
		a.notifyConfigChanged()
	}
}
func (a *App) saveAs(d *editor.Document, done func()) {
	if a.requireWritable() {
		return
	}
	dir := a.root
	if d.Path == "" && a.newFileDirs[d] != "" {
		dir = a.newFileDirs[d]
	}
	a.compactPrompt("Save As", d.Path, "Filename in "+a.directoryLabel(dir), func(s string) {
		if strings.TrimSpace(s) == "" {
			return
		}
		if !filepath.IsAbs(s) {
			s = filepath.Join(dir, s)
		}
		s = filepath.Clean(s)
		if a.isPreviewDoc(d) && (s == d.Path || a.resolveOpenDocPath(s) == d.Path) {
			a.notify("Choose a new filename, or click the file or tab again to edit")
			return
		}
		for _, other := range a.docs {
			if other != d && other.Path == s {
				a.notify("That file is already open")
				return
			}
		}
		finish := func() {
			if a.requireWritable() {
				return
			}
			old := d.Path
			oldExists := d.Exists
			d.Path = s
			d.Exists = false
			d.SetStore(a.workspace().FileStore())
			if e := d.Save(true); e != nil {
				d.Path = old
				d.Exists = oldExists
				a.showError(e)
				return
			}
			if c := a.opened[d]; c != nil {
				c.CloseDocument(old)
				delete(a.opened, d)
			}
			delete(a.diagnostics, lsp.URI(old))
			delete(a.diagnosticCache, d)
			delete(a.highlightPending, d)
			a.scheduleHighlight(d)
			a.saved(d)
			if done != nil {
				done()
			}
		}
		if st, e := a.workspace().Lstat(a.ctx, s); e == nil {
			if st.IsDir || st.IsSymlink {
				a.notify("Choose a regular file path")
				return
			}
			a.choose("Overwrite "+filepath.Base(s)+"?", []item{{Label: "Overwrite", Action: finish}, {Label: "Cancel"}})
			a.modal.Compact = true
		} else {
			finish()
		}
	})
}
func (a *App) confirmDocument(d *editor.Document, done func()) {
	if !d.Dirty() {
		done()
		return
	}
	if a.readOnly {
		a.choose("Discard unsaved changes to "+d.Name()+"? (Read-Only)", []item{
			{Label: "Discard", Detail: "continue without saving", Action: done},
			{Label: "Trust & Save", Detail: "trust folder, save file, and continue", Action: func() {
				saveErr := a.trustFolder(a.root)
				a.setReadOnly(false)
				a.refreshGit()
				for _, doc := range a.docs {
					a.startLanguage(doc)
				}
				if saveErr != nil {
					a.notify("Trusted for this session (could not save config: " + saveErr.Error() + ")")
				}
				a.save(d, done)
			}},
			{Label: "Cancel"},
		})
		return
	}
	a.choose("Save changes to "+d.Name()+"?", []item{{Label: "Save", Action: func() { a.save(d, done) }}, {Label: "Discard", Action: done}, {Label: "Cancel"}})
}
func (a *App) closeDocument(d *editor.Document) {
	comparison := a.comparison
	wasComparing := a.comparing()
	a.confirmDocument(d, func() {
		if p := a.markdownPreview; p != nil && p.Outcome.doc == d {
			a.closePluginSplit()
		}
		if a.lastPluginResult != nil && a.lastPluginResult.doc == d {
			a.lastPluginResult.doc = nil
			a.lastPluginResult.buffer = nil
		}
		a.keepDocument(d)
		for i, v := range a.docs {
			if v == d {
				a.docs = append(a.docs[:i], a.docs[i+1:]...)
				break
			}
		}
		if c := a.opened[d]; c != nil {
			c.CloseDocument(d.Path)
			delete(a.opened, d)
		}
		delete(a.diagnostics, lsp.URI(d.Path))
		delete(a.diagnosticCache, d)
		delete(a.highlight, d)
		delete(a.highlightPending, d)
		delete(a.highlightDue, d)
		if st := a.syntaxDocs[d]; st != nil {
			st.closed = true
			if st.doc != nil {
				st.doc.Close()
				st.doc = nil
			}
			delete(a.syntaxDocs, d)
		}
		delete(a.maintenanceDue, d)
		delete(a.newFileDirs, d)
		delete(a.fileStates, d)
		a.onGitDocumentClosed(d)
		for i := range a.viewCache {
			delete(a.viewCache[i], d)
		}
		if len(a.docs) == 0 {
			a.docs = append(a.docs, editor.New())
		}
		old := a.active
		for i, v := range a.views {
			if v != nil && v.Doc == d {
				a.active = i
				a.activate(a.docs[0])
			}
		}
		a.active = old
		if wasComparing && comparison == a.comparison {
			a.comparison.Active = true
		}
	})
}
func (a *App) confirmExit() {
	if a.daemon != nil && a.attached {
		a.promptDaemonExit()
		return
	}
	a.confirmQuitDocuments()
}
func (a *App) confirmQuitDocuments() {
	var next func(int)
	next = func(i int) {
		if i >= len(a.docs) {
			a.shuttingDown.Store(true)
			_ = a.saveSession()
			a.quit = true
			return
		}
		a.confirmDocument(a.docs[i], func() { next(i + 1) })
	}
	next(0)
}
func (a *App) switchWorkspace() {
	a.openFolder()
}
func (a *App) status() string {
	v := a.view()
	r, c := v.Doc.Buffer.Position(v.Head())
	eol := "LF"
	if v.Doc.CRLF {
		eol = "CRLF"
	}
	mode := "UTF-8"
	rl, hasLang := a.resolveLanguage(v.Doc.Path)
	if hasLang {
		if err := a.serverErrors[rl.ServerKey]; err != "" {
			mode += " · LSP unavailable"
		}
	}
	position := positionLabel(r, text.Column(v.Doc.Buffer.Line(r), c, a.cfg.TabSize))
	if summary := selectionStatusSummary(v); summary != "" {
		position += " · " + summary
	}
	language := rl.LanguageID
	if language == "" {
		language = syntax.LanguageID(v.Doc.Path)
	}
	if language == "" {
		language = "Plain text"
	}
	base := fmt.Sprintf("%s   %s · %s   %s", position, mode, eol, language)
	if hint := a.inlineCompletionStatusHint(); hint != "" {
		return hint + "   " + base
	}
	return base
}

func positionLabel(row, col int) string { return fmt.Sprintf("Ln %d, Col %d", row+1, col+1) }
