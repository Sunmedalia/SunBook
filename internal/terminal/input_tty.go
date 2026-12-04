package terminal

import (
	"io"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/gdamore/tcell/v3"
)

type inputScanState int

const (
	inputStateGround inputScanState = iota
	inputStateCSI
	inputStateLnx       // Linux console F-key: ESC [ [ <byte>
	inputStateSS2       // ESC N <byte>
	inputStateSS3       // ESC O <params?> <byte>
	inputStateString    // OSC (]), DCS/XDA (P), SOS (X), PM (^), APC (_)
	inputStateStringEsc // saw ESC inside string, waiting for '\' or BEL
)

type pasteEndState int

const (
	pasteEndNone  pasteEndState = iota
	pasteEndEsc                 // saw ESC, expecting '['
	pasteEnd2                   // saw CSI introducer (ESC [ or U+009B), expecting '2'
	pasteEnd0                   // saw "CSI 2", expecting '0'
	pasteEnd1                   // saw "CSI 20", expecting '1'
	pasteEndTilde               // saw "CSI 201", expecting '~'
)

const (
	// Match tcell/v3's escape and incomplete-sequence timeouts (input.go).
	defaultInputEscapeTimeout = 50 * time.Millisecond
	windowsInputEscapeTimeout = 125 * time.Millisecond
	defaultInputSeqTimeout    = time.Second
)

func defaultEscapeTimeoutFor(goos string) time.Duration {
	if delay, err := strconv.Atoi(os.Getenv("TCELL_ESCDELAY")); err == nil && delay > 0 {
		return time.Duration(delay) * time.Millisecond
	}
	if goos == "windows" {
		return windowsInputEscapeTimeout
	}
	return defaultInputEscapeTimeout
}

type inputReadResult struct {
	data []byte
	err  error
}

// InputTty wraps a tcell.Tty to normalize legacy ESC-prefixed Alt key
// sequences that tcell/v3's VT parser otherwise misclassifies or discards:
//   - ESC CR  (\x1b\r) -> CSI 13;3u (Alt+Enter; tcell otherwise emits Ctrl+Alt+M)
//   - ESC TAB (\x1b\t) -> CSI 9;3u  (Alt+Tab; tcell otherwise emits Shift+Tab, skipped on TERM=linux)
//   - ESC \   (\x1b\)  -> CSI 92;3u (Alt+\; tcell otherwise drops it as an orphaned ST)
//
// Sequences inside CSI, SS2/SS3, OSC/DCS/SOS/PM/APC strings, or bracketed paste
// (\x1b[200~ .. \x1b[201~) are never rewritten. Ambiguous trailing ground-state
// ESC bytes wait up to tcell's escape timeout before resolving to CSI 27 u
// (or CSI 27;3u for double ESC), so split reads still normalize without adding
// latency to standalone Escape. Incomplete escape sequences reset on tcell's
// 1-second sequence timeout so keys sent after an incomplete introducer (such
// as legacy Alt+Shift+P -> ESC P) resume normalizing once tcell recovers.
type InputTty struct {
	tcell.Tty
	mu sync.Mutex

	linuxConsole bool
	escTimeout   time.Duration
	seqTimeout   time.Duration
	nowFn        func() time.Time

	state        inputScanState
	stateTime    time.Time
	csiBuf       [16]byte
	csiLen       int
	csiTrunc     bool
	csiHasInterm bool
	inPaste      bool
	pasteEnd     pasteEndState
	utfBuf       [utf8.UTFMax]byte
	utfLen       int

	heldEsc   int // 0, 1, or 2 ground-state ESC bytes awaiting disambiguation
	heldEscAt time.Time

	rawBuf     []byte
	pending    []byte
	pendingErr error

	// Single on-demand in-flight underlying read reused after ESC timeouts.
	inFlight chan inputReadResult

	// drainMu guards drainCh so Drain/Stop/Close can wake a waiting Read
	// without acquiring mu.
	drainMu sync.Mutex
	drainCh chan struct{}
	drained bool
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
		escTimeout:   defaultEscapeTimeoutFor(runtime.GOOS),
		seqTimeout:   defaultInputSeqTimeout,
		nowFn:        time.Now,
		drainCh:      make(chan struct{}),
	}
}

func (t *InputTty) now() time.Time {
	if t.nowFn != nil {
		return t.nowFn()
	}
	return time.Now()
}

func (t *InputTty) drainChan() <-chan struct{} {
	t.drainMu.Lock()
	defer t.drainMu.Unlock()
	if t.drainCh == nil {
		t.drainCh = make(chan struct{})
	}
	return t.drainCh
}

