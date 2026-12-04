package ui

import (
	"fmt"
	"path/filepath"
	"strings"

	"sunbook/internal/text"
)

// The session list belongs to its header button, rather than the modal layer.
type terminalMenu struct {
	rect
	List          rect
	Selected, Top int
	CloseX        int // X coordinate of the per-row close ('×') hit cell
}

func (a *App) drawTerminalMenu() {
	m := a.terminalMenu
	if m == nil {
		return
	}
	var anchor rect
	for _, button := range a.buttons {
		if button.Command == "terminal.switch" {
			if button.PaneID == a.activePaneID {
				anchor = button.rect
				break
			}
			if anchor.W == 0 {
				anchor = button.rect
			}
		}
	}
	w, h := a.screen.Size()
	y := anchor.Y + anchor.H
	rows := min(8, len(a.terminals), h-2-y-2)
	if !a.panelVisible || a.panel != "Terminal" || anchor.W == 0 || rows < 1 {
		a.terminalMenu = nil
		return
	}
	width := min(48, w-2)
	x := max(0, min(anchor.X, w-width-1))
	m.rect = rect{x, y, width, rows + 2}
	m.List = rect{x + 1, y + 1, width - 2, rows}
	m.CloseX = x + width - 3
	m.Selected = max(0, min(m.Selected, len(a.terminals)-1))
	m.Top = max(0, min(m.Top, len(a.terminals)-rows))
	if m.Selected < m.Top {
		m.Top = m.Selected
	} else if m.Selected >= m.Top+rows {
		m.Top = m.Selected - rows + 1
	}
	a.screen.HideCursor()
	a.fill(m.rect, a.chrome)
	border := a.chrome.Foreground(a.colors.border)
	a.put(x, y, width, "╭"+strings.Repeat("─", width-2)+"╮", border)
	a.put(x, y+rows+1, width, "╰"+strings.Repeat("─", width-2)+"╯", border)
	// Compact action hint embedded on the bottom border (adds zero extra height).
	footerHint := " n New · s Split · d Kill · F2 Rename "
	if width-4 >= text.Width(footerHint, 4) {
		a.put(x+2, y+rows+1, text.Width(footerHint, 4), footerHint, a.chrome.Foreground(a.colors.muted))
	} else if shortHint := " n New · s Split · d Kill "; width-4 >= text.Width(shortHint, 4) {
		a.put(x+2, y+rows+1, text.Width(shortHint, 4), shortHint, a.chrome.Foreground(a.colors.muted))
	} else if tinyHint := " n New · d Kill "; width-4 >= text.Width(tinyHint, 4) {
		a.put(x+2, y+rows+1, text.Width(tinyHint, 4), tinyHint, a.chrome.Foreground(a.colors.muted))
	}
	if m.Top > 0 {
		a.put(x+width-3, y, 1, "↑", a.accent)
	}
	if m.Top+rows < len(a.terminals) {
		a.put(x+width-3, y+rows+1, 1, "↓", a.accent)
	}
	for row := 0; row < rows; row++ {
		idx := m.Top + row
		tab := a.terminals[idx]
		style := a.chrome
		if idx == m.Selected {
			style = a.selected
		}
		a.fill(rect{x + 1, y + 1 + row, width - 2, 1}, style)
		a.put(x, y+row+1, 1, "│", border)
		a.put(x+width-1, y+row+1, 1, "│", border)

		marker := " "
		markerColor := a.accent.GetForeground()
		if tab == a.terminalActive {
			marker = "✓"
		} else if tab.bell {
			marker = "!"
			markerColor = a.colors.warning
		} else if tab.unreadOutput {
			marker = "•"
			markerColor = a.colors.info
		}
		a.put(x+2, y+row+1, 1, marker, style.Foreground(markerColor))

		// Right-aligned close glyph '×'
		rightLimit := x + width - 2
		if width >= 18 {
			a.put(m.CloseX, y+row+1, 1, "×", style.Foreground(a.colors.muted))
			rightLimit = m.CloseX - 1
		}

		// Optional right-side status / CWD badge
		badge := ""
		badgeColor := a.colors.muted
		if tab.exited {
			if tab.exitCode != 0 {
				badge = fmt.Sprintf("exit %d", tab.exitCode)
				badgeColor = a.colors.danger
			} else {
				badge = "exited"
			}
		} else if tab.selectMode {
			badge = "select"
			badgeColor = a.accent.GetForeground()
		} else if tab.shortcutsDisabled {
			badge = "keys off"
			badgeColor = a.accent.GetForeground()
		} else if tab.cwd != "" && filepath.Clean(tab.cwd) != filepath.Clean(a.root) {
			badge = filepath.Base(tab.cwd)
		}
		if badge != "" {
			bw := min(12, text.Width(badge, 4))
			if rightLimit-bw > x+10 {
				a.put(rightLimit-bw, y+row+1, bw, fitLabel(badge, bw), style.Foreground(badgeColor))
				rightLimit -= bw + 2
			}
		}

		labelWidth := max(1, rightLimit-(x+4))
		label := fmt.Sprintf("%d · %s", tab.id, tab.displayName(a.effectiveShell()))
		a.put(x+4, y+row+1, labelWidth, fitLabel(label, labelWidth), style)
	}
}

