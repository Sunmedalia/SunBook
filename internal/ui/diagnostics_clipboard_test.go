package ui

import (
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/clipboard"
	"sunbook/internal/config"
	"sunbook/internal/lsp"
	"sunbook/internal/text"
)

type osc52Screen struct {
	tcell.Screen
	mu    sync.Mutex
	calls [][]byte
}

func (s *osc52Screen) HasClipboard() bool { return true }
func (s *osc52Screen) SetClipboard(b []byte) {
	s.mu.Lock()
	s.calls = append(s.calls, append([]byte(nil), b...))
	s.mu.Unlock()
}
func (s *osc52Screen) lastClipboard() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.calls) == 0 {
		return ""
	}
	return string(s.calls[len(s.calls)-1])
}

func TestCurlyColoredDiagnosticsAndSeverityPrecedence(t *testing.T) {
	a, _ := testApp(t)
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "diag.go")
	d.Buffer = text.New("errorLine\nwarnLine\ninfoLine\n")
	uri := lsp.URI(d.Path)
	a.diagnostics[uri] = lsp.Diagnostics{Diagnostics: []lsp.Diagnostic{
		{Range: lsp.Range{Start: lsp.Position{Line: 0, Character: 0}, End: lsp.Position{Line: 0, Character: 5}}, Severity: 2, Message: "warn"},
		{Range: lsp.Range{Start: lsp.Position{Line: 0, Character: 2}, End: lsp.Position{Line: 0, Character: 5}}, Severity: 1, Message: "err"},
		{Range: lsp.Range{Start: lsp.Position{Line: 1, Character: 0}, End: lsp.Position{Line: 1, Character: 4}}, Severity: 2, Message: "warn"},
		{Range: lsp.Range{Start: lsp.Position{Line: 2, Character: 0}, End: lsp.Position{Line: 2, Character: 4}}, Severity: 3, Message: "info"},
	}}
	a.draw()

	r := a.rects[0]
	gutter := a.gutter(a.view())

	// Row 0 gutter: highest severity (Error -> '!')
	ch, st, _ := a.screen.Get(r.X+gutter-1, r.Y)
	if ch != "!" || st.GetForeground() != a.colors.danger {
		t.Fatalf("row 0 gutter = %q color=%v, want '!' %v", ch, st.GetForeground(), a.colors.danger)
	}
	// Row 0 col 0: Warning curly underline; col 2: Error curly underline (overrides Warning)
	_, stWarn, _ := a.screen.Get(r.X+gutter+0, r.Y)
	if stWarn.GetUnderlineStyle() != tcell.UnderlineStyleCurly || stWarn.GetUnderlineColor() != a.colors.warning {
		t.Fatalf("row 0 col 0 underline = %v %v, want curly %v", stWarn.GetUnderlineStyle(), stWarn.GetUnderlineColor(), a.colors.warning)
	}
	_, stErr, _ := a.screen.Get(r.X+gutter+2, r.Y)
	if stErr.GetUnderlineStyle() != tcell.UnderlineStyleCurly || stErr.GetUnderlineColor() != a.colors.danger {
		t.Fatalf("row 0 col 2 underline = %v %v, want curly %v", stErr.GetUnderlineStyle(), stErr.GetUnderlineColor(), a.colors.danger)
	}

	// Row 1 gutter: Warning -> '~'
	ch1, st1, _ := a.screen.Get(r.X+gutter-1, r.Y+1)
	if ch1 != "~" || st1.GetForeground() != a.colors.warning {
		t.Fatalf("row 1 gutter = %q color=%v, want '~' %v", ch1, st1.GetForeground(), a.colors.warning)
	}

	// Row 2 gutter: Info -> '·' and info curly underline
	ch2, st2, _ := a.screen.Get(r.X+gutter-1, r.Y+2)
	if ch2 != "·" || st2.GetForeground() != a.colors.info {
		t.Fatalf("row 2 gutter = %q color=%v, want '·' %v", ch2, st2.GetForeground(), a.colors.info)
	}
	_, stInfo, _ := a.screen.Get(r.X+gutter+0, r.Y+2)
	if stInfo.GetUnderlineStyle() != tcell.UnderlineStyleCurly || stInfo.GetUnderlineColor() != a.colors.info {
		t.Fatalf("row 2 col 0 underline = %v %v, want curly %v", stInfo.GetUnderlineStyle(), stInfo.GetUnderlineColor(), a.colors.info)
	}

	// Terminal Default theme must keep non-RGB ANSI colors for diagnostics too.
	preset, _ := config.FindTheme("terminal-default")
	a.applyTheme(preset.Theme)
	a.draw()
	assertTerminalBackgrounds(t, a)
}

func TestOSC52ClipboardEmitsInSSHSessionAndRespectsLimit(t *testing.T) {
	t.Setenv("SSH_CONNECTION", "10.0.0.1 12345 10.0.0.2 22")
	a, _ := testApp(t)
	wrap := &osc52Screen{Screen: a.screen}
	a.screen = wrap

	insertSource(a, "hello ssh")
	a.view().Selections = []text.Selection{{Anchor: 0, Head: len("hello ssh")}}
	a.copy()
	if got := wrap.lastClipboard(); got != "hello ssh" {
		t.Fatalf("OSC 52 clipboard = %q, want %q", got, "hello ssh")
	}

	// Oversized selection must not call SetClipboard again.
	big := strings.Repeat("x", clipboard.MaxOSC52Bytes+10)
	insertSource(a, big)
	a.view().Selections = []text.Selection{{Anchor: 0, Head: len(big)}}
	a.copy()
	if got := wrap.lastClipboard(); got != "hello ssh" {
		t.Fatalf("oversized copy unexpectedly emitted OSC 52 of len %d", len(got))
	}
}
