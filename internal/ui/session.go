package ui

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"

	"sunbook/internal/config"
	"sunbook/internal/editor"
)

const workspaceSessionVersion = 2

type sessionTab struct {
	Path      string `json:"path"`
	Cursor    int    `json:"cursor"`
	Top       int    `json:"top,omitempty"`
	TopSubRow int    `json:"topSubRow,omitempty"`
	Left      int    `json:"left,omitempty"`
}

type sessionPaneNode struct {
	Axis      string           `json:"axis,omitempty"` // "horizontal" | "vertical"
	Ratio     float64          `json:"ratio,omitempty"`
	First     *sessionPaneNode `json:"first,omitempty"`
	Second    *sessionPaneNode `json:"second,omitempty"`
	ID        int              `json:"id,omitempty"`
	Tabs      []sessionTab     `json:"tabs,omitempty"`
	ActiveTab string           `json:"activeTab,omitempty"`
}

type workspaceSession struct {
	Version      int              `json:"version"`
	Root         string           `json:"root"`
	Layout       *sessionPaneNode `json:"layout,omitempty"`
	ActivePaneID int              `json:"activePaneId,omitempty"`
	PanelDock    string           `json:"panelDock,omitempty"`
	PanelWidth   int              `json:"panelWidth,omitempty"`
	PanelHeight  int              `json:"panelHeight,omitempty"`

	// ADE Mode & multiplexer preferences (v2 backward-compatible extension).
	ADEMode        bool    `json:"adeMode,omitempty"`
	ADEStageTab    string  `json:"adeStageTab,omitempty"`
	ADEStageOpen   *bool   `json:"adeStageOpen,omitempty"`
	ADEAgentRatio  float64 `json:"adeAgentRatio,omitempty"`
	ADEMuxLayout   string  `json:"adeMuxLayout,omitempty"`
	ADESidebar     *bool   `json:"adeSidebar,omitempty"`
	ADESidebarView string  `json:"adeSidebarView,omitempty"`

	// Legacy v1 fields retained for backward-compatible loading.
	Tabs        []sessionTab `json:"tabs,omitempty"`
	ActiveTab   string       `json:"activeTab,omitempty"`
	Split       bool         `json:"split,omitempty"`
	SplitRatio  float64      `json:"splitRatio,omitempty"`
	ActiveGroup int          `json:"activeGroup,omitempty"`
	RightTab    string       `json:"rightTab,omitempty"`
	RightCursor int          `json:"rightCursor,omitempty"`
	RightTop    int          `json:"rightTop,omitempty"`
	RightLeft   int          `json:"rightLeft,omitempty"`
}

func (a *App) sessionEnabled() bool {
	return a.cfg.RestoreSession && a.cfg.FilePath != ""
}

func (a *App) toggleRestoreSession() {
	a.cfg.RestoreSession = !a.cfg.RestoreSession
	state := "off"
	if a.cfg.RestoreSession {
		state = "on"
	}
	if a.cfg.FilePath != "" {
		if err := config.SaveRestoreSession(a.cfg.FilePath, a.cfg.RestoreSession); err != nil {
			a.notify("Session Restore " + state + " (could not save: " + err.Error() + ")")
			return
		}
	}
	a.notify("Session Restore: " + state)
}

func sessionFilePath(configPath, root string) string {
	if configPath == "" || root == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(filepath.Clean(root)))
	name := hex.EncodeToString(sum[:16]) + ".json"
	return filepath.Join(filepath.Dir(configPath), "sessions", name)
}

