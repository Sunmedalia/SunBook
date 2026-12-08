package ui

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/gdamore/tcell/v3/tty"
	"sunbook/internal/clipboard"
	"sunbook/internal/config"
	"sunbook/internal/lsp"
	"sunbook/internal/terminal"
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

type webSSHPipeTTY struct {
	r         *io.PipeReader
	w         *io.PipeWriter
	mu        sync.Mutex
	out       bytes.Buffer
	daSent    bool
	daReply   string
	dcsErr    error
	dcsWrites int
}

func (p *webSSHPipeTTY) Start() error             { return nil }
func (p *webSSHPipeTTY) Stop() error              { return nil }
func (p *webSSHPipeTTY) Drain() error             { _ = p.w.Close(); return nil }
func (p *webSSHPipeTTY) Close() error             { _ = p.r.Close(); return p.w.Close() }
func (p *webSSHPipeTTY) NotifyResize(chan<- bool) {}
func (p *webSSHPipeTTY) WindowSize() (tty.WindowSize, error) {
	return tty.WindowSize{Width: 110, Height: 32}, nil
}
func (p *webSSHPipeTTY) Read(b []byte) (int, error) { return p.r.Read(b) }
func (p *webSSHPipeTTY) Write(b []byte) (int, error) {
	p.mu.Lock()
	if bytes.HasPrefix(b, []byte("\x1bP")) {
		p.dcsWrites++
		if err := p.dcsErr; err != nil {
			p.mu.Unlock()
			return 0, err
		}
	}
	p.out.Write(b)
	shouldReply := !p.daSent && bytes.Contains(p.out.Bytes(), []byte("\x1b[c"))
	if shouldReply {
		p.daSent = true
	}
	reply := p.daReply
	p.mu.Unlock()
	if shouldReply && reply != "" {
		go func() { _, _ = p.w.Write([]byte(reply)) }()
	}
	return len(b), nil
}
func (p *webSSHPipeTTY) output() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.out.String()
}
func (p *webSSHPipeTTY) resetOutput() {
	p.mu.Lock()
	p.out.Reset()
	p.mu.Unlock()
}

func newWebSSHTestApp(t *testing.T, termName, daReply string) (*App, *webSSHPipeTTY) {
	t.Helper()
	t.Setenv("TERM", termName)
	t.Setenv("TERM_PROGRAM", "")
	pr, pw := io.Pipe()
	raw := &webSSHPipeTTY{r: pr, w: pw, daReply: daReply}
	inputTTY := terminal.NewInputTty(raw, termName)
	colorTTY := terminal.NewColorTty(inputTTY)
	scr, err := tcell.NewTerminfoScreenFromTty(colorTTY, tcell.OptTerm(termName))
	if err != nil {
		t.Fatal(err)
	}
	if err := scr.Init(); err != nil {
		t.Fatal(err)
	}
	a, err := New(scr, config.Default(), t.TempDir())
	if err != nil {
		scr.Fini()
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		// Simulate a headless host with no local desktop clipboard; Windows uses
		// Win32 APIs directly instead of PATH utilities like pbcopy/xclip.
		a.clipboardWriteFn = func(string) bool { return false }
	}
	t.Cleanup(func() { a.Close(); scr.Fini() })
	a.draw()
	return a, raw
}