func (t *InputTty) signalDrain() {
	t.drainMu.Lock()
	if t.drainCh == nil {
		t.drainCh = make(chan struct{})
	}
	if !t.drained {
		close(t.drainCh)
		t.drained = true
	}
	t.drainMu.Unlock()
}

func (t *InputTty) resetDrain() {
	t.drainMu.Lock()
	t.drainCh = make(chan struct{})
	t.drained = false
	t.drainMu.Unlock()
}

func (t *InputTty) Start() error {
	t.mu.Lock()
	t.resetDrain()
	t.resetSequenceStateLocked()
	t.inPaste = false
	t.pasteEnd = pasteEndNone
	t.utfLen = 0
	t.heldEsc = 0
	t.heldEscAt = time.Time{}
	t.pending = t.pending[:0]
	t.pendingErr = nil
	t.inFlight = nil
	t.mu.Unlock()
	return t.Tty.Start()
}

func (t *InputTty) Drain() error {
	t.signalDrain()
	return t.Tty.Drain()
}

func (t *InputTty) Stop() error {
	t.signalDrain()
	return t.Tty.Stop()
}

func (t *InputTty) Close() error {
	t.signalDrain()
	return t.Tty.Close()
}

func (t *InputTty) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()

	for {
		if len(t.pending) > 0 {
			return t.drainPendingLocked(p)
		}
		if t.pendingErr != nil {
			if t.heldEsc > 0 {
				t.flushRawEscLocked()
				return t.drainPendingLocked(p)
			}
			err := t.pendingErr
			t.pendingErr = nil
			return 0, err
		}

		if t.heldEsc > 0 {
			t.waitHeldEscLocked(len(p))
			continue
		}

		data, err, drained := t.readNextLocked(len(p))
		if drained {
			return 0, io.EOF
		}
		if len(data) > 0 {
			t.processLocked(data, t.now())
		}
		if err != nil {
			t.pendingErr = err
			if t.heldEsc > 0 {
				t.flushRawEscLocked()
			}
			if len(t.pending) > 0 {
				return t.drainPendingLocked(p)
			}
			t.pendingErr = nil
			return 0, err
		}
		if len(t.pending) > 0 {
			return t.drainPendingLocked(p)
		}
		if t.heldEsc > 0 {
			continue
		}
		return 0, nil
	}
}

func (t *InputTty) startInFlightLocked(maxBytes int) chan inputReadResult {
	if t.inFlight != nil {
		return t.inFlight
	}
	if maxBytes <= 0 {
		maxBytes = 128
	}
	ch := make(chan inputReadResult, 1)
	t.inFlight = ch
	tty := t.Tty
	go func() {
		buf := make([]byte, maxBytes)
		n, err := tty.Read(buf)
		var data []byte
		if n > 0 {
			data = buf[:n]
		}
		ch <- inputReadResult{data: data, err: err}
	}()
	return ch
}

func (t *InputTty) readNextLocked(maxBytes int) (data []byte, err error, drained bool) {
	drainCh := t.drainChan()
	if t.inFlight != nil {
		ch := t.inFlight
		select {
		case res := <-ch:
			t.inFlight = nil
			return res.data, res.err, false
		case <-drainCh:
			return nil, nil, true
		}
	}
	select {
	case <-drainCh:
		return nil, nil, true
	default:
	}
	if cap(t.rawBuf) < maxBytes {
		t.rawBuf = make([]byte, maxBytes)
	}
	raw := t.rawBuf[:maxBytes]
	n, err := t.Tty.Read(raw)
	if n > 0 {
		return raw[:n], err, false
	}
	return nil, err, false
}

func (t *InputTty) waitHeldEscLocked(maxBytes int) {
	drainCh := t.drainChan()
	select {
	case <-drainCh:
		t.flushRawEscLocked()
		return
	default:
	}

	remaining := t.escTimeout - t.now().Sub(t.heldEscAt)
	if remaining <= 0 {
		t.flushTimedOutEscLocked()
		return
	}

	ch := t.startInFlightLocked(maxBytes)
	select {
	case res := <-ch:
		t.inFlight = nil
		t.handleHeldEscResultLocked(res)
		return
	default:
	}

	timer := time.NewTimer(remaining)
	defer timer.Stop()

	select {
	case res := <-ch:
		t.inFlight = nil
		t.handleHeldEscResultLocked(res)
	case <-timer.C:
		select {
		case res := <-ch:
			t.inFlight = nil
			t.handleHeldEscResultLocked(res)
		default:
			t.flushTimedOutEscLocked()
		}
	case <-drainCh:
		t.flushRawEscLocked()
	}
}