func (a *App) terminalMenuKey(name string) bool {
	m := a.terminalMenu
	if len(a.terminals) == 0 {
		a.terminalMenu = nil
		return false
	}
	switch name {
	case "escape":
		a.terminalMenu = nil
	case "enter":
		a.selectTerminal(a.terminals[max(0, min(m.Selected, len(a.terminals)-1))])
	case "up", "shift+tab":
		m.Selected = max(0, m.Selected-1)
	case "down", "tab":
		m.Selected = min(len(a.terminals)-1, m.Selected+1)
	case "home":
		m.Selected = 0
	case "end":
		m.Selected = len(a.terminals) - 1
	case "pageup":
		m.Selected = max(0, m.Selected-max(1, m.List.H))
	case "pagedown":
		m.Selected = min(len(a.terminals)-1, m.Selected+max(1, m.List.H))
	case "n", "+":
		a.terminalMenu = nil
		a.newTerminal()
	case "s":
		idx := max(0, min(m.Selected, len(a.terminals)-1))
		target := a.terminals[idx]
		a.terminalMenu = nil
		srcPane := a.paneForTerminalTab(target)
		activeP := a.activePanelPane()
		if srcPane != nil && len(srcPane.Terms) > 1 {
			a.splitTerminalPaneWithExisting(target, srcPane, activeP, splitHorizontal, false, false)
		} else {
			a.splitTerminalPane(splitHorizontal)
		}
	case "r", "f2":
		idx := max(0, min(m.Selected, len(a.terminals)-1))
		a.renameTerminal(a.terminals[idx])
	case "d", "delete", "backspace":
		idx := max(0, min(m.Selected, len(a.terminals)-1))
		target := a.terminals[idx]
		a.removeTerminal(target)
		if len(a.terminals) == 0 {
			a.terminalMenu = nil
		} else {
			m.Selected = max(0, min(idx, len(a.terminals)-1))
			a.terminalMenu = m
		}
	default:
		if name == "f1" || name == "f4" || name == "f6" || a.bindings[name] == "view.panel" || a.bindings[name] == "view.hidePanel" {
			a.terminalMenu = nil
			return false
		}
	}
	return true
}

func (a *App) terminalMenuMouse(x, y int, fresh bool, wheel int) {
	m := a.terminalMenu
	if wheel != 0 {
		m.Selected = max(0, min(len(a.terminals)-1, m.Selected+wheel))
		return
	}
	if m.List.contains(x, y) {
		idx := m.Top + y - m.List.Y
		if idx >= 0 && idx < len(a.terminals) {
			m.Selected = idx
			if fresh {
				if m.W >= 18 && x >= m.CloseX-1 && x <= m.CloseX+1 {
					target := a.terminals[idx]
					a.removeTerminal(target)
					if len(a.terminals) == 0 {
						a.terminalMenu = nil
					} else {
						m.Selected = max(0, min(idx, len(a.terminals)-1))
						a.terminalMenu = m
					}
					return
				}
				a.selectTerminal(a.terminals[idx])
			}
		}
		return
	}
	if fresh && !m.contains(x, y) {
		a.terminalMenu = nil
	}
}