func TestCopyModeWebSSHEmitsBestEffortOSC52WithoutDA1Clipboard(t *testing.T) {
	// Simulate a headless Linux SSH session from a browser xterm.js terminal:
	// - DA1 replies VT100 without capability 52 (so tcell HasClipboard() == false)
	// - No local desktop clipboard helper in PATH / DISPLAY / WAYLAND_DISPLAY
	t.Setenv("PATH", t.TempDir())
	t.Setenv("DISPLAY", "")
	t.Setenv("WAYLAND_DISPLAY", "")
	t.Setenv("SSH_CONNECTION", "10.0.0.1 54321 10.0.0.2 22")
	t.Setenv("SSH_TTY", "/dev/pts/0")
	t.Setenv("TMUX", "")
	t.Setenv("STY", "")

	a, raw := newWebSSHTestApp(t, "xterm-256color", "\x1b[?1;2c")
	if a.screen.HasClipboard() {
		t.Fatal("expected xterm.js DA1 reply \\x1b[?1;2c to report HasClipboard() == false")
	}

	insertSource(a, "hello web ssh\nsecond line\n")
	a.draw()
	raw.resetOutput()

	// Enter Content Copy Mode (Alt+M) and drag-select "hello web" in the editor box.
	a.key(altM())
	if !a.copyMode {
		t.Fatal("Alt+M did not enter Copy Mode")
	}
	p := a.activeEditorPane()
	r := a.editorContentRect(p)
	a.mouse(tcell.NewEventMouse(r.X, r.Y, tcell.Button1, tcell.ModNone))
	a.mouse(tcell.NewEventMouse(r.X+len("hello web"), r.Y, tcell.Button1, tcell.ModNone))
	a.mouse(tcell.NewEventMouse(r.X+len("hello web"), r.Y, 0, tcell.ModNone))

	waitUpdates(t, a, func() bool {
		return len(a.clipboardJobs) == 0 && strings.Contains(a.message, "terminal clipboard")
	})

	wantOSC := "\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte("hello web")) + "\x1b\\"
	if got := raw.output(); !strings.Contains(got, wantOSC) {
		t.Fatalf("expected wire output to contain OSC 52 %q, got %q", wantOSC, got)
	}
	if strings.Contains(a.message, "system clipboard unavailable") {
		t.Fatalf("unexpected fallback failure message: %q", a.message)
	}
	if wantMsg := "Sent to terminal clipboard (unconfirmed) · alt+shift+m for native copy"; a.message != wantMsg {
		t.Fatalf("message = %q, want %q", a.message, wantMsg)
	}
}

