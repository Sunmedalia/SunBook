package terminal

import (
	"bytes"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"github.com/gdamore/tcell/v3/tty"
)

type chunkedTestTTY struct {
	tcell.Tty
	chunks [][]byte
	idx    int
}

func (c *chunkedTestTTY) Start() error             { return nil }
func (c *chunkedTestTTY) Stop() error              { return nil }
func (c *chunkedTestTTY) Drain() error             { return nil }
func (c *chunkedTestTTY) Close() error             { return nil }
func (c *chunkedTestTTY) NotifyResize(chan<- bool) {}
func (c *chunkedTestTTY) WindowSize() (tty.WindowSize, error) {
	return tty.WindowSize{Width: 80, Height: 24}, nil
}
func (c *chunkedTestTTY) Write(p []byte) (int, error) { return len(p), nil }
func (c *chunkedTestTTY) Read(p []byte) (int, error) {
	if c.idx >= len(c.chunks) {
		return 0, io.EOF
	}
	chunk := c.chunks[c.idx]
	c.idx++
	n := copy(p, chunk)
	if n < len(chunk) {
		c.chunks[c.idx-1] = chunk[n:]
		c.idx--
	}
	return n, nil
}

func readAllChunks(t *testing.T, r io.Reader, bufSize int) string {
	t.Helper()
	var out bytes.Buffer
	buf := make([]byte, bufSize)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			out.Write(buf[:n])
		}
		if err == io.EOF {
			return out.String()
		}
		if err != nil {
			t.Fatalf("Read failed: %v", err)
		}
	}
}

func readNextKey(t *testing.T, scr tcell.Screen, timeout time.Duration) *tcell.EventKey {
	t.Helper()
	deadline := time.After(timeout)
	for {
		select {
		case ev := <-scr.EventQ():
			if ke, ok := ev.(*tcell.EventKey); ok {
				return ke
			}
		case <-deadline:
			t.Fatalf("timed out after %v waiting for EventKey", timeout)
		}
	}
}

func newPipeTcellScreen(t *testing.T, termName string) (tcell.Screen, *ColorTty, *InputTty, *io.PipeWriter) {
	t.Helper()
	pr, pw := io.Pipe()
	raw := &pipeTestTTY{r: pr, w: pw}
	inputTTY := NewInputTty(raw, termName)
	colorTTY := NewColorTty(inputTTY)

	scr, err := tcell.NewTerminfoScreenFromTty(colorTTY, tcell.OptNegotiation(false))
	if err != nil {
		t.Fatal(err)
	}
	if err := scr.Init(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		scr.Fini()
		_ = pw.Close()
		_ = pr.Close()
	})
	return scr, colorTTY, inputTTY, pw
}

