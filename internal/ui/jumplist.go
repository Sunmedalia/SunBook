package ui

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"sunbook/internal/editor"
	"sunbook/internal/lsp"
	"sunbook/internal/text"
)

const (
	maxJumpHistory      = 100
	maxWorkspaceSymbols = 200
	jumpMarkNamespace   = "ui.jumplist"
)

type jumpLocation struct {
	Path   string
	Doc    *editor.Document
	Buffer *text.Buffer
	MarkID uint64
	Line   int
	Col    int
	Offset int
}

type jumpHistory struct {
	entries []jumpLocation
	index   int
}

func sameJumpDoc(a, b jumpLocation) bool {
	return (a.Path != "" && a.Path == b.Path) || (a.Path == "" && b.Path == "" && a.Doc == b.Doc)
}

func sameJumpLocation(a, b jumpLocation) bool {
	return sameJumpDoc(a, b) && a.Line == b.Line && a.Col == b.Col
}

func releaseJumpLocation(loc jumpLocation) {
	if loc.MarkID != 0 && loc.Buffer != nil {
		loc.Buffer.Marks().Delete(loc.MarkID)
	}
}

func (h *jumpHistory) push(loc jumpLocation) {
	if h.index < len(h.entries) {
		for _, dropped := range h.entries[h.index:] {
			releaseJumpLocation(dropped)
		}
		h.entries = h.entries[:h.index]
	}
	if len(h.entries) > 0 && sameJumpLocation(h.entries[len(h.entries)-1], loc) {
		releaseJumpLocation(loc)
		h.index = len(h.entries)
		return
	}
	h.entries = append(h.entries, loc)
	if len(h.entries) > maxJumpHistory {
		excess := len(h.entries) - maxJumpHistory
		for _, dropped := range h.entries[:excess] {
			releaseJumpLocation(dropped)
		}
		h.entries = h.entries[excess:]
	}
	h.index = len(h.entries)
}

func (a *App) currentJumpLocation() (jumpLocation, bool) {
	v := a.view()
	if v == nil || v.Doc == nil || v.Doc.Buffer == nil {
		return jumpLocation{}, false
	}
	head := v.Head()
	line, col := v.Doc.Buffer.Position(head)
	return jumpLocation{
		Path:   v.Doc.Path,
		Doc:    v.Doc,
		Buffer: v.Doc.Buffer,
		Line:   line,
		Col:    col,
		Offset: head,
	}, true
}

func anchorJumpLocation(loc jumpLocation) jumpLocation {
	if loc.Buffer != nil && loc.MarkID == 0 {
		loc.MarkID = loc.Buffer.Marks().Add(text.Mark{
			Namespace:       jumpMarkNamespace,
			Start:           loc.Offset,
			End:             loc.Offset,
			RightGravity:    true,
			EndRightGravity: true,
		})
	}
	return loc
}

// recordJumpFrom pushes origin onto the jump list if the active location moved.
func (a *App) recordJumpFrom(origin jumpLocation, ok bool) {
	if !ok {
		return
	}
	if dest, destOK := a.currentJumpLocation(); destOK && sameJumpLocation(origin, dest) {
		return
	}
	a.jumpList.push(anchorJumpLocation(origin))
}

func (a *App) restoreJumpLocation(loc jumpLocation) bool {
	if loc.Path != "" {
		if err := a.openNavigate(loc.Path); err != nil {
			a.showError(err)
			return false
		}
	} else if loc.Doc != nil {
		found := false
		for _, d := range a.docs {
			if d == loc.Doc {
				found = true
				break
			}
		}
		if !found {
			a.notify("Jump target buffer is no longer open")
			return false
		}
		a.activate(loc.Doc)
	} else {
		return false
	}
	v := a.view()
	if v == nil || v.Doc == nil || v.Doc.Buffer == nil {
		return false
	}
	b := v.Doc.Buffer
	var offset int
	if loc.MarkID != 0 && loc.Buffer == b {
		if m, ok := b.Marks().Get(loc.MarkID); ok {
			offset = b.Snap(m.Start)
			v.Set(offset, false)
			a.reveal()
			return true
		}
	}
	line := max(0, min(loc.Line, b.LineCount()-1))
	col := max(0, min(loc.Col, len(b.Line(line))))
	offset = b.Snap(b.LineStart(line) + col)
	v.Set(offset, false)
	a.reveal()
	return true
}