func (t *InputTty) handleHeldEscResultLocked(res inputReadResult) {
	if len(res.data) > 0 {
		t.processLocked(res.data, t.now())
	}
	if res.err != nil {
		t.pendingErr = res.err
		if t.heldEsc > 0 {
			t.flushRawEscLocked()
		}
		return
	}
	if len(res.data) == 0 && t.heldEsc > 0 {
		// Underlying TTY returned (0, nil) (e.g. non-blocking drain); flush raw ESC.
		t.flushRawEscLocked()
	}
}

func (t *InputTty) flushTimedOutEscLocked() {
	switch t.heldEsc {
	case 1:
		t.pending = append(t.pending, "\x1b[27u"...)
	case 2:
		t.pending = append(t.pending, "\x1b[27;3u"...)
	}
	t.heldEsc = 0
}

func (t *InputTty) flushRawEscLocked() {
	for t.heldEsc > 0 {
		t.pending = append(t.pending, 0x1b)
		t.heldEsc--
	}
}

func (t *InputTty) resetSequenceStateLocked() {
	t.state = inputStateGround
	t.stateTime = time.Time{}
	t.csiLen = 0
	t.csiTrunc = false
	t.csiHasInterm = false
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

func (t *InputTty) applyDecodedHighRuneLocked(r rune, now time.Time) {
	if r >= 0xA0 {
		t.resetSequenceStateLocked()
		return
	}
	if r < 0x80 {
		return
	}
	// Match tcell/v3's ISO 2022 C1 handling (input.go:605-697): any rune in
	// U+0080..U+009F enters istEsc and dispatches r-0x40 as the introducer byte.
	t.resetSequenceStateLocked()
	switch byte(r - 0x40) {
	case '[':
		t.state = inputStateCSI
		t.stateTime = now
	case 'O':
		t.state = inputStateSS3
		t.stateTime = now
	case 'N':
		t.state = inputStateSS2
		t.stateTime = now
	case ']', 'P', 'X', '^', '_':
		t.state = inputStateString
		t.stateTime = now
	default:
		// Includes ST (U+009C -> '\') and non-introducer C1 controls, which
		// return tcell's parser to istInit.
	}
}

func (t *InputTty) processLocked(raw []byte, now time.Time) {
	if !t.inPaste && t.state != inputStateGround && !t.stateTime.IsZero() && now.Sub(t.stateTime) >= t.seqTimeout {
		t.resetSequenceStateLocked()
	}

	out := t.pending
	for i := 0; i < len(raw); i++ {
		b := raw[i]

		if t.utfLen > 0 {
			if b&0xC0 == 0x80 {
				out = append(out, b)
				t.utfBuf[t.utfLen] = b
				t.utfLen++
				if utf8.FullRune(t.utfBuf[:t.utfLen]) || t.utfLen == len(t.utfBuf) {
					r, size := utf8.DecodeRune(t.utfBuf[:t.utfLen])
					t.utfLen = 0
					if !(r == utf8.RuneError && size == 1) {
						if t.inPaste {
							t.advancePasteEndHighRuneLocked(r)
						} else {
							t.applyDecodedHighRuneLocked(r, now)
						}
					}
				}
				continue
			}
			// Truncated/invalid UTF-8 prefix before a non-continuation byte.
			t.utfLen = 0
		}

		if b >= 0x80 {
			if t.inPaste {
				t.pasteEnd = pasteEndNone
			} else {
				for t.heldEsc > 0 {
					out = append(out, 0x1b)
					t.heldEsc--
				}
			}
			out = append(out, b)
			if b >= 0xC2 && b <= 0xF4 {
				t.utfBuf[0] = b
				t.utfLen = 1
			} else if b < 0xA0 {
				if t.inPaste {
					t.advancePasteEndHighRuneLocked(rune(b))
				} else {
					t.applyDecodedHighRuneLocked(rune(b), now)
				}
			}
			continue
		}

		if t.inPaste {
			out = append(out, b)
			t.advancePasteEndASCIILocked(b)
			continue
		}

		switch t.state {
		case inputStateGround:
			if t.heldEsc == 0 {
				if b != 0x1b {
					out = append(out, b)
					continue
				}
				t.heldEsc = 1
				t.heldEscAt = now
				continue
			}
			if b == 0x1b {
				if t.heldEsc < 2 {
					t.heldEsc++
				} else {
					out = append(out, "\x1b[27u"...)
				}
				t.heldEscAt = now
				continue
			}
			escCount := t.heldEsc
			t.heldEsc = 0
			if escCount == 2 {
				out = append(out, 0x1b)
			}
			switch b {
			case '\r':
				out = append(out, "\x1b[13;3u"...)
			case '\t':
				if !t.linuxConsole {
					out = append(out, "\x1b[9;3u"...)
				} else {
					out = append(out, 0x1b, '\t')
				}
			case '\\':
				out = append(out, "\x1b[92;3u"...)
			case '[':
				out = append(out, 0x1b, '[')
				t.state = inputStateCSI
				t.stateTime = now
				t.csiLen = 0
				t.csiTrunc = false
				t.csiHasInterm = false
			case 'O':
				out = append(out, 0x1b, 'O')
				t.state = inputStateSS3
				t.stateTime = now
			case 'N':
				out = append(out, 0x1b, 'N')
				t.state = inputStateSS2
				t.stateTime = now
			case ']', 'P', 'X', '^', '_':
				out = append(out, 0x1b, b)
				t.state = inputStateString
				t.stateTime = now
			default:
				out = append(out, 0x1b, b)
			}

		case inputStateCSI:
			if b == 0x1b {
				t.resetSequenceStateLocked()
				t.heldEsc = 1
				t.heldEscAt = now
				continue
			}
			out = append(out, b)
			t.stateTime = now
			if b == '$' && t.csiLen > 0 && t.csiBuf[0] != '?' {
				t.resetSequenceStateLocked()
			} else if b >= 0x30 && b <= 0x3f {
				if t.csiLen < len(t.csiBuf) {
					t.csiBuf[t.csiLen] = b
					t.csiLen++
				} else {
					t.csiTrunc = true
				}
			} else if b >= 0x20 && b <= 0x2f {
				t.csiHasInterm = true
			} else if b >= 0x40 && b <= 0x7f {
				if b == '[' && t.csiLen == 0 && !t.csiTrunc && !t.csiHasInterm {
					t.state = inputStateLnx
				} else {
					if !t.csiTrunc && !t.csiHasInterm && b == '~' && string(t.csiBuf[:t.csiLen]) == "200" {
						t.inPaste = true
						t.pasteEnd = pasteEndNone
					}
					t.resetSequenceStateLocked()
				}
			} else {
				t.resetSequenceStateLocked()
			}

		case inputStateLnx, inputStateSS2:
			out = append(out, b)
			t.resetSequenceStateLocked()

		case inputStateSS3:
			if b == 0x1b {
				t.resetSequenceStateLocked()
				t.heldEsc = 1
				t.heldEscAt = now
				continue
			}
			out = append(out, b)
			if b >= 0x30 && b <= 0x3f {
				t.stateTime = now
			} else {
				t.resetSequenceStateLocked()
			}

		case inputStateString:
			out = append(out, b)
			if b == 0x07 {
				t.resetSequenceStateLocked()
			} else if b == 0x1b {
				t.state = inputStateStringEsc
				t.stateTime = now
			} else {
				t.stateTime = now
			}

		case inputStateStringEsc:
			out = append(out, b)
			if b == '\\' || b == 0x07 {
				t.resetSequenceStateLocked()
			} else {
				t.state = inputStateString
				t.stateTime = now
			}
		}
	}
	t.pending = out
}

func (t *InputTty) advancePasteEndHighRuneLocked(r rune) {
	if r == 0x9B {
		t.pasteEnd = pasteEnd2
		return
	}
	t.pasteEnd = pasteEndNone
}

func (t *InputTty) advancePasteEndASCIILocked(b byte) {
	if b == 0x1b {
		t.pasteEnd = pasteEndEsc
		return
	}
	switch t.pasteEnd {
	case pasteEndEsc:
		if b == '[' {
			t.pasteEnd = pasteEnd2
			return
		}
	case pasteEnd2:
		if b == '2' {
			t.pasteEnd = pasteEnd0
			return
		}
	case pasteEnd0:
		if b == '0' {
			t.pasteEnd = pasteEnd1
			return
		}
	case pasteEnd1:
		if b == '1' {
			t.pasteEnd = pasteEndTilde
			return
		}
	case pasteEndTilde:
		if b == '~' {
			t.inPaste = false
			t.pasteEnd = pasteEndNone
			t.resetSequenceStateLocked()
			return
		}
	}
	t.pasteEnd = pasteEndNone
}
