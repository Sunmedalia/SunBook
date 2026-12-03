package ui

import (
	"fmt"

	"sunbook/internal/terminal"
)

// Session callbacks retain their tab, so background shells keep receiving output
// and a late exit from a closed shell cannot affect its replacement.
type terminalTab struct {
	id      int
	session *terminal.Session
	offset  int
	exited  bool
	closed  bool
}

func (a *App) newTerminal() {
	a.panelVisible, a.panel, a.focus = true, "Terminal", "terminal"
	a.layout()
	r := a.panelRect
	a.termSeq++
	tab := &terminalTab{id: a.termSeq}
	s, err := a.workspace().StartTerminal(a.ctx, a.effectiveShell(), a.root, max(1, r.W), max(1, r.H), func(data []byte) {
		a.postQuiet(func() {
			if !tab.closed {
				tab.session.Feed(data)
				if a.panelVisible && a.panel == "Terminal" && a.terminalActive == tab {
					a.invalidate()
				}
			}
		})
	}, func(err error) {
		a.post(func() {
			if tab.closed {
				return
			}
			tab.exited = true
			if a.terminalActive == tab {
				a.termExited = true
				if err != nil {
					a.notify("Shell exited: " + err.Error())
				} else {
					a.notify("Shell exited")
				}
			}
		})
	})
	if err != nil {
		tab.closed = true
		a.showError(err)
		a.focus = "editor"
		return
	}
	tab.session = s
	a.terminals = append(a.terminals, tab)
	a.selectTerminal(tab)
}

func (a *App) selectTerminal(tab *terminalTab) {
	if tab == nil || tab.closed {
		return
	}
	a.terminalMenu = nil
	if a.terminalActive != nil {
		a.terminalActive.offset = a.termOffset
	}
	a.terminalActive = tab
	a.term, a.termOffset, a.termExited = tab.session, tab.offset, tab.exited
	a.panelVisible, a.panel, a.focus = true, "Terminal", "terminal"
}

func (a *App) removeTerminal(tab *terminalTab) {
	if tab == nil {
		return
	}
	tab.closed = true
	for i, candidate := range a.terminals {
		if candidate != tab {
			continue
		}
		a.terminals = append(a.terminals[:i], a.terminals[i+1:]...)
		if a.terminalActive == tab {
			a.terminalActive = nil
			a.term, a.termOffset, a.termExited = nil, 0, false
			if len(a.terminals) > 0 {
				a.selectTerminal(a.terminals[min(i, len(a.terminals)-1)])
			} else if a.panel == "Terminal" {
				a.hidePanel()
			}
		}
		break
	}
	tab.session.Close()
	a.notify(fmt.Sprintf("Terminal %d closed", tab.id))
}

func (a *App) closeTerminals() {
	a.terminalMenu = nil
	for _, tab := range a.terminals {
		tab.closed = true
		tab.session.Close()
	}
	a.terminals, a.terminalActive = nil, nil
	a.term, a.termOffset, a.termExited = nil, 0, false
}

func (a *App) chooseTerminal() {
	if a.terminalMenu != nil {
		a.terminalMenu = nil
		return
	}
	if len(a.terminals) == 0 {
		a.newTerminal()
		return
	}
	selected := 0
	for i, tab := range a.terminals {
		if tab == a.terminalActive {
			selected = i
		}
	}
	a.panelVisible, a.panel, a.focus = true, "Terminal", "terminal"
	a.scrollDrag, a.tabDrag, a.completion = nil, nil, nil
	a.completionDue = zeroTime
	a.terminalMenu = &terminalMenu{Selected: selected}
}

func (a *App) nextTerminal(dir int) {
	for i, tab := range a.terminals {
		if tab == a.terminalActive {
			a.selectTerminal(a.terminals[(i+len(a.terminals)+dir)%len(a.terminals)])
			return
		}
	}
	a.showTerminal()
}