func (a *App) jumpBack() {
	if a.jumpList.index <= 0 || len(a.jumpList.entries) == 0 {
		a.notify("No previous jump location")
		return
	}
	cur, hasCur := a.currentJumpLocation()
	savedTip := false
	if hasCur {
		if a.jumpList.index == len(a.jumpList.entries) {
			if !sameJumpLocation(a.jumpList.entries[a.jumpList.index-1], cur) {
				a.jumpList.entries = append(a.jumpList.entries, anchorJumpLocation(cur))
				savedTip = true
				if len(a.jumpList.entries) > maxJumpHistory {
					excess := len(a.jumpList.entries) - maxJumpHistory
					for _, dropped := range a.jumpList.entries[:excess] {
						releaseJumpLocation(dropped)
					}
					a.jumpList.entries = a.jumpList.entries[excess:]
					a.jumpList.index = max(0, a.jumpList.index-excess)
				}
			}
		} else if a.jumpList.index >= 0 && a.jumpList.index < len(a.jumpList.entries) && sameJumpDoc(a.jumpList.entries[a.jumpList.index], cur) {
			releaseJumpLocation(a.jumpList.entries[a.jumpList.index])
			a.jumpList.entries[a.jumpList.index] = anchorJumpLocation(cur)
		}
	}
	nextIdx := a.jumpList.index - 1
	if nextIdx < 0 {
		a.notify("No previous jump location")
		return
	}
	if a.restoreJumpLocation(a.jumpList.entries[nextIdx]) {
		a.jumpList.index = nextIdx
		a.scheduleDocHighlight()
		return
	}
	if savedTip && len(a.jumpList.entries) > 0 {
		releaseJumpLocation(a.jumpList.entries[len(a.jumpList.entries)-1])
		a.jumpList.entries = a.jumpList.entries[:len(a.jumpList.entries)-1]
	}
}

func (a *App) jumpForward() {
	if a.jumpList.index+1 >= len(a.jumpList.entries) {
		a.notify("No next jump location")
		return
	}
	if cur, hasCur := a.currentJumpLocation(); hasCur && a.jumpList.index >= 0 && a.jumpList.index < len(a.jumpList.entries) && sameJumpDoc(a.jumpList.entries[a.jumpList.index], cur) {
		releaseJumpLocation(a.jumpList.entries[a.jumpList.index])
		a.jumpList.entries[a.jumpList.index] = anchorJumpLocation(cur)
	}
	nextIdx := a.jumpList.index + 1
	if a.restoreJumpLocation(a.jumpList.entries[nextIdx]) {
		a.jumpList.index = nextIdx
		a.scheduleDocHighlight()
	}
}

func (a *App) workspaceSymbolClients() ([]*lsp.Client, bool) {
	seen := map[*lsp.Client]bool{}
	var out []*lsp.Client
	hasAnyClient := false
	if a.view() != nil {
		for _, b := range a.docLSPBindings(a.view().Doc) {
			if b.Client == nil {
				continue
			}
			hasAnyClient = true
			if !seen[b.Client] && b.Supports("workspaceSymbolProvider") {
				seen[b.Client] = true
				out = append(out, b.Client)
			}
		}
	}
	keys := make([]string, 0, len(a.clients))
	for k := range a.clients {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		c := a.clients[k]
		if c == nil {
			continue
		}
		hasAnyClient = true
		if !seen[c] && c.Supports("workspaceSymbolProvider") {
			seen[c] = true
			out = append(out, c)
		}
	}
	return out, hasAnyClient
}