func (a *App) saveSession() error {
	if !a.sessionEnabled() {
		return nil
	}
	a.reconcileLegacyMutations()
	ws := a.workspace()
	sessionKey := ws.SessionKey(a.root)
	path := sessionFilePath(a.cfg.FilePath, sessionKey)
	if path == "" {
		return nil
	}

	validPaths := map[string]bool{}
	isRegularDoc := func(d *editor.Document) bool {
		if d == nil || d.Path == "" {
			return false
		}
		if ok, cached := validPaths[d.Path]; cached {
			return ok
		}
		st, err := ws.Stat(a.ctx, d.Path)
		ok := err == nil && st.IsRegular
		validPaths[d.Path] = ok
		return ok
	}

	var serialize func(n *paneNode) *sessionPaneNode
	serialize = func(n *paneNode) *sessionPaneNode {
		if n == nil {
			return nil
		}
		if n.isLeaf() {
			p := n.Pane
			if p.Kind != paneEditor {
				return nil
			}
			sn := &sessionPaneNode{ID: p.ID}
			for _, d := range p.Tabs {
				if !isRegularDoc(d) {
					continue
				}
				tab := sessionTab{Path: d.Path}
				if v := p.ViewCache[d]; v != nil {
					tab.Cursor = v.Head()
					tab.Top = v.Top
					tab.TopSubRow = v.TopSubRow
					tab.Left = v.Left
				}
				sn.Tabs = append(sn.Tabs, tab)
			}
			if len(sn.Tabs) == 0 {
				return nil
			}
			if p.ActiveDoc != nil && isRegularDoc(p.ActiveDoc) {
				sn.ActiveTab = p.ActiveDoc.Path
			} else {
				sn.ActiveTab = sn.Tabs[0].Path
			}
			return sn
		}
		first := serialize(n.First)
		second := serialize(n.Second)
		if first == nil {
			return second
		}
		if second == nil {
			return first
		}
		axis := "horizontal"
		if n.Axis == splitVertical {
			axis = "vertical"
		}
		return &sessionPaneNode{
			Axis:   axis,
			Ratio:  clampRatio(n.Ratio),
			First:  first,
			Second: second,
		}
	}

	layoutTree := serialize(a.paneRoot)

	// Build flat master tab list too so any empty-session check and metadata remain consistent.
	var flatTabs []sessionTab
	for _, d := range a.docs {
		if !isRegularDoc(d) {
			continue
		}
		tab := sessionTab{Path: d.Path}
		for _, p := range a.editorPanes() {
			if v := p.ViewCache[d]; v != nil {
				tab.Cursor = v.Head()
				tab.Top = v.Top
				tab.Left = v.Left
				break
			}
		}
		flatTabs = append(flatTabs, tab)
	}
	if len(flatTabs) == 0 || layoutTree == nil {
		if !a.inADEMode() {
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				return err
			}
			return nil
		}
		flatTabs = nil
		layoutTree = nil
	}

	sess := workspaceSession{
		Version:      workspaceSessionVersion,
		Root:         sessionKey,
		Layout:       layoutTree,
		ActivePaneID: a.activeEditorID,
		PanelDock:    a.panelDock,
		PanelWidth:   a.panelWidth,
		PanelHeight:  a.panelHeight,
		Tabs:         flatTabs,
		Split:        a.split,
		SplitRatio:   a.splitRatio,
		ActiveGroup:  a.active,
	}
	if a.ade != nil {
		sess.ADEMode = a.ade.active
		if a.ade.stageTab != "" {
			sess.ADEStageTab = string(a.ade.stageTab)
		}
		stageOpen := a.ade.stageOpen
		sess.ADEStageOpen = &stageOpen
		if a.ade.agentRatio >= adeMinAgentRatio && a.ade.agentRatio <= adeMaxAgentRatio {
			sess.ADEAgentRatio = a.ade.agentRatio
		}
		if a.ade.active {
			sb := a.sidebar
			sess.ADESidebar = &sb
			sess.ADESidebarView = a.sidebarView
		} else if a.ade.hasADEPrefs {
			sb := a.ade.adeSidebar
			sess.ADESidebar = &sb
			sess.ADESidebarView = a.ade.adeSidebarView
		}
	}
	if a.adeMux != nil {
		sess.ADEMuxLayout = formatADEMuxLayout(a.adeMux.layout)
	}
	if a.views[0] != nil && a.views[0].Doc != nil && a.views[0].Doc.Path != "" {
		sess.ActiveTab = a.views[0].Doc.Path
	}
	if a.split && a.views[1] != nil && a.views[1].Doc != nil && a.views[1].Doc.Path != "" {
		sess.RightTab = a.views[1].Doc.Path
		sess.RightCursor = a.views[1].Head()
		sess.RightTop = a.views[1].Top
		sess.RightLeft = a.views[1].Left
	}

	data, err := json.MarshalIndent(sess, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	return writeFileAtomic(path, append(data, '\n'), 0600)
}

