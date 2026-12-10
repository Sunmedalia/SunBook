// Package ui owns application state on one event loop. Workers only post closures
// back to that loop; they never mutate documents, views or modal dialogs directly.
package ui

import (
	"context"
	"fmt"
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
	"sunbook/internal/agent/llm"
	"sunbook/internal/clipboard"
	"sunbook/internal/config"
	"sunbook/internal/editor"
	"sunbook/internal/lsp"
	"sunbook/internal/review"
	"sunbook/internal/syntax"
	"sunbook/internal/terminal"
	"sunbook/internal/text"
	"sunbook/internal/toolpath"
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
	PaneID        int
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
	Kind                         modalKind
	Content                      ModalContent
	Subtitle, Placeholder, Empty string
	Accept                       func(bool)
	Complete                     func()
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
	Start   int
	End     int
	Ranges  []syntax.ByteRange
}
type docSyntaxState struct {
	doc                     *syntax.Document
	docVersion              int
	docBuffer               *text.Buffer
	path                    string
	buffer                  *text.Buffer
	pendingEdits            []gotreesitter.InputEdit
	needsFull               bool
	rangePending            bool
	folds                   []syntax.FoldRange
	symbols                 []syntax.CompletionSymbol
	lastSymbols             []syntax.SymbolCrumb
	lastStickyScopes        []syntax.StickyScope
	stickySpanCacheVersion  int
	stickySpanCacheThemeSeq int
	stickySpanCache         map[int][]tokenSpan
	closed                  bool
	parseCount              int
	queryCount              int
	lastQueryVersion        int
	lastQueryBuffer         *text.Buffer
	lastQueryPath           string
	lastQueryThemeSeq       int
	lastQueryRanges         []syntax.ByteRange
}
type App struct {
	screen                tcell.Screen
	cfg                   config.Config
	ws                    workspace.Backend
	workspaceGen          uint64
	localTools            *toolpath.Resolver
	toolProbeDisabled     bool
	remote                *remoteUIState
	acp                   *acpState
	adeMux                *adeMuxState
	ade                   *adeState
	nativeProviderFactory func(id string, cfg config.LLMProviderConfig, apiKey, proxyURL string) (llm.Provider, error)
	nativeModelsFetcher   func(ctx context.Context, providerID string, cfg config.LLMProviderConfig, apiKey, proxyURL string) ([]llm.RemoteModel, error)
	fetchedNativeModels   map[string][]llm.RemoteModel
	fetchModelsSeq        uint64
	agentReview           *agentReviewState
	selfWritesMu          sync.Mutex
	selfWrites            *review.SelfWriteTracker
	localRoot             string
	root                  string
	readOnly              bool
	sessionTrusted        []string
	pluginState
	updater                                    updaterState
	ctx                                        context.Context
	cancel                                     context.CancelFunc
	updates                                    chan func()
	repaint                                    bool
	lastDraw, nextDisk                         time.Time
	maintenanceDue                             map[*editor.Document]time.Time
	maintenanceRunning                         map[*text.Buffer]bool
	docs                                       []*editor.Document
	preview                                    *editor.Document
	previewSourcePath                          string
	previewSearch                              previewSearchHit
	views                                      [2]*editor.View
	viewCache                                  [2]map[*editor.Document]*editor.View
	active                                     int
	split                                      bool
	splitRatio                                 float64
	paneRoot                                   *paneNode
	activePaneID, activeEditorID               int
	maximizedPaneID, nextPaneID                int
	workArea                                   rect
	dividers                                   []paneDivider
	paneTabHits                                []paneTabHit
	paneActions                                []paneActionHit
	hoverPaneAction                            string
	dragDivider, hoverDivider                  *paneNode
	dividerClickTime                           time.Time
	dividerClickNode                           *paneNode
	collapsedPaneCount                         int
	lastMirroredActive                         int
	lastMirroredSplitRatio                     float64
	lastMirroredPanelVis, lastMirroredPanelMax bool
	lastMirroredPanel, lastMirroredPanelDock   string
	zen, zenSavedSidebar, zenSavedPanel        bool
	sidebar                                    bool
	sidebarView                                string
	activityRect                               rect
	sideHits                                   []sideHit
	sidebarWidth, panelHeight                  int
	panelWidth                                 int
	panelDock                                  string
	editorArea, panelDivider                   rect
	tabDrag                                    *tabDragState
	focus, panel                               string
	panelVisible                               bool
	explorerState
	modal            *modal
	settingsTab      *settingsTabState
	pickerCache      *pickerPreviewCache
	overlays         overlayCompositor
	commands         []command
	bindings         map[string]string
	message          string
	prefix           string
	messageUntil     time.Time
	quit             bool
	clipboard        clipboard.Clipboard
	clipboardWriteFn func(string) bool
	clipboardJobs    []func()
	lspState
	highlight          map[*editor.Document]highlights
	highlightPending   map[*editor.Document]int
	highlightDue       map[*editor.Document]time.Time
	highlightRunning   map[*editor.Document]bool
	highlightViews     map[*editor.View]renderedHighlightView
	highlightDrawFrame uint64
	syntaxDocs         map[*editor.Document]*docSyntaxState
	gitState
	terminalState
	panelMaximized                   bool
	panelHeaderRect, panelScrollRect rect
	windowFocused                    bool
	lastCursorStyle                  tcell.CursorStyle
	themeSyntax                      string
	terminalColors                   terminal.DefaultColors
	iconCaps                         terminal.IconCapabilities
	themeColorCache                  map[tcell.Color]tcell.Color
	fileCheck                        bool
	fileCheckForce                   bool
	fileStates                       map[*editor.Document]filePollState
	search                           searchState
	findReplace                      string
	findCase, findWord, findRegex    bool
	editorFind                       *editorFindState
	findZeroWidth                    findZeroWidthState
	findRegexCache                   *findRegexMatchCache
	recentFiles                      []string
	rects                            [2]rect
	editorRows                       [2][]editor.DisplayRow
	sideRect, panelRect              rect
	tabs                             []struct {
		rect
		Doc *editor.Document
	}
	modalRect                             rect
	hitboxes                              HitboxRegistry
	buttons                               []button
	hoverCommand, hoverHint               string
	pressedCommand                        string
	pressedUntil                          time.Time
	drag                                  string
	dragGroup                             int
	dragPaneID                            int
	lastButtons                           tcell.ButtonMask
	clickTime                             time.Time
	clickX, clickY, clickCount            int
	mouseClicks                           uint64
	themeSeq                              int
	scrollbars                            []contentScrollbar
	scrollDrag                            *scrollbarDrag
	daemon                                *DaemonHost
	daemonListFn                          func() ([]DaemonInfo, error)
	daemonKillFn                          func(id string, force bool) error
	daemonStopIdleFn                      func(id string) error
	detachedScreen                        *detachedScreen
	attached                              bool
	hasEverAttached                       bool
	shuttingDown                          atomic.Bool
	clientHandle                          DaemonClientHandle
	clientMultiplexer                     clipboard.Multiplexer
	clientGen                             uint64
	lastDaemonSnap                        DaemonSnapshot
	configChangeNotifier                  func(context.Context)
	mouseCaptureSync                      mouseCaptureFileState
	mouseCaptureSaveFailed                bool
	mouseCaptureFailedDisk                mouseCaptureFileState
	copyMode                              bool
	copyHoverBox                          copyBoxRef
	copyOwner                             copyOwner
	copySel                               surfaceSelection
	copySurfaceDrag                       surfaceDragState
	copyEditorDrag                        copyEditorDragState
	copySheet                             *copySheetState
	copySheetAutoSeq                      uint64
	copySheetNeedSync                     bool
	configSync                            mouseCaptureFileState
	pluginSettingsSync                    mouseCaptureFileState
	configReloadFailedDisk                mouseCaptureFileState
	watcher                               workspace.Watcher
	watcherBackend                        workspace.Backend
	watcherDegraded                       bool
	remoteGitWatchDirs                    []string
	watchGitDue                           time.Time
	watchTreeDue                          time.Time
	editorConfigCache                     map[string]editorConfigCacheEntry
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

// SetDaemonController installs optional callbacks for inspecting and safely
// stopping idle background daemons from standalone sessions (for example after
// an online update).
func (a *App) SetDaemonController(listFn func() ([]DaemonInfo, error), killFn func(id string, force bool) error, stopIdleFn func(id string) error) {
	a.daemonListFn = listFn
	a.daemonKillFn = killFn
	a.daemonStopIdleFn = stopIdleFn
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
	localTools := toolpath.NewResolver(cfg.ToolResolverConfig("", false))
	a := &App{
		screen:           screen,
		cfg:              cfg,
		ws:               workspace.NewLocalBackendWithResolver(localTools),
		localTools:       localTools,
		localRoot:        root,
		root:             root,
		ctx:              ctx,
		cancel:           cancel,
		updates:          make(chan func(), 256),
		sidebar:          true,
		sidebarWidth:     26,
		panelHeight:      12,
		panelWidth:       40,
		focus:            "editor",
		panel:            "Terminal",
		splitRatio:       .5,
		windowFocused:    true,
		explorerState:    newExplorerState(root),
		lspState:         newLSPState(),
		terminalState:    newTerminalState(),
		highlight:        map[*editor.Document]highlights{},
		highlightPending: map[*editor.Document]int{},
	}
	a.configureWorkspaceTools()
	if !a.isFolderTrusted(root) {
		a.sessionTrusted = []string{a.canonicalFolderPath(root)}
	}
	for i := range a.viewCache {
		a.viewCache[i] = map[*editor.Document]*editor.View{}
	}
	a.initPaneTree()
	a.highlightDue = map[*editor.Document]time.Time{}
	a.sidebarView = "Explorer"
	a.highlightRunning = map[*editor.Document]bool{}
	a.syntaxDocs = map[*editor.Document]*docSyntaxState{}
	a.pluginState = newPluginState(toolpath.WithResolver(ctx, a.localToolResolver()), a.pluginDirectory())
	a.overlays = newOverlayCompositor()
	a.iconCaps = terminal.DetectCurrentIconCapabilities()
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
	if len(cfg.LoadWarnings) > 0 {
		a.notify("Config warning: " + strings.Join(cfg.LoadWarnings, "; "))
	}
	return a, nil
}
func (a *App) workspace() workspace.Backend {
	if a.ws == nil {
		a.ws = workspace.NewLocalBackendWithResolver(a.localToolResolver())
		a.ws.ConfigureTools(a.cfg.ToolResolverConfig("", a.toolProbeDisabled), a.cfg.ToolsDir())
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

func (a *App) reconcileLegacyActive() {
	if a.paneRoot == nil {
		return
	}
	eds := a.editorPanes()
	if a.active != a.lastMirroredActive && a.active >= 0 && a.active < len(eds) {
		a.activeEditorID = eds[a.active].ID
		if a.focus == "editor" {
			a.activePaneID = a.activeEditorID
		}
		a.lastMirroredActive = a.active
	}
}
func (a *App) view() *editor.View {
	if a.paneRoot != nil {
		a.reconcileLegacyActive()
		if ed := a.activeEditorPane(); ed != nil {
			if v := ed.activeView(); v != nil {
				return v
			}
		}
	}
	return a.views[a.active]
}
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
	if !a.toolProbeDisabled {
		a.localToolResolver().StartBackgroundProbe()
	}
	a.initWorkspaceWatcher()
	defer a.closeWorkspaceWatcher()
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	if a.watcherActiveHealthy() {
		a.nextDisk = time.Now().Add(watcherDiskPollInterval)
	} else {
		a.nextDisk = time.Now().Add(2 * time.Second)
	}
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
		watchCh := a.watcherEvents()
		select {
		case <-a.ctx.Done():
			return nil
		case ev := <-attachCh:
			a.attachClient(ev)
		case <-reloadConfigCh:
			a.reloadConfigFromDisk(true, true)
		case <-shutdownCh:
			a.shutdownFromDaemon("SunBook daemon stopped")
		case <-clientDisc:
			a.detachClient("disconnect", "", 0, true)
		case batch, ok := <-watchCh:
			if !ok {
				if a.watcher != nil && a.watcher.Events() == watchCh {
					a.watcher = nil
					a.watcherBackend = nil
					a.watcherDegraded = false
					a.remoteGitWatchDirs = nil
					a.tightenFallbackPollDeadline()
				}
			} else {
				a.handleWatchBatch(batch)
			}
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
				a.releaseTerminalMouseDrag()
				a.clearTerminalSelectDrag()
				a.dragDivider = nil
				a.hoverDivider = nil
				if a.copySheet != nil {
					// tcell's internal resize handler may have just flushed its
					// cell buffer (breaking soft-wrap isWrapped flags), so mark
					// the sheet dirty to re-emit a clean DECAWM frame on draw().
					a.copySheet.Dirty = true
					a.copySheet.NeedsClear = true
					a.copySheetNeedSync = true
				} else {
					a.screen.Sync()
				}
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
				if v := a.view(); v != nil && v.Doc != nil && v.Doc.Buffer != nil {
					v.Doc.Buffer.BreakUndoGroup()
				}
				if e.Focused {
					a.reloadConfigFromDisk(false, true)
					if !a.isRemote() {
						a.invalidateEditorConfigCache()
						if a.refreshAllDocSettings() {
							a.invalidate()
						}
					}
					a.requestTerminalColors()
					a.checkFiles()
					a.refreshGit()
				}
				a.syncTerminalFocus()
			}
		}
		if !a.isDetached() {
			// Keep PTY dimensions in step with layout before the next input event;
			// frame coalescing must not delay shell resize behind subsequent keys.
			a.layout()
			a.resizeAllVisibleTerminals()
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
	a.closeWorkspaceWatcher()
	a.cancel()
	a.closePlugins()
	a.explorerState.closeExplorer()
	a.search.close()
	if a.editorFind != nil {
		a.cancelEditorFindAsync(a.editorFind)
	}
	a.updater.close()
	a.closeLSP()
	a.stopAllADELanesSync(false)
	a.closeTerminals()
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
	a.applyDocSettings(d)
	a.ensureDocInMasterList(d)
	a.activate(d)
	a.scheduleHighlight(d)
}
func (a *App) activate(d *editor.Document) {
	a.reconcileLegacyActive()
	a.activateDocInPane(a.ensurePaneTree(), d)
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
		if d.Path == resolved || sameCanonicalPath(d.Path, resolved) {
			a.activate(d)
			if a.inADEMode() {
				a.adeEnsureStage(adeStageCode)
			}
			return nil
		}
	}
	return a.openResolvedFile(resolved, false)
}
func (a *App) openResolvedFile(path string, preview bool) error {
	a.reconcileLegacyActive()
	targetPane := a.ensurePaneTree()
	ws := a.workspace()
	for _, d := range a.docs {
		if d.Path == path || sameCanonicalPath(d.Path, path) {
			wasPreview := a.isPreviewDoc(d)
			if !preview {
				a.keepDocument(d)
			}
			a.activateDocInPane(targetPane, d)
			if !preview && wasPreview {
				a.notifyPreviewPromoted(d)
			}
			if a.inADEMode() {
				a.adeEnsureStage(adeStageCode)
			}
			return nil
		}
	}
	var (
		d *editor.Document
		e error
	)
	if cached := a.cachedReviewDocForPath(path); cached != nil {
		d = cached
	} else {
		d, e = editor.OpenWith(ws.FileStore(), path)
		if e != nil {
			return e
		}
	}
	// Read successfully before replacing a preview. A failed open must leave
	// the current document and its selection intact.
	old, slot := a.preview, len(targetPane.Tabs)
	if preview && old != nil {
		if old.Dirty() || a.docVisibleInOtherEditorPane(old, targetPane.ID) {
			a.keepDocument(old)
			old = nil
		} else {
			foundSlot := false
			for i, doc := range targetPane.Tabs {
				if doc == old {
					slot = i
					foundSlot = true
					break
				}
			}
			if !foundSlot {
				// Preview lives in a different pane; keep it unless unused.
				if a.docOpenPaneCount(old) > 0 {
					old = nil
				}
			}
		}
	}
	a.ensureDocInMasterList(d)
	a.activateDocInPane(targetPane, d)
	a.scheduleHighlight(d)
	if preview {
		if old != nil {
			// The new document is already active, so closing the clean preview
			// neither prompts nor creates an intermediate untitled document.
			a.closeDocument(old)
			a.reorderTabInPane(targetPane, d, slot)
		}
		a.preview = d
		a.previewSourcePath = path
		a.previewSearch = previewSearchHit{}
	}
	a.startLanguage(d)
	a.applyDocSettings(d)
	a.syncWatchDirs()
	if a.inADEMode() {
		a.adeEnsureStage(adeStageCode)
	}
	return nil
}
func (a *App) changed(d *editor.Document) {
	a.syncDocumentChange(d, true)
}
func (a *App) reloadedDocument(d *editor.Document) {
	a.clearDocDiagnostics(d, "")
	a.clearInlayHints(d)
	a.clearSnippetSessionsForDoc(d)
	a.onDocHighlightBufferChanged(d)
	a.syncDocumentChange(d, false)
}
func (a *App) syncDocumentChange(d *editor.Document, promotePreview bool) {
	if p := a.markdownPreview; p != nil && p.StaticBuffer == nil && p.Outcome.doc == d {
		p.Due = time.Now().Add(100 * time.Millisecond)
		if a.markdownPreviewSyncScrollEnabled() {
			if promotePreview && a.focus == "editor" {
				p.SyncPending = previewSyncCursor
			} else if !promotePreview && p.SyncPending == previewSyncNone {
				p.SyncPending = previewSyncViewport
			}
		}
	}
	a.scheduleMaintenance(d)
	a.hoverFloat = nil
	a.semanticSel = semanticSelectionState{}
	if promotePreview {
		a.keepDocument(d)
	}
	curView := a.view()
	seenViews := map[*editor.View]bool{}
	for _, p := range a.editorPanes() {
		if v := p.ViewCache[d]; v != nil && !seenViews[v] {
			seenViews[v] = true
			if v != curView {
				mapFn := mapOffset
				if a.applyingDeferredCompEdits {
					mapFn = mapOffsetForDeferredEdit
				}
				for i, s := range v.Selections {
					v.Selections[i] = text.Selection{Anchor: mapFn(s.Anchor, d.Buffer.LastEdits), Head: mapFn(s.Head, d.Buffer.LastEdits)}
				}
			}
			v.Clamp()
		}
	}
	a.syncDocLSPBindings(d)
	a.scheduleInlayHints(d, -1, -1, false, true)
	// Keep the previous colours, shifted through this edit, until the new
	// snapshot is tokenized; otherwise every keystroke blanks the file.
	if hl := a.highlight[d]; hl.Version == d.Buffer.Version-1 && len(d.Buffer.LastEdits) > 0 {
		ranges := shiftByteRanges(hl.coveredRanges(), d.Buffer.LastEdits, d.Buffer.Len())
		start, end := byteRangesBounds(ranges)
		a.highlight[d] = highlights{
			Version: d.Buffer.Version,
			Spans:   shiftSpans(hl.Spans, d.Buffer.LastEdits),
			Start:   start,
			End:     end,
			Ranges:  ranges,
		}
	}
	if st := a.syntaxDocs[d]; st != nil {
		if st.buffer != d.Buffer || st.path != d.Path {
			st.needsFull = true
			st.pendingEdits = nil
			st.buffer = d.Buffer
			st.path = d.Path
		} else if edits, ok := syntax.InputEdits(d.Buffer); ok {
			st.pendingEdits = append(st.pendingEdits, edits...)
			st.lastStickyScopes = shiftStickyScopesByEdits(st.lastStickyScopes, d.Buffer)
		} else {
			st.needsFull = true
			st.pendingEdits = nil
			st.lastStickyScopes = nil
		}
	}
	a.scheduleHighlight(d)
	a.onGitDocumentChanged(d)
	a.onEditorFindDocumentChanged(d)
	a.onCompletionBufferChanged(d)
	a.onSnippetBufferChanged(d)
	a.onDocHighlightBufferChanged(d)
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
	if len(a.editorPanes()) > 1 {
		a.closeOtherPanes()
	} else {
		a.splitEditorAxis(splitHorizontal)
	}
	a.focus = a.activeEditorPaneFocus()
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
	if a.inADEMode() {
		if a.focus == "terminal" {
			a.termFind = nil
			a.focus = "acpInput"
			a.syncTerminalFocus()
			a.invalidate()
			return
		}
		a.adeSetStage(adeStageTerminal, true)
		return
	}
	if a.focus == "terminal" {
		a.panelMaximized = false
		if mp := a.findPane(a.maximizedPaneID); mp != nil && mp.isPanel() {
			a.maximizedPaneID = 0
		}
		a.termFind = nil
		if ed := a.activeEditorPane(); ed != nil {
			a.activePaneID = ed.ID
		}
		a.focus = a.activeEditorPaneFocus()
		a.syncLegacyMirrors()
		a.syncTerminalFocus()
		return
	}
	p := a.ensurePanelPane(paneTerminal)
	if p == nil {
		return
	}
	a.setActivePane(p)
	a.startTerminalInPane(p)
	a.syncTerminalFocus()
}
func (a *App) showTerminal() {
	if a.inADEMode() {
		a.adeSetStage(adeStageTerminal, true)
		return
	}
	p := a.ensurePanelPane(paneTerminal)
	if p == nil {
		return
	}
	a.setActivePane(p)
	a.startTerminalInPane(p)
	a.syncTerminalFocus()
}
func (a *App) hidePanel() {
	a.hidePanelPanes()
}
func (a *App) togglePanelMaximize() {
	if !a.panelVisible {
		a.showPanelPanes()
	}
	if !a.panelVisible {
		return
	}
	p := a.activePanelPane()
	if p == nil || p.Hidden {
		return
	}
	a.panelMaximized = !a.panelMaximized
	if a.panelMaximized {
		a.maximizedPaneID = p.ID
		if p.Kind == paneTerminal {
			a.activePaneID = p.ID
			a.focus = "terminal"
		}
	} else if a.maximizedPaneID == p.ID {
		a.maximizedPaneID = 0
	}
	a.syncLegacyMirrors()
	a.invalidate()
}
func (a *App) killTerminal() {
	a.removeTerminal(a.terminalActive)
}
func (a *App) startTerminal() {
	p := a.ensurePanelPane(paneTerminal)
	if p == nil {
		return
	}
	a.startTerminalInPane(p)
}
func (a *App) startTerminalInPane(p *pane) {
	if p == nil {
		return
	}
	p.pruneClosedTerms()
	if p.Kind == paneTerminal && p.ActiveTerm != nil && !p.ActiveTerm.closed && p.ActiveTerm.session != nil {
		a.syncActiveTerminalFromPane(p)
		return
	}
	if a.terminalActive != nil && !a.terminalActive.closed && a.terminalActive.session != nil {
		owner := a.paneForTerminalTab(a.terminalActive)
		if owner == nil || owner == p {
			if !p.hasTerm(a.terminalActive) {
				p.Terms = append(p.Terms, a.terminalActive)
			}
			p.ActiveTerm = a.terminalActive
			a.syncActiveTerminalFromPane(p)
			return
		}
		if a.selectTerminalInPane(owner, a.terminalActive) {
			return
		}
		// Fallback owner is hidden and unhiding it would exceed maxTotalPanes;
		// start a live shell in p (already visible) rather than bypassing the limit.
	}
	a.newTerminalInPane(p, a.root)
}
func (a *App) save(d *editor.Document, done func()) {
	if a.requireDocumentWritable(d) {
		return
	}
	if d.Path == "" {
		a.saveAs(d, done)
		return
	}
	normalized, edits := planEditorConfigSave(d, d.Settings)
	a.recordSelfWrite(d.Path, []byte(normalized))
	if e := d.SaveText(normalized, false); e == editor.ErrConflict {
		a.choose("File changed on disk", []item{{Label: "Reload disk version (discard buffer)", Action: func() {
			fresh, err := editor.OpenWith(a.workspace().FileStore(), d.Path)
			if err != nil {
				a.showError(err)
				return
			}
			version := d.Buffer.Version
			*d = *fresh
			d.Buffer.Version = version + 1
			a.applyDocSettings(d)
			a.reloadedDocument(d)
		}}, {Label: "Overwrite disk with editor version", Action: func() { a.saveForce(d, done) }}, {Label: "Cancel"}})
		return
	} else if e != nil {
		a.showError(e)
		return
	}
	a.commitEditorConfigSaveEdits(d, edits)
	a.saved(d)
	if done != nil {
		done()
	}
}
func (a *App) saveForce(d *editor.Document, done func()) {
	if a.requireDocumentWritable(d) {
		return
	}
	normalized, edits := planEditorConfigSave(d, d.Settings)
	a.recordSelfWrite(d.Path, []byte(normalized))
	if e := d.SaveText(normalized, true); e != nil {
		a.showError(e)
		return
	}
	a.commitEditorConfigSaveEdits(d, edits)
	a.saved(d)
	if done != nil {
		done()
	}
}
func (a *App) saved(d *editor.Document) {
	a.recordSelfWriteDoc(d)
	delete(a.newFileDirs, d)
	delete(a.fileStates, d)
	a.keepDocument(d)
	a.rememberFile(d.Path)
	a.notify("Saved " + d.Name())
	a.invalidatePickerPreview(d.Path)
	if !a.notifyDocLSPSaved(d) {
		a.startLanguage(d)
	}
	a.scanTree()
	a.onGitDocumentSaved(d)
	a.refreshGit()
	a.notifyLSPFileEvent(d.Path, lsp.FileChangeChanged)
	if d.Path != "" {
		a.invalidateDirSymbols(a.pathDir(d.Path))
	}
	if a.pathBase(d.Path) == ".editorconfig" {
		a.invalidateEditorConfigCache()
		a.refreshAllDocSettings()
	}
	if a.isConfigFilePath(d.Path) {
		a.mouseCaptureSaveFailed = false
		a.mouseCaptureFailedDisk = mouseCaptureFileState{}
		a.reloadConfigFromDisk(true, true)
		a.notifyConfigChanged()
	}
	a.syncWatchDirs()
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
		if !a.pathIsAbs(s) {
			s = a.pathJoin(dir, s)
		}
		s = a.pathClean(s)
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
			oldStore := d.Store()
			oldSettings := d.Settings
			oldCRLF := d.CRLF
			oldBOM := d.BOM
			d.Path = s
			d.Exists = false
			d.SetStore(a.workspace().FileStore())
			a.applyDocSettings(d)
			normalized, edits := planEditorConfigSave(d, d.Settings)
			if e := d.SaveText(normalized, true); e != nil {
				d.Path = old
				d.Exists = oldExists
				d.SetStore(oldStore)
				d.Settings = oldSettings
				d.CRLF = oldCRLF
				d.BOM = oldBOM
				a.showError(e)
				return
			}
			if oldSettings.TabSize != d.Settings.TabSize {
				a.renderCache().reset()
			}
			a.closeDocLSPBindings(d, old)
			a.clearDocDiagnostics(d, a.lspURI(old))
			a.clearInlayHints(d)
			delete(a.highlightPending, d)
			a.commitEditorConfigSaveEdits(d, edits)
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
			a.choose("Overwrite "+a.pathBase(s)+"?", []item{{Label: "Overwrite", Action: finish}, {Label: "Cancel"}})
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
	a.closeDocumentInternal(nil, d, false)
}
func (a *App) closeDocumentFromPane(p *pane, d *editor.Document) {
	a.closeDocumentInternal(p, d, true)
}
func (a *App) closeDocumentInternal(originPane *pane, d *editor.Document, collapseEmptyOrigin bool) {
	comparison := a.comparison
	wasComparing := a.comparing()
	a.confirmDocument(d, func() {
		if p := a.markdownPreview; p != nil && p.Outcome.doc == d {
			a.closePluginSplit()
		}
		if p := a.pluginPopover; p != nil && p.Doc == d {
			p.Doc = nil
			p.Generation++
			p.cancelInFlight()
			p.PendingManualRefresh = false
			p.InFlight = false
			p.InFlightID++
			a.stopPluginPopoverRefresh(p)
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
		a.closeDocLSPBindings(d, d.Path)
		a.clearDocDiagnostics(d, a.lspURI(d.Path))
		a.clearInlayHints(d)
		delete(a.highlight, d)
		delete(a.highlightPending, d)
		delete(a.highlightDue, d)
		a.clearHighlightViews(d)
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
		a.onAgentReviewDocumentClosed(d)
		a.onEditorFindDocumentClosed(d)
		a.clearSnippetSessionsForDoc(d)
		a.onDocHighlightDocumentClosed(d)
		for i := range a.viewCache {
			delete(a.viewCache[i], d)
		}
		if len(a.docs) == 0 {
			a.docs = append(a.docs, editor.New())
		}
		oldEditorID := a.activeEditorID
		eds := a.editorPanes()
		for _, p := range eds {
			emptied := a.removeTabFromPaneOnly(p, d)
			if emptied {
				if collapseEmptyOrigin && originPane != nil && p.ID == originPane.ID && len(a.editorPanes()) > 1 {
					a.removePaneNode(p.ID)
					continue
				}
				p.Tabs = []*editor.Document{a.docs[0]}
				p.ActiveDoc = a.docs[0]
				_ = p.activeView()
			} else if p.ActiveDoc == nil && len(p.Tabs) > 0 {
				p.ActiveDoc = p.Tabs[0]
				_ = p.activeView()
			}
		}
		if a.findPane(oldEditorID) != nil {
			a.activeEditorID = oldEditorID
			if a.focus == "editor" {
				a.activePaneID = oldEditorID
			}
		} else if rem := a.editorPanes(); len(rem) > 0 {
			a.activeEditorID = rem[0].ID
			if a.focus == "editor" {
				a.activePaneID = rem[0].ID
			}
		}
		a.syncLegacyMirrors()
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
	rls := a.resolveLanguages(v.Doc.Path)
	language := ""
	if len(rls) > 0 {
		language = rls[0].LanguageID
		if !a.readOnly {
			errored := 0
			indexing := 0
			starting := 0
			for _, rl := range rls {
				if c := a.clients[rl.ServerKey]; c != nil {
					if c.ProgressStatus() != "" {
						indexing++
					}
				} else if a.starting[rl.ServerKey] {
					starting++
				} else if a.serverErrors[rl.ServerKey] != "" {
					errored++
				}
			}
			switch {
			case errored == len(rls):
				mode += " · LSP unavailable"
			case errored > 0:
				mode += fmt.Sprintf(" · LSP partial (%d/%d)", len(rls)-errored, len(rls))
			case indexing > 0:
				mode += " · LSP indexing…"
			case starting > 0:
				mode += " · LSP starting…"
			}
		}
	}
	position := positionLabel(r, text.Column(v.Doc.Buffer.Line(r), c, a.docTabSize(v.Doc)))
	if summary := selectionStatusSummary(v); summary != "" {
		position += " · " + summary
	}
	if language == "" {
		language = syntax.LanguageID(v.Doc.Path)
	}
	if language == "" {
		language = "Plain text"
	}
	meta := fmt.Sprintf("%s · %s", mode, eol)
	if v.Doc.Settings.FromEditorConfig {
		indentLabel := fmt.Sprintf("Spaces: %d", a.docIndentSize(v.Doc))
		if !a.docInsertSpaces(v.Doc) {
			indentLabel = fmt.Sprintf("Tabs: %d", a.docTabSize(v.Doc))
		}
		meta = indentLabel + " · " + meta
	}
	base := fmt.Sprintf("%s   %s   %s", position, meta, language)
	if hint := a.snippetStatusHint(); hint != "" {
		return hint + "   " + base
	}
	if hint := a.inlineCompletionStatusHint(); hint != "" {
		return hint + "   " + base
	}
	return base
}

func positionLabel(row, col int) string { return fmt.Sprintf("Ln %d, Col %d", row+1, col+1) }
