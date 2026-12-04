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
			name:   "bracketed paste untouched even with split markers",
			term:   "xterm-256color",
			chunks: [][]byte{[]byte("\x1b[20"), []byte("0~\x1b\r\x1b\t\x1b\\\x1b[20"), []byte("1~\x1b\r")},
			want:   "\x1b[200~\x1b\r\x1b\t\x1b\\\x1b[201~\x1b[13;3u",
			bufSz:  64,
		},
		{
			name:   "double esc sequences preserved",
			term:   "xterm-256color",
			chunks: [][]byte{[]byte("\x1b\x1b[D"), []byte("\x1b\x1b")},
			want:   "\x1b\x1b[D\x1b\x1b",
			bufSz:  64,
		},
		{
			name:   "trailing bare esc returns immediately without rewrite",
			term:   "xterm-256color",
			chunks: [][]byte{[]byte("\x1b"), []byte("a")},
			want:   "\x1ba",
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
	pr, pw := io.Pipe()
	raw := &pipeTestTTY{r: pr, w: pw}
	inputTTY := NewInputTty(raw, "xterm-256color")
	colorTTY := NewColorTty(inputTTY)

	scr, err := tcell.NewTerminfoScreenFromTty(colorTTY, tcell.OptNegotiation(false))
	if err != nil {
		t.Fatal(err)
	}
	if err := scr.Init(); err != nil {
		t.Fatal(err)
	}
	defer scr.Fini()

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

	var got []*tcell.EventKey
	deadline := time.After(2 * time.Second)
	for len(got) < 3 {
		select {
		case ev := <-scr.EventQ():
			if ke, ok := ev.(*tcell.EventKey); ok {
				got = append(got, ke)
			}
		case <-deadline:
			t.Fatalf("timed out waiting for 3 key events, got %d: %+v", len(got), got)
		}
	}

	if got[0].Key() != tcell.KeyEnter || got[0].Modifiers() != tcell.ModAlt {
		t.Fatalf("legacy Alt+Enter parsed as key=%v mod=%v str=%q, want KeyEnter+ModAlt", got[0].Key(), got[0].Modifiers(), got[0].Str())
	}
	if got[1].Key() != tcell.KeyTab || got[1].Modifiers() != tcell.ModAlt {
		t.Fatalf("legacy Alt+Tab parsed as key=%v mod=%v str=%q, want KeyTab+ModAlt", got[1].Key(), got[1].Modifiers(), got[1].Str())
	}
	if got[2].Key() != tcell.KeyRune || got[2].Str() != `\` || got[2].Modifiers() != tcell.ModAlt {
		t.Fatalf("legacy Alt+\\ parsed as key=%v mod=%v str=%q, want KeyRune(\\)+ModAlt", got[2].Key(), got[2].Modifiers(), got[2].Str())
	}

	colors := colorTTY.DefaultColors()
	if colors.Foreground != tcell.GetColor("#112233") || colors.Background != tcell.GetColor("#445566") {
		t.Fatalf("ColorTty lost OSC 10/11 replies through InputTty: %+v", colors)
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

func TestInputTtyDoesNotBlockOnLoneTrailingEsc(t *testing.T) {
	pr, pw := io.Pipe()
	defer pr.Close()
	defer pw.Close()

	in := NewInputTty(&pipeTestTTY{r: pr, w: pw}, "xterm-256color")
	go func() {
		_, _ = pw.Write([]byte("\x1b"))
	}()

	done := make(chan string, 1)
	go func() {
		buf := make([]byte, 32)
		n, _ := in.Read(buf)
		done <- string(buf[:n])
	}()

	select {
	case s := <-done:
		if s != "\x1b" {
			t.Fatalf("got %q, want lone ESC", s)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("InputTty.Read blocked on lone ESC")
	}

	// Subsequent OSC reply starting with ']' after the split ESC must still be recognized as a string.
	go func() {
		_, _ = pw.Write([]byte("]10;rgb:0000/0000/0000\x1b\\"))
	}()
	buf := make([]byte, 64)
	n, err := in.Read(buf)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(buf[:n]); !strings.HasSuffix(got, "\x1b\\") {
		t.Fatalf("split OSC ST was rewritten: %q", got)
	}
}