func TestOSC52FallbackNotificationsAndBoundaries(t *testing.T) {
	t.Run("non-SSH web terminal fallback emits best-effort OSC 52", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		t.Setenv("DISPLAY", "")
		t.Setenv("WAYLAND_DISPLAY", "")
		t.Setenv("SSH_CONNECTION", "")
		t.Setenv("SSH_TTY", "")
		t.Setenv("SSH_CLIENT", "")
		t.Setenv("TMUX", "")
		t.Setenv("STY", "")

		a, raw := newWebSSHTestApp(t, "xterm-256color", "\x1b[?1;2c")
		insertSource(a, "ttyd copy")
		a.view().Selections = []text.Selection{{Anchor: 0, Head: len("ttyd copy")}}
		raw.resetOutput()

		a.copy()
		waitUpdates(t, a, func() bool {
			return len(a.clipboardJobs) == 0 && a.message != ""
		})
		wantOSC := "\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte("ttyd copy")) + "\x1b\\"
		if !strings.Contains(raw.output(), wantOSC) {
			t.Fatalf("expected fallback OSC 52 %q in output", wantOSC)
		}
		if wantMsg := "Sent to terminal clipboard (unconfirmed) · alt+shift+m for native copy"; a.message != wantMsg {
			t.Fatalf("message = %q, want %q", a.message, wantMsg)
		}

		// Cut also emits OSC 52 and displays matching unconfirmed notice.
		a.message = ""
		raw.resetOutput()
		a.cut()
		waitUpdates(t, a, func() bool {
			return len(a.clipboardJobs) == 0 && a.message != ""
		})
		if !strings.Contains(raw.output(), wantOSC) {
			t.Fatalf("expected cut OSC 52 %q in output", wantOSC)
		}
		if wantCut := "Cut · sent to terminal clipboard (unconfirmed) · alt+shift+m for native copy"; a.message != wantCut {
			t.Fatalf("cut message = %q, want %q", a.message, wantCut)
		}

		// With Mouse Capture already off, omit the redundant alt+shift+m hint.
		insertSource(a, "ttyd copy")
		a.view().Selections = []text.Selection{{Anchor: 0, Head: len("ttyd copy")}}
		a.cfg.MouseCapture = false
		a.message = ""
		a.copy()
		waitUpdates(t, a, func() bool {
			return len(a.clipboardJobs) == 0 && a.message != ""
		})
		if wantMsg := "Sent to terminal clipboard (unconfirmed)"; a.message != wantMsg {
			t.Fatalf("message with MouseCapture=false = %q, want %q", a.message, wantMsg)
		}
	})

	t.Run("tmux emits both standard OSC 52 and DCS passthrough with unconfirmed notice", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		t.Setenv("DISPLAY", "")
		t.Setenv("WAYLAND_DISPLAY", "")
		t.Setenv("SSH_CONNECTION", "10.0.0.1 12345 10.0.0.2 22")
		t.Setenv("TMUX", "/tmp/tmux-1000/default,42,0")
		t.Setenv("STY", "")

		a, raw := newWebSSHTestApp(t, "tmux-256color", "\x1b[?1;2c")
		insertSource(a, "tmux clip")
		a.view().Selections = []text.Selection{{Anchor: 0, Head: len("tmux clip")}}
		raw.resetOutput()

		a.copy()
		waitUpdates(t, a, func() bool {
			return len(a.clipboardJobs) == 0 && a.message != ""
		})
		out := raw.output()
		wantPlain := "\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte("tmux clip")) + "\x1b\\"
		wantDCS := clipboard.EncodeOSC52Passthrough("tmux clip", clipboard.MultiplexerTmux)
		if !strings.Contains(out, wantPlain) {
			t.Fatalf("tmux output missing standard OSC 52 %q: %q", wantPlain, out)
		}
		if !strings.Contains(out, wantDCS) {
			t.Fatalf("tmux output missing DCS passthrough %q: %q", wantDCS, out)
		}
		if wantMsg := "Sent to terminal clipboard (unconfirmed) · alt+shift+m for native copy"; a.message != wantMsg {
			t.Fatalf("message = %q, want %q", a.message, wantMsg)
		}
	})

	t.Run("GNU screen emits chunked DCS passthrough with unconfirmed notice", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		t.Setenv("DISPLAY", "")
		t.Setenv("WAYLAND_DISPLAY", "")
		t.Setenv("SSH_CONNECTION", "10.0.0.1 12345 10.0.0.2 22")
		t.Setenv("TMUX", "")
		t.Setenv("STY", "9999.pts-0.host")

		a, raw := newWebSSHTestApp(t, "screen-256color", "\x1b[?1;2c")
		payload := strings.Repeat("screen-copy-line-", 60) // > 768 bytes encoded
		insertSource(a, payload)
		a.view().Selections = []text.Selection{{Anchor: 0, Head: len(payload)}}
		raw.resetOutput()

		a.copy()
		waitUpdates(t, a, func() bool {
			return len(a.clipboardJobs) == 0 && a.message != ""
		})
		out := raw.output()
		wantDCS := clipboard.EncodeOSC52Passthrough(payload, clipboard.MultiplexerScreen)
		if !strings.Contains(out, wantDCS) {
			t.Fatalf("GNU screen output missing chunked DCS passthrough")
		}
		if strings.Contains(out, "\x1b]52;c;"+base64.StdEncoding.EncodeToString([]byte(payload))+"\x1b\\") {
			t.Fatal("GNU screen output unexpectedly emitted raw unwrapped OSC 52")
		}
		if wantMsg := "Sent to terminal clipboard (unconfirmed) · alt+shift+m for native copy"; a.message != wantMsg {
			t.Fatalf("message = %q, want %q", a.message, wantMsg)
		}
	})

	t.Run("confirmed DA1 clipboard omits best-effort native-copy hint", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		t.Setenv("DISPLAY", "")
		t.Setenv("WAYLAND_DISPLAY", "")
		t.Setenv("SSH_CONNECTION", "10.0.0.1 12345 10.0.0.2 22")
		t.Setenv("TMUX", "")
		t.Setenv("STY", "")

		a, raw := newWebSSHTestApp(t, "xterm-256color", "\x1b[?62;22;52c")
		if !a.screen.HasClipboard() {
			t.Fatal("expected DA1 52 reply to report HasClipboard() == true")
		}
		insertSource(a, "confirmed")
		a.view().Selections = []text.Selection{{Anchor: 0, Head: len("confirmed")}}
		raw.resetOutput()

		a.copy()
		waitUpdates(t, a, func() bool {
			return len(a.clipboardJobs) == 0 && a.message != ""
		})
		wantOSC := "\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte("confirmed")) + "\x1b\\"
		if !strings.Contains(raw.output(), wantOSC) {
			t.Fatalf("expected confirmed OSC 52 %q in output", wantOSC)
		}
		if a.message != "Copied (terminal clipboard)" {
			t.Fatalf("message = %q, want %q", a.message, "Copied (terminal clipboard)")
		}
	})

	t.Run("oversized payload skips OSC 52 and reports size limit", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		t.Setenv("DISPLAY", "")
		t.Setenv("WAYLAND_DISPLAY", "")
		t.Setenv("SSH_CONNECTION", "10.0.0.1 12345 10.0.0.2 22")
		t.Setenv("TMUX", "")
		t.Setenv("STY", "")

		a, raw := newWebSSHTestApp(t, "xterm-256color", "\x1b[?1;2c")
		big := strings.Repeat("z", clipboard.MaxOSC52Bytes+10)
		insertSource(a, big)
		a.view().Selections = []text.Selection{{Anchor: 0, Head: len(big)}}
		raw.resetOutput()

		a.copy()
		waitUpdates(t, a, func() bool {
			return len(a.clipboardJobs) == 0 && a.message != ""
		})
		if strings.Contains(raw.output(), "\x1b]52;") {
			t.Fatal("oversized payload unexpectedly emitted OSC 52")
		}
		wantMsg := "Copied to internal clipboard (exceeds 100 KiB terminal clipboard limit)"
		if a.message != wantMsg {
			t.Fatalf("message = %q, want %q", a.message, wantMsg)
		}
	})

	t.Run("legacy and empty TERM skip OSC 52", func(t *testing.T) {
		for _, termName := range []string{"", "linux", "screen.linux", "tmux.linux", "pcansi-m", "wsvt25", "eterm-color"} {
			t.Run("TERM="+termName, func(t *testing.T) {
				t.Setenv("PATH", t.TempDir())
				t.Setenv("DISPLAY", "")
				t.Setenv("WAYLAND_DISPLAY", "")
				t.Setenv("SSH_CONNECTION", "10.0.0.1 12345 10.0.0.2 22")
				t.Setenv("TMUX", "")
				t.Setenv("STY", "")

				a, raw := newWebSSHTestApp(t, termName, "\x1b[?6c")
				insertSource(a, "console text")
				a.view().Selections = []text.Selection{{Anchor: 0, Head: len("console text")}}
				raw.resetOutput()

				a.copy()
				waitUpdates(t, a, func() bool {
					return len(a.clipboardJobs) == 0 && a.message != ""
				})
				if strings.Contains(raw.output(), "\x1b]52;") || strings.Contains(raw.output(), "\x1bP") {
					t.Fatalf("TERM=%q unexpectedly emitted OSC 52 / DCS passthrough: %q", termName, raw.output())
				}
				wantMsg := "Copied to internal clipboard (system clipboard unavailable)"
				if a.message != wantMsg {
					t.Fatalf("TERM=%q message = %q, want %q", termName, a.message, wantMsg)
				}
			})
		}
	})

	t.Run("daemon attach carries multiplexer without polluting process env", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		t.Setenv("DISPLAY", "")
		t.Setenv("WAYLAND_DISPLAY", "")
		t.Setenv("SSH_CONNECTION", "10.0.0.1 12345 10.0.0.2 22")
		t.Setenv("TERM", "screen-256color")
		t.Setenv("TMUX", "")
		t.Setenv("STY", "")

		a, err := NewDaemon(config.Default(), t.TempDir(), &DaemonHost{SelfID: "test"})
		if err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS == "windows" {
			a.clipboardWriteFn = func(string) bool { return false }
		}
		t.Cleanup(func() { a.Close() })

		if got := a.osc52Capability(); got != osc52Unsupported {
			t.Fatalf("detached osc52Capability() = %v, want osc52Unsupported", got)
		}

		pr, pw := io.Pipe()
		raw := &webSSHPipeTTY{r: pr, w: pw, daReply: "\x1b[?1;2c"}
		inputTTY := terminal.NewInputTty(raw, "screen-256color")
		colorTTY := terminal.NewColorTty(inputTTY)
		scr, err := tcell.NewTerminfoScreenFromTty(colorTTY, tcell.OptTerm("screen-256color"))
		if err != nil {
			t.Fatal(err)
		}
		if err := scr.Init(); err != nil {
			t.Fatal(err)
		}

		a.attachClient(AttachEvent{
			Screen:      scr,
			Multiplexer: string(clipboard.MultiplexerTmux),
		})
		insertSource(a, "daemon tmux")
		a.view().Selections = []text.Selection{{Anchor: 0, Head: len("daemon tmux")}}
		raw.resetOutput()

		a.copy()
		waitUpdates(t, a, func() bool {
			return len(a.clipboardJobs) == 0 && a.message != ""
		})
		wantDCS := clipboard.EncodeOSC52Passthrough("daemon tmux", clipboard.MultiplexerTmux)
		if !strings.Contains(raw.output(), wantDCS) {
			t.Fatalf("daemon attach with Multiplexer=tmux did not emit tmux DCS passthrough")
		}

		a.detachClient("background", "", 0, false)
		if a.clientMultiplexer != clipboard.MultiplexerNone {
			t.Fatalf("clientMultiplexer after detach = %q, want empty", a.clientMultiplexer)
		}
		// The daemon must rely solely on the client-reported multiplexer, never
		// on its own process TERM.
		t.Setenv("TERM", "tmux-256color")
		if got := a.osc52Multiplexer(); got != clipboard.MultiplexerNone {
			t.Fatalf("daemon osc52Multiplexer() with process TERM=tmux-256color = %q, want none", got)
		}
		if got := a.osc52Capability(); got != osc52Unsupported {
			t.Fatalf("re-detached osc52Capability() = %v, want osc52Unsupported", got)
		}
	})

	t.Run("GNU screen write error reports fallback without retrying DCS write", func(t *testing.T) {
		t.Setenv("PATH", t.TempDir())
		t.Setenv("DISPLAY", "")
		t.Setenv("WAYLAND_DISPLAY", "")
		t.Setenv("SSH_CONNECTION", "10.0.0.1 12345 10.0.0.2 22")
		t.Setenv("TMUX", "")
		t.Setenv("STY", "9999.pts-0.host")

		a, raw := newWebSSHTestApp(t, "screen-256color", "\x1b[?1;2c")
		insertSource(a, "fail screen")
		a.view().Selections = []text.Selection{{Anchor: 0, Head: len("fail screen")}}
		raw.mu.Lock()
		raw.dcsErr = io.ErrClosedPipe
		raw.dcsWrites = 0
		raw.mu.Unlock()
		raw.resetOutput()

		a.copy()
		waitUpdates(t, a, func() bool {
			return len(a.clipboardJobs) == 0 && a.message != ""
		})
		raw.mu.Lock()
		writes := raw.dcsWrites
		raw.mu.Unlock()
		if writes != 1 {
			t.Fatalf("GNU screen DCS write attempts = %d, want 1 (no duplicate retry)", writes)
		}
		wantMsg := "Copied to internal clipboard (system clipboard unavailable)"
		if a.message != wantMsg {
			t.Fatalf("message = %q, want %q", a.message, wantMsg)
		}
	})

	t.Run("daemon takeover does not leak pending or queued OSC 52 to new client", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("POSIX shell clipboard helper test")
		}
		sleepPath, err := exec.LookPath("sleep")
		if err != nil {
			t.Fatalf("sleep not found in PATH: %v", err)
		}
		binDir := t.TempDir()
		gateDir := t.TempDir()
		startedFile := filepath.Join(gateDir, "started")
		releaseFile := filepath.Join(gateDir, "release")
		script := fmt.Sprintf("#!/bin/sh\n: > %q\ni=0\nwhile [ ! -f %q ] && [ \"$i\" -lt 90 ]; do\n  %q 0.01\n  i=$((i + 1))\ndone\nexit 1\n", startedFile, releaseFile, sleepPath)
		for _, tool := range []string{"pbcopy", "xclip"} {
			if err := os.WriteFile(filepath.Join(binDir, tool), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
		}

		// Force PreferOSC52() == false initially (no SSH_* and a local helper exists)
		// so Client A's first copy relies on the delayed failing helper and triggers
		// the async fallback only after Client B has taken over.
		t.Setenv("PATH", binDir)
		t.Setenv("DISPLAY", ":99")
		t.Setenv("WAYLAND_DISPLAY", "")
		t.Setenv("SSH_CONNECTION", "")
		t.Setenv("SSH_TTY", "")
		t.Setenv("SSH_CLIENT", "")
		t.Setenv("TERM", "xterm-256color")
		t.Setenv("TMUX", "")
		t.Setenv("STY", "")

		a, err := NewDaemon(config.Default(), t.TempDir(), &DaemonHost{SelfID: "takeover-test"})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { a.Close() })

		newClientScreen := func() (tcell.Screen, *webSSHPipeTTY) {
			pr, pw := io.Pipe()
			raw := &webSSHPipeTTY{r: pr, w: pw, daReply: "\x1b[?1;2c"}
			inputTTY := terminal.NewInputTty(raw, "xterm-256color")
			colorTTY := terminal.NewColorTty(inputTTY)
			scr, err := tcell.NewTerminfoScreenFromTty(colorTTY, tcell.OptTerm("xterm-256color"))
			if err != nil {
				t.Fatal(err)
			}
			if err := scr.Init(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { scr.Fini() })
			return scr, raw
		}

		scrA, _ := newClientScreen()
		scrB, rawB := newClientScreen()

		// Attach Client A and start a copy whose helper blocks until released.
		a.attachClient(AttachEvent{Screen: scrA})
		insertSource(a, "secret from client A")
		a.view().Selections = []text.Selection{{Anchor: 0, Head: len("secret from client A")}}
		a.copy()

		// Wait for Job 1's clipboard helper to start running.
		deadline := time.Now().Add(2 * time.Second)
		for {
			if _, statErr := os.Stat(startedFile); statErr == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("timed out waiting for delayed clipboard helper to start")
			}
			time.Sleep(5 * time.Millisecond)
		}

		// Queue Job 2 from Client A while Job 1 is still in flight.
		a.writeClipboard("queued from client A", false)

		// Client B takes over the daemon before Client A's clipboard jobs finish.
		// Also set SSH_CONNECTION so PreferOSC52() is true when Job 2 starts, proving
		// Job 2 checks originating client identity both at start and in its callback.
		t.Setenv("SSH_CONNECTION", "10.0.0.1 54321 10.0.0.2 22")
		a.attachClient(AttachEvent{Screen: scrB})
		a.message = ""
		rawB.resetOutput()

		// Release the delayed helper so both Client A jobs fail and finish.
		if err := os.WriteFile(releaseFile, []byte("go"), 0o644); err != nil {
			t.Fatal(err)
		}
		waitUpdates(t, a, func() bool {
			return len(a.clipboardJobs) == 0
		})

		if outB := rawB.output(); strings.Contains(outB, "\x1b]52;") {
			t.Fatalf("Client B unexpectedly received Client A's OSC 52 payload: %q", outB)
		}
		if a.message != "" {
			t.Fatalf("Client B received stale clipboard notice from Client A: %q", a.message)
		}

		// A fresh copy initiated by Client B must still emit OSC 52 to Client B.
		insertSource(a, "fresh from client B")
		a.view().Selections = []text.Selection{{Anchor: 0, Head: len("fresh from client B")}}
		rawB.resetOutput()
		a.copy()
		waitUpdates(t, a, func() bool {
			return len(a.clipboardJobs) == 0 && a.message != ""
		})
		wantB := "\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte("fresh from client B")) + "\x1b\\"
		if !strings.Contains(rawB.output(), wantB) {
			t.Fatalf("Client B did not receive its own OSC 52 payload %q", wantB)
		}
	})
}
