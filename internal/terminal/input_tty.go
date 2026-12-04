package terminal

import (
	"os"
	"strings"
	"sync"

	"github.com/gdamore/tcell/v3"
)

type inputScanState int

const (
	inputStateGround inputScanState = iota
	inputStateEscTrailing
	inputStateCSI
	inputStateSS3
	inputStateString    // OSC (]), DCS (P), SOS (X), PM (^), APC (_)
	inputStateStringEsc // saw ESC inside string, waiting for '\' (ST)
)

const bracketedPasteEnd = "\x1b[201~"

// InputTty wraps a tcell.Tty to normalize legacy ESC-prefixed Alt key
// sequences that tcell/v3's VT parser otherwise misclassifies or discards:
//   - ESC CR  (\x1b\r) -> CSI 13;3u (Alt+Enter; tcell otherwise emits Ctrl+Alt+M)
//   - ESC TAB (\x1b\t) -> CSI 9;3u  (Alt+Tab; tcell otherwise emits Shift+Tab, skipped on TERM=linux)
//   - ESC \   (\x1b\)  -> CSI 92;3u (Alt+\; tcell otherwise drops it as an orphaned ST)
//
// Sequences inside CSI, SS3, OSC/DCS/SOS/PM/APC strings, or bracketed paste
// (\x1b[200~ .. \x1b[201~) are never rewritten. Bare ESC at the end of a read is
// forwarded immediately without blocking.
type InputTty struct {
	tcell.Tty
	mu            sync.Mutex
	linuxConsole  bool
	state         inputScanState
	csiBuf        [16]byte
	csiLen        int
	csiTrunc      bool
	inPaste       bool
	pasteEndMatch int
	rawBuf        []byte
	pending       []byte
	pendingErr    error
}

// NewInputTty creates an InputTty normalizing legacy Alt key sequences for the
// given $TERM (falling back to os.Getenv("TERM") when empty).
func NewInputTty(tty tcell.Tty, termName string) *InputTty {
	if termName == "" {
		termName = os.Getenv("TERM")
	}
	return &InputTty{
		Tty:          tty,
		linuxConsole: termName == "linux" || strings.HasPrefix(termName, "linux-"),
	}
}

func (t *InputTty) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()

	if len(t.pending) > 0 {
		return t.drainPendingLocked(p)
	}
	if t.pendingErr != nil {
		err := t.pendingErr
		t.pendingErr = nil
		return 0, err
	}

	if cap(t.rawBuf) < len(p) {
		t.rawBuf = make([]byte, len(p))
	}
	raw := t.rawBuf[:len(p)]
	n, err := t.Tty.Read(raw)
	if n > 0 {
		t.processLocked(raw[:n])
	}
	if len(t.pending) > 0 {
		t.pendingErr = err
		return t.drainPendingLocked(p)
	}
	return 0, err
}

func (t *InputTty) drainPendingLocked(p []byte) (int, error) {
	n := copy(p, t.pending)
	if n < len(t.pending) {
		copy(t.pending, t.pending[n:])
		t.pending = t.pending[:len(t.pending)-n]
		return n, nil
	}
	t.pending = t.pending[:0]
	if cap(t.pending) > 4096 {
		t.pending = nil
	}
	err := t.pendingErr
	t.pendingErr = nil
	return n, err
}

func (t *InputTty) processLocked(raw []byte) {
	out := t.pending
	for i := 0; i < len(raw); i++ {
		b := raw[i]
		if t.inPaste {
			out = append(out, b)
			t.advancePasteEndLocked(b)
			continue
		}
		switch t.state {
		case inputStateGround:
			if b != 0x1b {
				out = append(out, b)
				continue
			}
			if i+1 >= len(raw) {
				out = append(out, 0x1b)
				t.state = inputStateEscTrailing
				continue
			}
			next := raw[i+1]
			switch next {
			case '\r':
				out = append(out, "\x1b[13;3u"...)
				i++
			case '\t':
				if !t.linuxConsole {
					out = append(out, "\x1b[9;3u"...)
				} else {
					out = append(out, 0x1b, '\t')
				}
				i++
			case '\\':
				out = append(out, "\x1b[92;3u"...)
				i++
			case '[':
				out = append(out, 0x1b, '[')
				i++
				t.state = inputStateCSI
				t.csiLen = 0
				t.csiTrunc = false
			case 'O':
				out = append(out, 0x1b, 'O')
				i++
				t.state = inputStateSS3
			case ']', 'P', 'X', '^', '_':
				out = append(out, 0x1b, next)
				i++
				t.state = inputStateString
			case 0x1b:
				// Preserve leading ESC (e.g. ESC ESC [ D for Alt+Left) and let the
				// next iteration inspect the second ESC normally.
				out = append(out, 0x1b)
			default:
				out = append(out, 0x1b, next)
				i++
			}

		case inputStateEscTrailing:
			if b == 0x1b {
				t.state = inputStateGround
				i--
				continue
			}
			out = append(out, b)
			switch b {
			case '[':
				t.state = inputStateCSI
				t.csiLen = 0
				t.csiTrunc = false
			case 'O':
				t.state = inputStateSS3
			case ']', 'P', 'X', '^', '_':
				t.state = inputStateString
			default:
				t.state = inputStateGround
			}

		case inputStateCSI:
			if b == 0x1b {
				t.state = inputStateGround
				i--
				continue
			}
			out = append(out, b)
			if b == '$' && t.csiLen > 0 && t.csiBuf[0] != '?' {
				t.state = inputStateGround
			} else if (b >= 0x30 && b <= 0x3f) || (b >= 0x20 && b <= 0x2f) {
				if t.csiLen < len(t.csiBuf) {
					t.csiBuf[t.csiLen] = b
					t.csiLen++
				} else {
					t.csiTrunc = true
				}
			} else if b >= 0x40 && b <= 0x7e {
				if !t.csiTrunc && b == '~' && string(t.csiBuf[:t.csiLen]) == "200" {
					t.inPaste = true
					t.pasteEndMatch = 0
				}
				t.state = inputStateGround
			} else {
				t.state = inputStateGround
			}

		case inputStateSS3:
			if b == 0x1b {
				t.state = inputStateGround
				i--
				continue
			}
			out = append(out, b)
			if b < 0x30 || b > 0x3f {
				t.state = inputStateGround
			}

		case inputStateString:
			out = append(out, b)
			if b == 0x07 {
				t.state = inputStateGround
			} else if b == 0x1b {
				t.state = inputStateStringEsc
			}

		case inputStateStringEsc:
			out = append(out, b)
			if b == '\\' || b == 0x07 {
				t.state = inputStateGround
			} else if b != 0x1b {
				t.state = inputStateString
			}
		}
	}
	t.pending = out
}

func (t *InputTty) advancePasteEndLocked(b byte) {
	if b == bracketedPasteEnd[t.pasteEndMatch] {
		t.pasteEndMatch++
		if t.pasteEndMatch == len(bracketedPasteEnd) {
			t.inPaste = false
			t.pasteEndMatch = 0
			t.state = inputStateGround
		}
		return
	}
	if b == bracketedPasteEnd[0] {
		t.pasteEndMatch = 1
	} else {
		t.pasteEndMatch = 0
	}
}