func (a *App) workspaceSymbols() {
	clients, hasAnyClient := a.workspaceSymbolClients()
	if len(clients) == 0 {
		if hasAnyClient {
			a.notify("Language server does not support workspace/symbol")
		} else {
			a.notify("Language server unavailable. Run sunbook --doctor or Restart Language Servers.")
		}
		return
	}

	var latest []lsp.WorkspaceSymbol
	var m *modal

	applySymbols := func(syms []lsp.WorkspaceSymbol, query string, loading bool) {
		q := strings.TrimSpace(query)
		items := make([]item, 0, min(len(syms), maxWorkspaceSymbols))
		for _, sym := range syms {
			sym := sym
			label := sym.Name
			if sym.Container != "" {
				label = sym.Container + "." + sym.Name
			}
			path := a.lspPath(sym.URI)
			rel := path
			if path != "" {
				if r, err := a.pathRel(a.root, path); err == nil {
					rel = a.pathToSlash(r)
				}
			}
			if q != "" && !fuzzy(label, q) && !fuzzy(sym.Name, q) && !fuzzy(rel, q) {
				continue
			}
			detail := lsp.SymbolKindName(sym.Kind)
			if rel != "" {
				detail = fmt.Sprintf("%s · %s:%d", detail, rel, sym.Range.Start.Line+1)
			}
			var matches []int
			if q != "" {
				matches = fuzzyMatchPositions(label, q)
			}
			items = append(items, item{
				Label:   label,
				Detail:  detail,
				Path:    path,
				Line:    sym.Range.Start.Line + 1,
				Matches: matches,
				Action: func() {
					if path == "" {
						a.notify("Only local file locations are supported")
						return
					}
					origin, hasOrigin := a.currentJumpLocation()
					if err := a.openNavigate(path); err != nil {
						a.showError(err)
						return
					}
					a.view().Set(lsp.Offset(a.view().Doc.Buffer, sym.Range.Start), false)
					a.reveal()
					a.recordJumpFrom(origin, hasOrigin)
				},
			})
			if len(items) >= maxWorkspaceSymbols {
				break
			}
		}
		m.Items = items
		m.Visible = items
		m.Selected = max(0, min(m.Selected, len(m.Visible)-1))
		m.Top = 0
		switch {
		case len(items) > 0:
			m.Subtitle = fmt.Sprintf("%d symbol(s)", len(items))
			if loading {
				m.Subtitle += " · searching…"
			}
		case loading:
			m.Subtitle = "Searching workspace symbols…"
		default:
			m.Subtitle = "No matching symbols"
		}
		a.syncPickerPreview(m)
	}

	fetch := func(query string) {
		if a.wsSymbolCancel != nil {
			a.wsSymbolCancel()
		}
		a.wsSymbolSeq++
		seq := a.wsSymbolSeq
		ctx, cancel := context.WithCancel(a.ctx)
		a.wsSymbolCancel = cancel
		applySymbols(latest, query, true)

		remaining := len(clients)
		var combined []lsp.WorkspaceSymbol
		var firstErr error
		for _, client := range clients {
			client.WorkspaceSymbols(ctx, query, func(syms []lsp.WorkspaceSymbol, err error) {
				a.post(func() {
					if a.modal != m || a.wsSymbolSeq != seq {
						return
					}
					if err != nil && firstErr == nil {
						firstErr = err
					}
					combined = append(combined, syms...)
					remaining--
					if remaining > 0 {
						applySymbols(combined, m.Input, true)
						return
					}
					latest = combined
					applySymbols(latest, m.Input, false)
					if len(latest) == 0 && firstErr != nil && ctx.Err() == nil {
						m.Subtitle = firstErr.Error()
					}
				})
			})
		}
	}

	m = &modal{
		Title:        "Go to Symbol in Workspace",
		Subtitle:     "Searching workspace symbols…",
		InputEnabled: true,
		Filter:       false,
		Placeholder:  "Type symbol name…",
		Content:      newPickerPreview(),
		Hint:         "Type to filter workspace symbols · Enter jumps · Esc closes",
	}
	m.Changed = func(q string) {
		fetch(q)
	}
	a.setModal(m)
}