func TestInputTtyNormalizesLegacyAltKeysAndPreservesProtocolStrings(t *testing.T) {
	cases := []struct {
		name   string
		term   string
		chunks [][]byte
		want   string
		bufSz  int
	}{
		{
			name:   "legacy alt+enter",
			term:   "xterm-256color",
			chunks: [][]byte{[]byte("\x1b\r")},
			want:   "\x1b[13;3u",
			bufSz:  64,
		},
		{
			name:   "legacy alt+enter with small caller buffer",
			term:   "xterm-256color",
			chunks: [][]byte{[]byte("\x1b\r")},
			want:   "\x1b[13;3u",
			bufSz:  3,
		},
		{
			name:   "legacy alt+enter with 1-byte caller buffer",
			term:   "xterm-256color",
			chunks: [][]byte{[]byte("\x1b\r")},
			want:   "\x1b[13;3u",
			bufSz:  1,
		},
		{
			name:   "split legacy alt+enter across reads",
			term:   "xterm-256color",
			chunks: [][]byte{[]byte("\x1b"), []byte("\r")},
			want:   "\x1b[13;3u",
			bufSz:  64,
		},
		{
			name:   "text followed by split legacy alt+enter",
			term:   "xterm-256color",
			chunks: [][]byte{[]byte("hi\x1b"), []byte("\r")},
			want:   "hi\x1b[13;3u",
			bufSz:  64,
		},
		{
			name:   "split legacy alt+tab across reads",
			term:   "xterm-256color",
			chunks: [][]byte{[]byte("\x1b"), []byte("\t")},
			want:   "\x1b[9;3u",
			bufSz:  64,
		},
		{
			name:   "split legacy alt+backslash across reads",
			term:   "xterm-256color",
			chunks: [][]byte{[]byte("\x1b"), []byte("\\")},
			want:   "\x1b[92;3u",
			bufSz:  64,
		},
		{
			name:   "legacy alt+tab on xterm",
			term:   "xterm-256color",
			chunks: [][]byte{[]byte("\x1b\t")},
			want:   "\x1b[9;3u",
			bufSz:  64,
		},
		{
			name:   "legacy esc+tab preserved on linux console",
			term:   "linux",
			chunks: [][]byte{[]byte("\x1b\t")},
			want:   "\x1b\t",
			bufSz:  64,
		},
		{
			name:   "ground alt+backslash",
			term:   "xterm-256color",
			chunks: [][]byte{[]byte("\x1b\\")},
			want:   "\x1b[92;3u",
			bufSz:  64,
		},
		{
			name:   "OSC and DCS ST terminators preserved",
			term:   "xterm-256color",
			chunks: [][]byte{[]byte("\x1b]10;rgb:aaaa/bbbb/cccc\x1b\\\x1bP>|libghostty\x1b\\\x1b\r")},
			want:   "\x1b]10;rgb:aaaa/bbbb/cccc\x1b\\\x1bP>|libghostty\x1b\\\x1b[13;3u",
			bufSz:  64,
		},
		{
			name: "split OSC ST across chunks preserved",
			term: "xterm-256color",
			chunks: [][]byte{
				[]byte("\x1b"),
				[]byte("]10;rgb:1111/2222/3333\x1b"),
				[]byte("\\"),
				[]byte("\x1b\r"),
			},
			want:  "\x1b]10;rgb:1111/2222/3333\x1b\\\x1b[13;3u",
			bufSz: 64,
		},
		{
			name:   "bracketed paste untouched even with split markers and trailing split alt+enter",
			term:   "xterm-256color",
			chunks: [][]byte{[]byte("\x1b[20"), []byte("0~\x1b\r\x1b\t\x1b\\\x1b[20"), []byte("1~\x1b"), []byte("\r")},
			want:   "\x1b[200~\x1b\r\x1b\t\x1b\\\x1b[201~\x1b[13;3u",
			bufSz:  64,
		},
		{
			name:   "double esc sequences preserved across splits",
			term:   "xterm-256color",
			chunks: [][]byte{[]byte("\x1b"), []byte("\x1b[D"), []byte("\x1b\x1b"), []byte("\r"), []byte("\x1b\x1b")},
			want:   "\x1b\x1b[D\x1b\x1b[13;3u\x1b\x1b",
			bufSz:  64,
		},
		{
			name:   "split esc+letter passes through",
			term:   "xterm-256color",
			chunks: [][]byte{[]byte("\x1b"), []byte("a")},
			want:   "\x1ba",
			bufSz:  64,
		},
		{
			name:   "split 0xC2 copyright resets incomplete string before alt+enter",
			term:   "xterm-256color",
			chunks: [][]byte{[]byte("\x1bP"), {0xC2}, {0xA9}, []byte("\x1b\r")},
			want:   "\x1bP\xc2\xa9\x1b[13;3u",
			bufSz:  64,
		},
		{
			name:   "split UTF-8 C1 DCS preserves ST while resetting after ST",
			term:   "xterm-256color",
			chunks: [][]byte{[]byte("\x1bP"), {0xC2}, {0x90}, []byte("foo\x1b\\"), []byte("\x1b\r")},
			want:   "\x1bP\xc2\x90foo\x1b\\\x1b[13;3u",
			bufSz:  64,
		},
		{
			name:   "split UTF-8 C1 CSI starts and ends bracketed paste",
			term:   "xterm-256color",
			chunks: [][]byte{{0xC2}, {0x9B}, []byte("200~\x1b\r"), {0xC2}, {0x9B}, []byte("20"), []byte("1~\x1b\r")},
			want:   "\xc2\x9b200~\x1b\r\xc2\x9b201~\x1b[13;3u",
			bufSz:  64,
		},
		{
			name:   "UTF-8 continuation byte 0x9B inside paste does not end paste prematurely",
			term:   "xterm-256color",
			chunks: [][]byte{[]byte("\x1b[200~⚛201~\x1b\r"), {0xC2}, {0x9B}, []byte("201~\x1b\r")},
			want:   "\x1b[200~⚛201~\x1b\r\xc2\x9b201~\x1b[13;3u",
			bufSz:  64,
		},
		{
			name:   "raw 8-bit C1 CSI starts and ends bracketed paste",
			term:   "xterm-256color",
			chunks: [][]byte{[]byte("\x9b200~\x1b\r\x9b201~\x1b\r")},
			want:   "\x9b200~\x1b\r\x9b201~\x1b[13;3u",
			bufSz:  64,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := &chunkedTestTTY{chunks: tc.chunks}
			in := NewInputTty(raw, tc.term)
			got := readAllChunks(t, in, tc.bufSz)
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestColorTtyWrappingInputTtyPreservesOSCColorsAndParsesLegacyAltKeys(t *testing.T) {
	scr, colorTTY, _, pw := newPipeTcellScreen(t, "xterm-256color")

	// Send OSC 10/11 replies terminated by ST (\x1b\), followed by legacy Alt+Enter, Alt+Tab, Alt+\.
	go func() {
		_, _ = pw.Write([]byte("\x1b]10;rgb:1111/2222/3333\x1b\\\x1b]11;rgb:4444/5555/6666\x1b\\"))
		time.Sleep(15 * time.Millisecond)
		_, _ = pw.Write([]byte("\x1b\r"))
		time.Sleep(15 * time.Millisecond)
		_, _ = pw.Write([]byte("\x1b\t"))
		time.Sleep(15 * time.Millisecond)
		_, _ = pw.Write([]byte("\x1b\\"))
	}()

	got0 := readNextKey(t, scr, 2*time.Second)
	got1 := readNextKey(t, scr, 2*time.Second)
	got2 := readNextKey(t, scr, 2*time.Second)

	if got0.Key() != tcell.KeyEnter || got0.Modifiers() != tcell.ModAlt {
		t.Fatalf("legacy Alt+Enter parsed as key=%v mod=%v str=%q, want KeyEnter+ModAlt", got0.Key(), got0.Modifiers(), got0.Str())
	}
	if got1.Key() != tcell.KeyTab || got1.Modifiers() != tcell.ModAlt {
		t.Fatalf("legacy Alt+Tab parsed as key=%v mod=%v str=%q, want KeyTab+ModAlt", got1.Key(), got1.Modifiers(), got1.Str())
	}
	if got2.Key() != tcell.KeyRune || got2.Str() != `\` || got2.Modifiers() != tcell.ModAlt {
		t.Fatalf("legacy Alt+\\ parsed as key=%v mod=%v str=%q, want KeyRune(\\)+ModAlt", got2.Key(), got2.Modifiers(), got2.Str())
	}

	colors := colorTTY.DefaultColors()
	if colors.Foreground != tcell.GetColor("#112233") || colors.Background != tcell.GetColor("#445566") {
		t.Fatalf("ColorTty lost OSC 10/11 replies through InputTty: %+v", colors)
	}
}

func TestInputTtySplitReadsNormalizeLegacyAltKeysInTcell(t *testing.T) {
	scr, _, _, pw := newPipeTcellScreen(t, "xterm-256color")

	go func() {
		// Split ESC and CR across consecutive writes (the exact stream split case).
		_, _ = pw.Write([]byte{0x1b})
		time.Sleep(5 * time.Millisecond)
		_, _ = pw.Write([]byte{'\r'})

		time.Sleep(10 * time.Millisecond)
		// Text ending in ESC followed by CR in the next write.
		_, _ = pw.Write([]byte("a\x1b"))
		time.Sleep(5 * time.Millisecond)
		_, _ = pw.Write([]byte{'\r'})

		time.Sleep(10 * time.Millisecond)
		// Split ESC and TAB.
		_, _ = pw.Write([]byte{0x1b})
		time.Sleep(5 * time.Millisecond)
		_, _ = pw.Write([]byte{'\t'})

		time.Sleep(10 * time.Millisecond)
		// Split ESC and \.
		_, _ = pw.Write([]byte{0x1b})
		time.Sleep(5 * time.Millisecond)
		_, _ = pw.Write([]byte{'\\'})

		time.Sleep(10 * time.Millisecond)
		// Split CSI arrow sequence.
		_, _ = pw.Write([]byte{0x1b})
		time.Sleep(5 * time.Millisecond)
		_, _ = pw.Write([]byte("[A"))

		time.Sleep(10 * time.Millisecond)
		// Split double-ESC Alt+Left.
		_, _ = pw.Write([]byte{0x1b})
		time.Sleep(5 * time.Millisecond)
		_, _ = pw.Write([]byte{0x1b})
		time.Sleep(5 * time.Millisecond)
		_, _ = pw.Write([]byte("[D"))
	}()

	checks := []struct {
		name string
		key  tcell.Key
		str  string
		mod  tcell.ModMask
	}{
		{"split Alt+Enter", tcell.KeyEnter, "", tcell.ModAlt},
		{"preceding rune a", tcell.KeyRune, "a", tcell.ModNone},
		{"trailing-ESC Alt+Enter", tcell.KeyEnter, "", tcell.ModAlt},
		{"split Alt+Tab", tcell.KeyTab, "", tcell.ModAlt},
		{"split Alt+\\", tcell.KeyRune, `\`, tcell.ModAlt},
		{"split Up arrow", tcell.KeyUp, "", tcell.ModNone},
		{"split double-ESC Alt+Left", tcell.KeyLeft, "", tcell.ModAlt},
	}

	for _, want := range checks {
		got := readNextKey(t, scr, 2*time.Second)
		if got.Key() != want.key || got.Str() != want.str || got.Modifiers() != want.mod {
			t.Fatalf("%s: got key=%v str=%q mod=%v, want key=%v str=%q mod=%v",
				want.name, got.Key(), got.Str(), got.Modifiers(), want.key, want.str, want.mod)
		}
	}
}

func TestInputTtyStandaloneEscapeRemainsResponsiveInTcell(t *testing.T) {
	scr, _, _, pw := newPipeTcellScreen(t, "xterm-256color")

	start := time.Now()
	if _, err := pw.Write([]byte{0x1b}); err != nil {
		t.Fatal(err)
	}

	esc := readNextKey(t, scr, 500*time.Millisecond)
	elapsed := time.Since(start)
	if esc.Key() != tcell.KeyEscape || esc.Modifiers() != tcell.ModNone {
		t.Fatalf("standalone ESC parsed as key=%v mod=%v str=%q, want KeyEscape+ModNone", esc.Key(), esc.Modifiers(), esc.Str())
	}
	if elapsed > 300*time.Millisecond {
		t.Fatalf("standalone ESC took %v, want responsive delivery (<300ms)", elapsed)
	}

	// A plain Enter arriving after Escape must not be combined with the already-emitted ESC.
	if _, err := pw.Write([]byte{'\r'}); err != nil {
		t.Fatal(err)
	}
	enter := readNextKey(t, scr, 500*time.Millisecond)
	if enter.Key() != tcell.KeyEnter || enter.Modifiers() != tcell.ModNone {
		t.Fatalf("Enter after Escape parsed as key=%v mod=%v str=%q, want KeyEnter+ModNone", enter.Key(), enter.Modifiers(), enter.Str())
	}

	// Subsequent split Alt+Enter must still normalize via the reused reader path.
	go func() {
		_, _ = pw.Write([]byte{0x1b})
		time.Sleep(5 * time.Millisecond)
		_, _ = pw.Write([]byte{'\r'})
	}()
	altEnter := readNextKey(t, scr, 500*time.Millisecond)
	if altEnter.Key() != tcell.KeyEnter || altEnter.Modifiers() != tcell.ModAlt {
		t.Fatalf("split Alt+Enter after Escape parsed as key=%v mod=%v str=%q, want KeyEnter+ModAlt", altEnter.Key(), altEnter.Modifiers(), altEnter.Str())
	}
}

func TestInputTtyResetsIncompleteStringAfterTcellTimeout(t *testing.T) {
	scr, _, _, pw := newPipeTcellScreen(t, "xterm-256color")

	// Legacy Alt+Shift+P sends ESC P (DCS/XDA introducer). Wait for tcell's
	// 1-second sequence timeout to emit Alt+P and reset its parser.
	if _, err := pw.Write([]byte("\x1bP")); err != nil {
		t.Fatal(err)
	}
	altP := readNextKey(t, scr, 3*time.Second)
	if altP.Key() != tcell.KeyRune || altP.Str() != "P" || altP.Modifiers() != tcell.ModAlt {
		t.Fatalf("timed-out ESC P parsed as key=%v str=%q mod=%v, want KeyRune(P)+ModAlt", altP.Key(), altP.Str(), altP.Modifiers())
	}

	// Immediately send single-write Alt+Enter, Alt+Tab, Alt+\, and split Alt+Enter.
	go func() {
		_, _ = pw.Write([]byte("\x1b\r"))
		time.Sleep(10 * time.Millisecond)
		_, _ = pw.Write([]byte("\x1b\t"))
		time.Sleep(10 * time.Millisecond)
		_, _ = pw.Write([]byte("\x1b\\"))
		time.Sleep(10 * time.Millisecond)
		_, _ = pw.Write([]byte{0x1b})
		time.Sleep(5 * time.Millisecond)
		_, _ = pw.Write([]byte{'\r'})
	}()

	checks := []struct {
		name string
		key  tcell.Key
		str  string
		mod  tcell.ModMask
	}{
		{"Alt+Enter after ESC P timeout", tcell.KeyEnter, "", tcell.ModAlt},
		{"Alt+Tab after ESC P timeout", tcell.KeyTab, "", tcell.ModAlt},
		{"Alt+\\ after ESC P timeout", tcell.KeyRune, `\`, tcell.ModAlt},
		{"split Alt+Enter after ESC P timeout", tcell.KeyEnter, "", tcell.ModAlt},
	}

	for _, want := range checks {
		got := readNextKey(t, scr, 2*time.Second)
		if got.Key() != want.key || got.Str() != want.str || got.Modifiers() != want.mod {
			t.Fatalf("%s: got key=%v str=%q mod=%v, want key=%v str=%q mod=%v",
				want.name, got.Key(), got.Str(), got.Modifiers(), want.key, want.str, want.mod)
		}
	}
}

func TestInputTtyResetsAllIncompleteSequenceStatesOnTimeout(t *testing.T) {
	introducers := []struct {
		name string
		seq  string
	}{
		{"DCS ESC P", "\x1bP"},
		{"OSC ESC ]", "\x1b]"},
		{"SOS ESC X", "\x1bX"},
		{"PM ESC ^", "\x1b^"},
		{"APC ESC _", "\x1b_"},
		{"incomplete ST inside DCS", "\x1bPfoo\x1b"},
		{"incomplete CSI", "\x1b[1"},
		{"incomplete Linux F-key", "\x1b[["},
		{"incomplete SS3", "\x1bO"},
		{"incomplete SS2", "\x1bN"},
	}

	for _, tc := range introducers {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Unix(1000, 0)
			raw := &chunkedTestTTY{chunks: [][]byte{[]byte(tc.seq), []byte("\x1b\r\x1b\t\x1b\\")}}
			in := NewInputTty(raw, "xterm-256color")
			in.nowFn = func() time.Time { return now }

			buf := make([]byte, 64)
			n, err := in.Read(buf)
			if err != nil {
				t.Fatalf("first Read failed: %v", err)
			}
			if got := string(buf[:n]); got != tc.seq {
				t.Fatalf("first Read = %q, want %q", got, tc.seq)
			}

			// Advance past tcell's 1-second incomplete-sequence timeout.
			now = now.Add(defaultInputSeqTimeout + time.Millisecond)

			n, err = in.Read(buf)
			if err != nil {
				t.Fatalf("second Read failed: %v", err)
			}
			want := "\x1b[13;3u\x1b[9;3u\x1b[92;3u"
			if got := string(buf[:n]); got != want {
				t.Fatalf("after timeout Read = %q, want %q", got, want)
			}
		})
	}

	// Verify an OSC string that receives its ST *before* the timeout is still preserved.
	now := time.Unix(2000, 0)
	raw := &chunkedTestTTY{chunks: [][]byte{[]byte("\x1b]10;rgb:1111/2222/3333"), []byte("\x1b\\\x1b\r")}}
	in := NewInputTty(raw, "xterm-256color")
	in.nowFn = func() time.Time { return now }

	buf := make([]byte, 64)
	if _, err := in.Read(buf); err != nil {
		t.Fatal(err)
	}
	now = now.Add(defaultInputSeqTimeout / 2)
	n, err := in.Read(buf)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(buf[:n]); got != "\x1b\\\x1b[13;3u" {
		t.Fatalf("in-window ST + Alt+Enter = %q, want %q", got, "\x1b\\\x1b[13;3u")
	}
}

func TestInputTtyDrainUnblocksWaitingEscRead(t *testing.T) {
	pr, pw := io.Pipe()
	defer pr.Close()
	defer pw.Close()

	raw := &pipeTestTTY{r: pr, w: pw}
	in := NewInputTty(raw, "xterm-256color")
	in.escTimeout = 2 * time.Second

	go func() {
		_, _ = pw.Write([]byte{0x1b})
	}()

	done := make(chan string, 1)
	go func() {
		buf := make([]byte, 32)
		n, _ := in.Read(buf)
		done <- string(buf[:n])
	}()

	time.Sleep(15 * time.Millisecond)
	_ = in.Drain()

	select {
	case got := <-done:
		if got != "\x1b" {
			t.Fatalf("drained waiting ESC read = %q, want raw ESC", got)
		}
	case <-time.After(300 * time.Millisecond):
		t.Fatal("InputTty.Drain did not unblock Read waiting on held ESC")
	}
}

func TestInputTtyRespectsTcellEscDelayEnv(t *testing.T) {
	t.Setenv("TCELL_ESCDELAY", "80")
	in := NewInputTty(&chunkedTestTTY{}, "xterm-256color")
	if in.escTimeout != 80*time.Millisecond {
		t.Fatalf("escTimeout = %v, want 80ms", in.escTimeout)
	}
}

type pipeTestTTY struct {
	r *io.PipeReader
	w *io.PipeWriter
}

func (p *pipeTestTTY) Start() error             { return nil }
func (p *pipeTestTTY) Stop() error              { return nil }
func (p *pipeTestTTY) Drain() error             { _ = p.w.Close(); return nil }
func (p *pipeTestTTY) Close() error             { _ = p.r.Close(); return p.w.Close() }
func (p *pipeTestTTY) NotifyResize(chan<- bool) {}
func (p *pipeTestTTY) WindowSize() (tty.WindowSize, error) {
	return tty.WindowSize{Width: 80, Height: 24}, nil
}
func (p *pipeTestTTY) Read(b []byte) (int, error)  { return p.r.Read(b) }
func (p *pipeTestTTY) Write(b []byte) (int, error) { return len(b), nil }

func TestInputTtySplitOscBeforeTimeoutPreservesST(t *testing.T) {
	pr, pw := io.Pipe()
	defer pr.Close()
	defer pw.Close()

	in := NewInputTty(&pipeTestTTY{r: pr, w: pw}, "xterm-256color")
	go func() {
		_, _ = pw.Write([]byte{0x1b})
		time.Sleep(5 * time.Millisecond)
		_, _ = pw.Write([]byte("]10;rgb:0000/0000/0000\x1b\\"))
	}()

	buf := make([]byte, 64)
	n, err := in.Read(buf)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(buf[:n]); !strings.HasSuffix(got, "\x1b\\") || !strings.HasPrefix(got, "\x1b]10;") {
		t.Fatalf("split OSC reply was mangled: %q", got)
	}
}

func TestInputTtyResetsIncompleteStringOnDecodedUnicodeInTcell(t *testing.T) {
	scr, _, _, pw := newPipeTcellScreen(t, "xterm-256color")

	cases := []struct {
		name   string
		chunks [][]byte
		wantCh string
	}{
		{
			name:   "single-write copyright U+00A9 (0xC2 0xA9)",
			chunks: [][]byte{[]byte("©")},
			wantCh: "©",
		},
		{
			name:   "split copyright U+00A9 across reads",
			chunks: [][]byte{{0xC2}, {0xA9}},
			wantCh: "©",
		},
		{
			name:   "split NBSP U+00A0 boundary across reads",
			chunks: [][]byte{{0xC2}, {0xA0}},
			wantCh: "\u00a0",
		},
		{
			name:   "split 3-byte CJK across reads",
			chunks: [][]byte{{0xE4}, {0xB8}, {0xAD}},
			wantCh: "中",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := pw.Write([]byte("\x1bP")); err != nil {
				t.Fatal(err)
			}
			for i, chunk := range tc.chunks {
				if i > 0 {
					time.Sleep(5 * time.Millisecond)
				}
				if _, err := pw.Write(chunk); err != nil {
					t.Fatal(err)
				}
			}

			chEv := readNextKey(t, scr, 2*time.Second)
			if chEv.Key() != tcell.KeyRune || chEv.Str() != tc.wantCh || chEv.Modifiers() != tcell.ModNone {
				t.Fatalf("expected %q event, got key=%v str=%q mod=%v", tc.wantCh, chEv.Key(), chEv.Str(), chEv.Modifiers())
			}

			// Immediately send ESC CR (no 1-second wait).
			if _, err := pw.Write([]byte("\x1b\r")); err != nil {
				t.Fatal(err)
			}
			altEnter := readNextKey(t, scr, 2*time.Second)
			if altEnter.Key() != tcell.KeyEnter || altEnter.Modifiers() != tcell.ModAlt {
				t.Fatalf("Alt+Enter after %s parsed as key=%v str=%q mod=%v, want KeyEnter+ModAlt",
					tc.name, altEnter.Key(), altEnter.Str(), altEnter.Modifiers())
			}
		})
	}
}

func TestInputTtyMatchesTcellC1ControlHandlingInTcell(t *testing.T) {
	scr, _, _, pw := newPipeTcellScreen(t, "xterm-256color")

	// 1. Split UTF-8 C1 OSC (U+009D = 0xC2 0x9D) keeps ST (\x1b\) intact and does not emit Alt+\.
	go func() {
		_, _ = pw.Write([]byte{0xC2})
		time.Sleep(5 * time.Millisecond)
		_, _ = pw.Write([]byte{0x9D})
		time.Sleep(5 * time.Millisecond)
		_, _ = pw.Write([]byte("10;rgb:1111/2222/3333\x1b\\"))
		time.Sleep(5 * time.Millisecond)
		_, _ = pw.Write([]byte("\x1b\r"))
	}()
	got := readNextKey(t, scr, 2*time.Second)
	if got.Key() != tcell.KeyEnter || got.Modifiers() != tcell.ModAlt {
		t.Fatalf("after split C1 OSC: got key=%v str=%q mod=%v, want KeyEnter+ModAlt", got.Key(), got.Str(), got.Modifiers())
	}

	// 2. Split UTF-8 C1 DCS (U+0090 = 0xC2 0x90) inside ESC P stays in string state
	// so its ST (\x1b\) is preserved instead of becoming Alt+\.
	go func() {
		_, _ = pw.Write([]byte("\x1bP"))
		time.Sleep(5 * time.Millisecond)
		_, _ = pw.Write([]byte{0xC2})
		time.Sleep(5 * time.Millisecond)
		_, _ = pw.Write([]byte{0x90})
		time.Sleep(5 * time.Millisecond)
		_, _ = pw.Write([]byte(">|test\x1b\\"))
		time.Sleep(5 * time.Millisecond)
		_, _ = pw.Write([]byte("\x1b\r"))
	}()
	got = readNextKey(t, scr, 2*time.Second)
	if got.Key() != tcell.KeyEnter || got.Modifiers() != tcell.ModAlt {
		t.Fatalf("after split C1 DCS: got key=%v str=%q mod=%v, want KeyEnter+ModAlt", got.Key(), got.Str(), got.Modifiers())
	}

	// 3. Split UTF-8 C1 ST (U+009C = 0xC2 0x9C) terminates ESC P immediately.
	go func() {
		_, _ = pw.Write([]byte("\x1bP"))
		time.Sleep(5 * time.Millisecond)
		_, _ = pw.Write([]byte{0xC2})
		time.Sleep(5 * time.Millisecond)
		_, _ = pw.Write([]byte{0x9C})
		time.Sleep(5 * time.Millisecond)
		_, _ = pw.Write([]byte("\x1b\r"))
	}()
	got = readNextKey(t, scr, 2*time.Second)
	if got.Key() != tcell.KeyEnter || got.Modifiers() != tcell.ModAlt {
		t.Fatalf("after split C1 ST: got key=%v str=%q mod=%v, want KeyEnter+ModAlt", got.Key(), got.Str(), got.Modifiers())
	}

	// 4. Split non-introducer C1 (U+0081 = 0xC2 0x81 -> Alt+A) resets ESC P to ground.
	go func() {
		_, _ = pw.Write([]byte("\x1bP"))
		time.Sleep(5 * time.Millisecond)
		_, _ = pw.Write([]byte{0xC2})
		time.Sleep(5 * time.Millisecond)
		_, _ = pw.Write([]byte{0x81})
	}()
	altA := readNextKey(t, scr, 2*time.Second)
	if altA.Key() != tcell.KeyRune || altA.Str() != "A" || altA.Modifiers() != tcell.ModAlt {
		t.Fatalf("split C1 U+0081 parsed as key=%v str=%q mod=%v, want KeyRune(A)+ModAlt", altA.Key(), altA.Str(), altA.Modifiers())
	}
	if _, err := pw.Write([]byte("\x1b\r")); err != nil {
		t.Fatal(err)
	}
	got = readNextKey(t, scr, 2*time.Second)
	if got.Key() != tcell.KeyEnter || got.Modifiers() != tcell.ModAlt {
		t.Fatalf("after split C1 U+0081: got key=%v str=%q mod=%v, want KeyEnter+ModAlt", got.Key(), got.Str(), got.Modifiers())
	}
}

func waitForPasteEvent(t *testing.T, scr tcell.Screen, wantStart bool, timeout time.Duration) {
	t.Helper()
	deadline := time.After(timeout)
	for {
		select {
		case ev := <-scr.EventQ():
			if pe, ok := ev.(*tcell.EventPaste); ok {
				if pe.Start() != wantStart {
					t.Fatalf("got EventPaste(start=%v), want start=%v", pe.Start(), wantStart)
				}
				return
			}
		case <-deadline:
			t.Fatalf("timed out waiting for EventPaste(start=%v)", wantStart)
		}
	}
}

func TestInputTtyC1BracketedPasteEndResumesAltEnterInTcell(t *testing.T) {
	scr, _, _, pw := newPipeTcellScreen(t, "xterm-256color")

	// 1. Single-write UTF-8 C1 paste start (U+009B 200~) and end (U+009B 201~).
	go func() {
		_, _ = pw.Write([]byte("\xc2\x9b200~hi\xc2\x9b201~"))
	}()
	waitForPasteEvent(t, scr, true, 2*time.Second)
	waitForPasteEvent(t, scr, false, 2*time.Second)

	if _, err := pw.Write([]byte("\x1b\r")); err != nil {
		t.Fatal(err)
	}
	got := readNextKey(t, scr, 2*time.Second)
	if got.Key() != tcell.KeyEnter || got.Modifiers() != tcell.ModAlt {
		t.Fatalf("after C1 bracketed paste: got key=%v str=%q mod=%v, want KeyEnter+ModAlt", got.Key(), got.Str(), got.Modifiers())
	}

	// 2. Split UTF-8 C1 paste start and end across reads, followed by both single and split Alt+Enter.
	go func() {
		parts := [][]byte{
			{0xC2}, {0x9B}, []byte("200~"),
			[]byte("⚛201~"), // ⚛ (0xE2 0x9A 0x9B) must not terminate paste prematurely
			{0xC2}, {0x9B}, []byte("20"), []byte("1~"),
		}
		for i, part := range parts {
			if i > 0 {
				time.Sleep(5 * time.Millisecond)
			}
			_, _ = pw.Write(part)
		}
	}()
	waitForPasteEvent(t, scr, true, 2*time.Second)
	// Confirm ⚛ and "201~" arrive inside the paste before EventPaste(false).
	for _, want := range []string{"⚛", "2", "0", "1", "~"} {
		ke := readNextKey(t, scr, 2*time.Second)
		if ke.Key() != tcell.KeyRune || ke.Str() != want {
			t.Fatalf("inside C1 paste: got key=%v str=%q, want %q", ke.Key(), ke.Str(), want)
		}
	}
	waitForPasteEvent(t, scr, false, 2*time.Second)

	if _, err := pw.Write([]byte("\x1b\r")); err != nil {
		t.Fatal(err)
	}
	got = readNextKey(t, scr, 2*time.Second)
	if got.Key() != tcell.KeyEnter || got.Modifiers() != tcell.ModAlt {
		t.Fatalf("after split C1 bracketed paste: got key=%v str=%q mod=%v, want KeyEnter+ModAlt", got.Key(), got.Str(), got.Modifiers())
	}

	go func() {
		_, _ = pw.Write([]byte{0x1b})
		time.Sleep(5 * time.Millisecond)
		_, _ = pw.Write([]byte{'\r'})
	}()
	got = readNextKey(t, scr, 2*time.Second)
	if got.Key() != tcell.KeyEnter || got.Modifiers() != tcell.ModAlt {
		t.Fatalf("split Alt+Enter after split C1 bracketed paste: got key=%v str=%q mod=%v, want KeyEnter+ModAlt", got.Key(), got.Str(), got.Modifiers())
	}
}