func (a *App) restoreSession() bool {
	if !a.sessionEnabled() {
		return false
	}
	ws := a.workspace()
	sessionKey := ws.SessionKey(a.root)
	path := sessionFilePath(a.cfg.FilePath, sessionKey)
	if path == "" {
		return false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var sess workspaceSession
	if err := json.Unmarshal(raw, &sess); err != nil {
		return false
	}
	if sess.Root != sessionKey && filepath.Clean(sess.Root) != filepath.Clean(sessionKey) {
		return false
	}
	if sess.Version == 2 && (sess.Layout != nil || sess.hasADEState()) {
		return a.restoreSessionV2(sess)
	}
	if sess.Version == 1 && len(sess.Tabs) > 0 {
		return a.restoreSessionV1(sess)
	}
	return false
}

func (a *App) restoreSessionV2(sess workspaceSession) bool {
	ws := a.workspace()
	opened := map[string]*editor.Document{}

	openRegular := func(rawPath string) *editor.Document {
		if rawPath == "" {
			return nil
		}
		if d := opened[rawPath]; d != nil {
			return d
		}
		resolved := a.resolveOpenDocPath(rawPath)
		if d := opened[resolved]; d != nil {
			opened[rawPath] = d
			return d
		}
		st, err := ws.Stat(a.ctx, resolved)
		if err != nil || !st.IsRegular {
			return nil
		}
		d, err := editor.OpenWith(ws.FileStore(), resolved)
		if err != nil {
			return nil
		}
		a.docs = append(a.docs, d)
		a.scheduleHighlight(d)
		a.startLanguage(d)
		opened[rawPath] = d
		opened[resolved] = d
		opened[d.Path] = d
		return d
	}

	// Open master list first to preserve global document ordering.
	for _, tab := range sess.Tabs {
		openRegular(tab.Path)
	}

	idMap := map[int]int{}
	var build func(sn *sessionPaneNode) *paneNode
	build = func(sn *sessionPaneNode) *paneNode {
		if sn == nil {
			return nil
		}
		if sn.First != nil || sn.Second != nil {
			first := build(sn.First)
			second := build(sn.Second)
			if first == nil {
				return second
			}
			if second == nil {
				return first
			}
			axis := splitHorizontal
			if sn.Axis == "vertical" {
				axis = splitVertical
			}
			ratio := sn.Ratio
			if ratio < minSplitRatio || ratio > maxSplitRatio {
				ratio = 0.5
			}
			return &paneNode{Axis: axis, Ratio: ratio, First: first, Second: second}
		}
		p := a.newPane(paneEditor)
		for _, tab := range sn.Tabs {
			d := openRegular(tab.Path)
			if d == nil || p.hasDoc(d) {
				continue
			}
			p.Tabs = append(p.Tabs, d)
			v := editor.NewView(d)
			v.Set(tab.Cursor, false)
			v.Top = max(0, min(tab.Top, max(0, d.Buffer.LineCount()-1)))
			v.TopSubRow = max(0, tab.TopSubRow)
			v.Left = max(0, tab.Left)
			p.ViewCache[d] = v
		}
		if len(p.Tabs) == 0 {
			return nil
		}
		if ad := opened[sn.ActiveTab]; ad != nil && p.hasDoc(ad) {
			p.ActiveDoc = ad
		} else {
			p.ActiveDoc = p.Tabs[0]
		}
		if sn.ID != 0 {
			idMap[sn.ID] = p.ID
		}
		return &paneNode{Pane: p}
	}

	root := build(sess.Layout)
	if root == nil || len(a.docs) == 0 {
		if !sess.hasADEState() {
			a.docs = nil
			a.initPaneTree()
			return false
		}
		a.docs = nil
		a.initPaneTree()
		a.addDocument(editor.New())
	} else {
		a.paneRoot = root
		a.maximizedPaneID = 0
		if mapped := idMap[sess.ActivePaneID]; mapped != 0 && a.findPane(mapped) != nil {
			a.activeEditorID = mapped
			a.activePaneID = mapped
		} else if eds := a.editorPanes(); len(eds) > 0 {
			a.activeEditorID = eds[0].ID
			a.activePaneID = eds[0].ID
		}
	}
	if sess.PanelDock == "bottom" || sess.PanelDock == "right" || sess.PanelDock == "left" || sess.PanelDock == "top" {
		a.panelDock = sess.PanelDock
	}
	if sess.PanelWidth >= minRootRightPanelW {
		a.panelWidth = sess.PanelWidth
	}
	if sess.PanelHeight >= 4 {
		a.panelHeight = sess.PanelHeight
	}
	a.focus = "editor"
	a.lastMirroredSplitRatio = a.splitRatio
	a.syncLegacyMirrors()
	if sess.hasADEState() {
		a.restoreADEFromSession(sess)
	}
	return true
}

func (s workspaceSession) hasADEState() bool {
	return s.ADEMode ||
		strings.TrimSpace(s.ADEStageTab) != "" ||
		s.ADEStageOpen != nil ||
		s.ADEAgentRatio > 0 ||
		strings.TrimSpace(s.ADEMuxLayout) != "" ||
		s.ADESidebar != nil ||
		strings.TrimSpace(s.ADESidebarView) != ""
}

func (a *App) restoreADEFromSession(sess workspaceSession) {
	a.applyADEConfigDefaults()
	ade := a.ensureADE()
	if st := strings.TrimSpace(sess.ADEStageTab); st != "" && config.ValidADEStage(st) {
		ade.stageTab = parseADEStageTab(st)
	}
	if sess.ADEStageOpen != nil {
		ade.stageOpen = *sess.ADEStageOpen
	}
	if sess.ADEAgentRatio > 0 && !math.IsNaN(sess.ADEAgentRatio) && !math.IsInf(sess.ADEAgentRatio, 0) {
		ade.agentRatio = clampADEAgentRatio(sess.ADEAgentRatio)
	}
	if sess.ADESidebar != nil || strings.TrimSpace(sess.ADESidebarView) != "" {
		ade.hasADEPrefs = true
		if sess.ADESidebar != nil {
			ade.adeSidebar = *sess.ADESidebar
		}
		if view := strings.TrimSpace(sess.ADESidebarView); view != "" {
			ade.adeSidebarView = view
		}
	}
	if lay := strings.TrimSpace(sess.ADEMuxLayout); lay != "" && config.ValidADEMuxLayout(lay) {
		m := a.ensureADEMux()
		m.layout = parseADEMuxLayout(lay)
	}
	if sess.ADEMode && !a.readOnly && a.cfg.EffectiveWorkspaceMode() == config.WorkspaceModeLast {
		a.enterADEMode()
		if sess.ADEStageOpen != nil && a.ade != nil {
			a.ade.stageOpen = *sess.ADEStageOpen
		}
	}
}

func (a *App) restoreSessionV1(sess workspaceSession) bool {
	ws := a.workspace()
	opened := map[string]*editor.Document{}
	for _, tab := range sess.Tabs {
		if tab.Path == "" || opened[tab.Path] != nil {
			continue
		}
		st, err := ws.Stat(a.ctx, tab.Path)
		if err != nil || !st.IsRegular {
			continue
		}
		if err := a.open(tab.Path); err != nil {
			continue
		}
		v := a.view()
		v.Set(tab.Cursor, false)
		v.Top = max(0, min(tab.Top, max(0, v.Doc.Buffer.LineCount()-1)))
		v.Left = max(0, tab.Left)
		opened[tab.Path] = v.Doc
		opened[v.Doc.Path] = v.Doc
	}
	if len(a.docs) == 0 {
		return false
	}
	eds := a.editorPanes()
	if len(eds) == 0 {
		return false
	}
	leftPane := eds[0]
	if doc := opened[sess.ActiveTab]; doc != nil {
		a.activateDocInPane(leftPane, doc)
	} else {
		a.activateDocInPane(leftPane, a.docs[0])
	}
	if sess.Split {
		rightDoc := opened[sess.RightTab]
		if rightDoc == nil {
			rightDoc = leftPane.ActiveDoc
		}
		rightPane := a.splitEditorAxis(splitHorizontal)
		if rightPane != nil {
			if sess.SplitRatio >= minSplitRatio && sess.SplitRatio <= maxSplitRatio {
				if n := a.primaryEditorSplitNode(); n != nil {
					n.Ratio = sess.SplitRatio
				}
			}
			a.activateDocInPane(rightPane, rightDoc)
			if rv := rightPane.activeView(); rv != nil {
				rv.Set(sess.RightCursor, false)
				rv.Top = max(0, min(sess.RightTop, max(0, rv.Doc.Buffer.LineCount()-1)))
				rv.Left = max(0, sess.RightLeft)
			}
			if sess.ActiveGroup == 1 {
				a.setActivePane(rightPane)
			} else {
				a.setActivePane(leftPane)
			}
		}
	}
	a.focus = "editor"
	a.lastMirroredSplitRatio = a.splitRatio
	a.syncLegacyMirrors()
	return true
}
