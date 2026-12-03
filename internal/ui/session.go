package ui

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"

	"sunbook/internal/config"
	"sunbook/internal/editor"
)

const workspaceSessionVersion = 1

type sessionTab struct {
	Path   string `json:"path"`
	Cursor int    `json:"cursor"`
	Top    int    `json:"top,omitempty"`
	Left   int    `json:"left,omitempty"`
}

type workspaceSession struct {
	Version     int          `json:"version"`
	Root        string       `json:"root"`
	Tabs        []sessionTab `json:"tabs"`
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
	ws := a.workspace()
	sessionKey := ws.SessionKey(a.root)
	path := sessionFilePath(a.cfg.FilePath, sessionKey)
	if path == "" {
		return nil
	}
	sess := workspaceSession{
		Version:     workspaceSessionVersion,
		Root:        sessionKey,
		Split:       a.split,
		SplitRatio:  a.splitRatio,
		ActiveGroup: a.active,
	}
	for _, d := range a.docs {
		if d.Path == "" {
			continue
		}
		st, err := ws.Stat(a.ctx, d.Path)
		if err != nil || !st.IsRegular {
			continue
		}
		tab := sessionTab{Path: d.Path}
		if v := a.viewCache[0][d]; v != nil {
			tab.Cursor = v.Head()
			tab.Top = v.Top
			tab.Left = v.Left
		} else if v := a.viewCache[1][d]; v != nil {
			tab.Cursor = v.Head()
			tab.Top = v.Top
			tab.Left = v.Left
		}
		sess.Tabs = append(sess.Tabs, tab)
	}
	if len(sess.Tabs) == 0 {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if a.views[0] != nil && a.views[0].Doc != nil && a.views[0].Doc.Path != "" {
		sess.ActiveTab = a.views[0].Doc.Path
	} else if a.view() != nil && a.view().Doc != nil && a.view().Doc.Path != "" {
		sess.ActiveTab = a.view().Doc.Path
	}
	if a.split && a.views[1] != nil && a.views[1].Doc != nil && a.views[1].Doc.Path != "" {
		sess.RightTab = a.views[1].Doc.Path
		sess.RightCursor = a.views[1].Head()
		sess.RightTop = a.views[1].Top
		sess.RightLeft = a.views[1].Left
	} else {
		sess.Split = false
		sess.ActiveGroup = 0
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
	if sess.Version != workspaceSessionVersion || (sess.Root != sessionKey && filepath.Clean(sess.Root) != filepath.Clean(sessionKey)) || len(sess.Tabs) == 0 {
		return false
	}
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
	a.active = 0
	if doc := opened[sess.ActiveTab]; doc != nil {
		a.activate(doc)
	} else {
		a.activate(a.docs[0])
	}
	if sess.Split {
		if sess.SplitRatio >= 0.2 && sess.SplitRatio <= 0.8 {
			a.splitRatio = sess.SplitRatio
		}
		rightDoc := opened[sess.RightTab]
		if rightDoc == nil {
			rightDoc = a.views[0].Doc
		}
		a.split = true
		a.active = 1
		a.activate(rightDoc)
		if rv := a.views[1]; rv != nil {
			rv.Set(sess.RightCursor, false)
			rv.Top = max(0, min(sess.RightTop, max(0, rv.Doc.Buffer.LineCount()-1)))
			rv.Left = max(0, sess.RightLeft)
		}
		if sess.ActiveGroup == 0 || sess.ActiveGroup == 1 {
			a.active = sess.ActiveGroup
		} else {
			a.active = 0
		}
	}
	a.focus = "editor"
	return true
}
