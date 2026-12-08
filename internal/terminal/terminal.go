package terminal

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"image/color"
	"io"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/vt"
	"github.com/creack/pty"
)

const (
	defaultSubmitDelay    = 60 * time.Millisecond
	inputChunkSize        = 1024
	defaultScrollbackSize = 10000
	maxPendingOutputBytes = 512 * 1024
	maxOSC52DecodedBytes  = 1024 * 1024
	decModeAltScroll      = ansi.DECMode(1007)
)

// ErrUnbracketedMultiline is returned when SendInput is asked to insert
// multi-line text without submitting into a terminal that has not enabled
// DEC ?2004 bracketed paste mode, unless AllowUnbracketedMultiline is set.
var ErrUnbracketedMultiline = errors.New("target terminal does not have bracketed paste enabled; multi-line input would execute immediately")

// ExitInfo captures a terminal shell's exit code and wait error.
type ExitInfo struct {
	Code int
	Err  error
}

// StartOptions configures a new PTY-backed terminal session.
type StartOptions struct {
	Shell           string
	Args            []string
	Env             []string
	Dir             string
	Width, Height   int
	ScrollbackLines int
	DefaultFG       color.Color
	DefaultBG       color.Color
	// OnDataReady is invoked at most once per coalesced output batch when bytes
	// are buffered and waiting for DrainOutput. Mutually exclusive with OnOutput.
	OnDataReady func()
	// OnOutput delivers raw output chunks directly (legacy callback mode).
	OnOutput    func([]byte)
	OnExited    func(ExitInfo)
	OnBell      func()
	OnClipboard func(string)
}

// InputOptions controls how programmatic text (such as plugin output) is
// delivered to a running PTY session.
type InputOptions struct {
	// BracketedPaste overrides DEC mode ?2004 detection when non-nil.
	// Nil (default) brackets the payload only when the terminal has enabled ?2004.
	BracketedPaste *bool
	// Submit presses Enter (\r) after delivering the text.
	Submit bool
	// SubmitDelay pauses between BracketedPasteEnd and Enter so TUI input boxes
	// finish committing pasted text before receiving submit. Zero uses defaultSubmitDelay.
	SubmitDelay time.Duration
	// Sanitize strips raw ESC sequences and unsafe C0/C1 control characters while
	// keeping tabs, newlines, and valid Unicode text.
	Sanitize bool
	// AllowUnbracketedMultiline permits sending multi-line text when Submit is
	// false and bracketed paste is disabled (only after explicit user confirmation).
	AllowUnbracketedMultiline bool
}

type inputJob struct {
	payload     []byte
	submit      bool
	submitDelay time.Duration
}

type lockedWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (l lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// Backend abstracts the underlying PTY stream so local PTYs and remote SSH
// server PTYs share the exact same VT emulator and UI session behavior.
type Backend interface {
	io.ReadWriteCloser
	Resize(w, h int) error
	Wait() error
	// Inspect returns foreground process metadata for remote backends; local
	// backends return ok=false and use the local OS process table instead.
	Inspect(shell, title string) (Inspection, bool)
}

// Session owns the PTY and emulator. The UI applies output through Feed or
// DrainOutput, so rendering and emulator mutations stay serialized on the UI loop.
type Session struct {
	VT               *vt.Emulator
	file             *os.File
	cmd              *exec.Cmd
	backend          Backend
	done             chan struct{}
	inputDone        chan struct{}
	sendCh           chan inputJob
	sendStop         chan struct{}
	sendDone         chan struct{}
	reapDone         chan struct{}
	once             sync.Once
	reapOnce         sync.Once
	writeMu          sync.Mutex
	fdMu             sync.RWMutex
	fdClosed         bool
	closeFGPGID      int
	closeStart       time.Time
	closeAlive       bool
	closeReapSession bool
	exitSurvivors    map[int]int64
	exitTTYDev       int64
	outMu            sync.Mutex
	outCond          *sync.Cond
	outBuf           []byte
	outPending       bool
	outClosed        bool
	Width, Height    int
	FeedSeq          uint64
	MouseReporting   bool
	BracketedPaste   bool
	AltScreen        bool
	AltScroll        bool
	AppCursorKeys    bool
	FocusReporting   bool
	Title            string
	CWD              string
	mouseModes       map[ansi.Mode]bool
	kittyStacks      [2]kittyStack
	modifyOtherKeys  int
	onBell           func()
	onClipboard      func(string)
}

// Start launches a shell session using the legacy streaming output callback.
func Start(shell, dir string, w, h int, output func([]byte), exited func(error)) (*Session, error) {
	return StartWithOptions(StartOptions{
		Shell:    shell,
		Dir:      dir,
		Width:    w,
		Height:   h,
		OnOutput: output,
		OnExited: func(info ExitInfo) {
			if exited != nil {
				exited(info.Err)
			}
		},
	})
}

// StartWithOptions launches a PTY-backed terminal session with full configuration.
func StartWithOptions(opts StartOptions) (*Session, error) {
	w := max(1, opts.Width)
	h := max(1, opts.Height)
	if w > 65535 {
		w = 65535
	}
	if h > 65535 {
		h = 65535
	}
	shell := opts.Shell
	if shell == "" {
		shell = "/bin/sh"
	}
	scrollback := opts.ScrollbackLines
	if scrollback <= 0 {
		scrollback = defaultScrollbackSize
	}

	cmd := exec.Command(shell, opts.Args...)
	cmd.Dir = opts.Dir
	hasPiOSC52 := false
	for _, v := range os.Environ() {
		if strings.HasPrefix(v, "TERM=") || strings.HasPrefix(v, "COLORTERM=") || strings.HasPrefix(v, "TERM_PROGRAM=") {
			continue
		}
		if strings.HasPrefix(v, "PI_CLIPBOARD_OSC52=") {
			hasPiOSC52 = true
		}
		cmd.Env = append(cmd.Env, v)
	}
	cmd.Env = append(cmd.Env, "TERM=xterm-256color", "COLORTERM=truecolor", "TERM_PROGRAM=SunBook")
	if !hasPiOSC52 {
		// SunBook intercepts child OSC 52 writes and syncs them to the active
		// local/host clipboard (including daemon and web-terminal sessions).
		cmd.Env = append(cmd.Env, "PI_CLIPBOARD_OSC52=1")
	}
	for _, kv := range opts.Env {
		if kv != "" && strings.Contains(kv, "=") && !strings.ContainsRune(kv, 0) {
			cmd.Env = append(cmd.Env, kv)
		}
	}

	f, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: uint16(w), Rows: uint16(h)})
	if err != nil {
		return nil, err
	}
	return startSession(f, cmd, nil, opts), nil
}

// StartBackend attaches a Session to a custom PTY Backend (such as a remote
// PTY multiplexed over SSH) using the legacy streaming output callback.
func StartBackend(b Backend, w, h int, output func([]byte), exited func(error)) (*Session, error) {
	return StartBackendWithOptions(b, StartOptions{
		Width:    w,
		Height:   h,
		OnOutput: output,
		OnExited: func(info ExitInfo) {
			if exited != nil {
				exited(info.Err)
			}
		},
	})
}

// StartBackendWithOptions attaches a Session to a custom PTY Backend with full configuration.
func StartBackendWithOptions(b Backend, opts StartOptions) (*Session, error) {
	if b == nil {
		return nil, errors.New("terminal backend is nil")
	}
	return startSession(nil, nil, b, opts), nil
}

func startSession(f *os.File, cmd *exec.Cmd, backend Backend, opts StartOptions) *Session {
	w := max(1, opts.Width)
	h := max(1, opts.Height)
	if w > 65535 {
		w = 65535
	}
	if h > 65535 {
		h = 65535
	}
	scrollback := opts.ScrollbackLines
	if scrollback <= 0 {
		scrollback = defaultScrollbackSize
	}

	s := &Session{
		VT:          vt.NewEmulator(w, h),
		file:        f,
		cmd:         cmd,
		backend:     backend,
		done:        make(chan struct{}),
		inputDone:   make(chan struct{}),
		sendCh:      make(chan inputJob, 256),
		sendStop:    make(chan struct{}),
		sendDone:    make(chan struct{}),
		reapDone:    make(chan struct{}),
		Width:       w,
		Height:      h,
		AltScroll:   true,
		CWD:         opts.Dir,
		mouseModes:  map[ansi.Mode]bool{},
		onBell:      opts.OnBell,
		onClipboard: opts.OnClipboard,
	}
	s.outCond = sync.NewCond(&s.outMu)
	s.VT.SetScrollbackSize(scrollback)
	if opts.DefaultFG != nil || opts.DefaultBG != nil {
		s.SetDefaultColors(opts.DefaultFG, opts.DefaultBG)
	}
	s.registerHandlers()

	var rw io.ReadWriter = f
	if backend != nil {
		rw = backend
	}
	writer := lockedWriter{mu: &s.writeMu, w: rw}
	// Replies, mouse reports, and VT responses are emitted by the VT through Read.
	go func() { defer close(s.inputDone); _, _ = io.Copy(writer, s.VT) }()
	go s.runSendLoop(writer)
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		buf := make([]byte, 32768)
		for {
			n, e := rw.Read(buf)
			if n > 0 {
				if opts.OnOutput != nil {
					opts.OnOutput(append([]byte(nil), buf[:n]...))
				} else {
					s.enqueueOutput(buf[:n], opts.OnDataReady)
				}
			}
			if e != nil {
				break
			}
		}
	}()
	go func() {
		var waitErr error
		if backend != nil {
			<-readDone
			waitErr = backend.Wait()
		} else if cmd != nil {
			waitErr = cmd.Wait()
			// Snapshot any surviving processes still belonging to this POSIX session
			// right as cmd.Wait() reaps the shell (before closing s.done) so a later
			// Kill/Restart on an already-exited tab can confirm original session
			// ownership without risking PID reuse.
			if cmd.Process != nil && cmd.Process.Pid > 0 {
				shellPID := cmd.Process.Pid
				if survivors := listSessionMembers(shellPID); len(survivors) > 0 {
					s.exitSurvivors = make(map[int]int64, len(survivors))
					for _, m := range survivors {
						if m.pid == shellPID {
							continue
						}
						s.exitSurvivors[m.pid] = m.startTime
						if s.exitTTYDev <= 0 && m.ttyDev > 0 {
							s.exitTTYDev = m.ttyDev
						}
					}
				}
			}
			// Allow trailing PTY output to drain on normal shell exit without letting
			// an orphaned process holding the slave tty block exit notification forever.
			select {
			case <-readDone:
			case <-s.sendStop:
			case <-time.After(100 * time.Millisecond):
			}
		} else {
			<-readDone
		}
		code := 0
		if waitErr != nil {
			var exitErr *exec.ExitError
			if errors.As(waitErr, &exitErr) {
				code = exitErr.ExitCode()
			} else {
				code = -1
			}
		}
		close(s.done)
		if opts.OnExited != nil {
			opts.OnExited(ExitInfo{Code: code, Err: waitErr})
		}
	}()
	return s
}

func (s *Session) registerHandlers() {
	setMode := func(mode ansi.Mode, enabled bool) {
		switch mode {
		case ansi.ModeMouseX10, ansi.ModeMouseNormal, ansi.ModeMouseHighlight, ansi.ModeMouseButtonEvent, ansi.ModeMouseAnyEvent:
			s.mouseModes[mode] = enabled
			s.MouseReporting = false
			for _, on := range s.mouseModes {
				s.MouseReporting = s.MouseReporting || on
			}
		case ansi.ModeBracketedPaste:
			s.BracketedPaste = enabled
		case ansi.ModeCursorKeys:
			s.AppCursorKeys = enabled
		case ansi.ModeFocusEvent:
			s.FocusReporting = enabled
		case decModeAltScroll:
			s.AltScroll = enabled
		}
	}
	s.VT.SetCallbacks(vt.Callbacks{
		EnableMode:  func(mode ansi.Mode) { setMode(mode, true) },
		DisableMode: func(mode ansi.Mode) { setMode(mode, false) },
		AltScreen:   func(enabled bool) { s.AltScreen = enabled },
		Title:       func(title string) { s.Title = sanitizeTitle(title) },
		WorkingDirectory: func(raw string) {
			if p := ParseOSC7Path(raw); p != "" {
				s.CWD = p
			}
		},
		Bell: func() {
			if s.onBell != nil {
				s.onBell()
			}
		},
	})
	// Kitty Keyboard Protocol CSI handlers (main and alt screens have separate stacks).
	activeKitty := func() *kittyStack {
		if s.AltScreen {
			return &s.kittyStacks[1]
		}
		return &s.kittyStacks[0]
	}
	s.VT.RegisterCsiHandler(ansi.Command('>', 0, 'u'), func(params ansi.Params) bool {
		flags, _, _ := params.Param(0, 0)
		activeKitty().push(flags)
		return true
	})
	s.VT.RegisterCsiHandler(ansi.Command('<', 0, 'u'), func(params ansi.Params) bool {
		n, _, _ := params.Param(0, 1)
		activeKitty().pop(n)
		return true
	})
	s.VT.RegisterCsiHandler(ansi.Command('=', 0, 'u'), func(params ansi.Params) bool {
		flags, _, _ := params.Param(0, 0)
		mode, _, _ := params.Param(1, 1)
		activeKitty().set(flags, mode)
		return true
	})
	s.VT.RegisterCsiHandler(ansi.Command('?', 0, 'u'), func(ansi.Params) bool {
		flags := activeKitty().current()
		s.VT.SendText(fmt.Sprintf("\x1b[?%du", flags))
		return true
	})
	// XTerm modifyOtherKeys: CSI > 4 ; level m
	s.VT.RegisterCsiHandler(ansi.Command('>', 0, 'm'), func(params ansi.Params) bool {
		resource, _, ok := params.Param(0, -1)
		if !ok || resource != 4 {
			return false
		}
		level, _, _ := params.Param(1, 0)
		if level < 0 {
			level = 0
		}
		s.modifyOtherKeys = level
		return true
	})
	// XTerm modifyOtherKeys query: CSI ? 4 m -> CSI > 4 ; level m
	s.VT.RegisterCsiHandler(ansi.Command('?', 0, 'm'), func(params ansi.Params) bool {
		resource, _, ok := params.Param(0, -1)
		if !ok || resource != 4 {
			return false
		}
		s.VT.SendText(fmt.Sprintf("\x1b[>4;%dm", s.modifyOtherKeys))
		return true
	})
	// Reset custom protocol & mode mirror state on RIS (ESC c), falling through to vt's fullReset.
	s.VT.RegisterEscHandler('c', func() bool {
		s.kittyStacks[0].reset()
		s.kittyStacks[1].reset()
		s.modifyOtherKeys = 0
		s.AppCursorKeys = false
		s.FocusReporting = false
		s.BracketedPaste = false
		s.AltScroll = true
		clear(s.mouseModes)
		s.MouseReporting = false
		return false
	})
	// OSC 52 write-only clipboard support (never answer '?' read queries).
	s.VT.RegisterOscHandler(52, func(data []byte) bool {
		if s.onClipboard == nil {
			return true
		}
		parts := bytes.SplitN(data, []byte{';'}, 3)
		if len(parts) != 3 {
			return true
		}
		decoded, ok := decodeOSC52Payload(parts[2])
		if !ok {
			return true
		}
		s.onClipboard(decoded)
		return true
	})
}

func (s *Session) enqueueOutput(data []byte, onReady func()) {
	notify := false
	s.outMu.Lock()
	for len(s.outBuf) >= maxPendingOutputBytes && !s.outClosed {
		s.outCond.Wait()
	}
	if !s.outClosed {
		s.outBuf = append(s.outBuf, data...)
		if !s.outPending {
			s.outPending = true
			notify = true
		}
	}
	s.outMu.Unlock()
	if notify && onReady != nil {
		onReady()
	}
}

// DrainOutput returns up to maxBytes of coalesced PTY output waiting to be fed
// into the VT emulator, along with whether additional buffered bytes remain.
func (s *Session) DrainOutput(maxBytes int) ([]byte, bool) {
	if s == nil {
		return nil, false
	}
	if maxBytes <= 0 {
		maxBytes = maxPendingOutputBytes
	}
	s.outMu.Lock()
	if len(s.outBuf) == 0 {
		s.outPending = false
		s.outMu.Unlock()
		return nil, false
	}
	var chunk []byte
	var more bool
	if len(s.outBuf) <= maxBytes {
		chunk = s.outBuf
		s.outBuf = nil
		s.outPending = false
	} else {
		chunk = append([]byte(nil), s.outBuf[:maxBytes]...)
		remaining := copy(s.outBuf, s.outBuf[maxBytes:])
		s.outBuf = s.outBuf[:remaining]
		s.outPending = true
		more = true
	}
	s.outCond.Broadcast()
	s.outMu.Unlock()
	return chunk, more
}

// HasPendingOutput reports whether coalesced PTY output bytes are currently queued.
func (s *Session) HasPendingOutput() bool {
	if s == nil {
		return false
	}
	s.outMu.Lock()
	has := len(s.outBuf) > 0
	s.outMu.Unlock()
	return has
}

func (s *Session) runSendLoop(w io.Writer) {
	defer close(s.sendDone)
	for {
		select {
		case <-s.sendStop:
			return
		case <-s.done:
			return
		case job := <-s.sendCh:
			if !s.writeChunked(w, job.payload) {
				return
			}
			if job.submit {
				if job.submitDelay > 0 {
					timer := time.NewTimer(job.submitDelay)
					select {
					case <-s.sendStop:
						timer.Stop()
						return
					case <-s.done:
						timer.Stop()
						return
					case <-timer.C:
					}
				}
				if !s.writeChunked(w, []byte{'\r'}) {
					return
				}
			}
		}
	}
}

func (s *Session) writeChunked(w io.Writer, data []byte) bool {
	for len(data) > 0 {
		select {
		case <-s.sendStop:
			return false
		case <-s.done:
			return false
		default:
		}
		n := min(len(data), inputChunkSize)
		if _, err := w.Write(data[:n]); err != nil {
			return false
		}
		data = data[n:]
	}
	return true
}

func (s *Session) enqueueJob(job inputJob) error {
	if s == nil {
		return errors.New("terminal session is unavailable")
	}
	select {
	case <-s.sendStop:
		return errors.New("terminal session is closed")
	case <-s.done:
		return errors.New("terminal session has exited")
	case <-s.sendDone:
		return errors.New("terminal input stream is closed")
	default:
	}
	select {
	case <-s.sendStop:
		return errors.New("terminal session is closed")
	case <-s.done:
		return errors.New("terminal session has exited")
	case <-s.sendDone:
		return errors.New("terminal input stream is closed")
	case s.sendCh <- job:
		return nil
	default:
		return errors.New("terminal input queue is full")
	}
}

// SendInput safely delivers text to the running PTY without blocking the UI
// event loop. When bracketed paste is active on the terminal (as in TUI coding
// agents and modern shells), multi-line content is wrapped in \x1b[200~..\x1b[201~
// so it lands in the input box without premature Enter submission.
func (s *Session) SendInput(text string, opts InputOptions) error {
	if s == nil {
		return errors.New("terminal session is unavailable")
	}
	select {
	case <-s.sendStop:
		return errors.New("terminal session is closed")
	case <-s.done:
		return errors.New("terminal session has exited")
	case <-s.sendDone:
		return errors.New("terminal input stream is closed")
	default:
	}

	useBracketed := s.BracketedPaste
	if opts.BracketedPaste != nil {
		useBracketed = *opts.BracketedPaste
	}

	if opts.Sanitize {
		text = SanitizeInput(text)
	} else {
		text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
		if useBracketed {
			text = stripBracketedPasteMarkers(text)
		}
	}
	if opts.Submit {
		text = strings.TrimRight(text, "\n")
	} else if !useBracketed {
		// Prevent trailing newlines from executing a command in a non-bracketed shell.
		text = strings.TrimRight(text, "\n")
		if !opts.AllowUnbracketedMultiline && strings.Contains(text, "\n") {
			return ErrUnbracketedMultiline
		}
	}
	if text == "" && !opts.Submit {
		return errors.New("nothing to send after sanitizing input")
	}

	var payload []byte
	if text != "" {
		if useBracketed {
			payload = make([]byte, 0, len(ansi.BracketedPasteStart)+len(text)+len(ansi.BracketedPasteEnd))
			payload = append(payload, ansi.BracketedPasteStart...)
			payload = append(payload, text...)
			payload = append(payload, ansi.BracketedPasteEnd...)
		} else {
			payload = []byte(text)
		}
	}

	delay := opts.SubmitDelay
	if opts.Submit && useBracketed && delay == 0 {
		delay = defaultSubmitDelay
	}

	return s.enqueueJob(inputJob{
		payload:     payload,
		submit:      opts.Submit,
		submitDelay: delay,
	})
}

// KeyEncodingState returns the current key-encoding mode state for this session.
func (s *Session) KeyEncodingState() KeyEncodingState {
	flags := s.kittyStacks[0].current()
	if s.AltScreen {
		flags = s.kittyStacks[1].current()
	}
	return KeyEncodingState{
		AppCursorKeys:   s.AppCursorKeys,
		KittyFlags:      flags,
		ModifyOtherKeys: s.modifyOtherKeys,
	}
}

func (s *Session) Feed(p []byte) {
	s.FeedSeq++
	_, _ = s.VT.Write(p)
}

// Key encodes and enqueues an interactive key press without blocking the UI loop.
func (s *Session) Key(k uv.Key) {
	if s == nil {
		return
	}
	seq := EncodeKey(k, s.KeyEncodingState())
	if seq == "" {
		return
	}
	_ = s.enqueueJob(inputJob{payload: []byte(seq)})
}

// Paste enqueues user-pasted text asynchronously, wrapping with bracketed paste
// markers when DEC ?2004 is enabled.
func (s *Session) Paste(text string) {
	if s == nil || text == "" {
		return
	}
	var payload []byte
	if s.BracketedPaste {
		clean := stripBracketedPasteMarkers(text)
		payload = make([]byte, 0, len(ansi.BracketedPasteStart)+len(clean)+len(ansi.BracketedPasteEnd))
		payload = append(payload, ansi.BracketedPasteStart...)
		payload = append(payload, clean...)
		payload = append(payload, ansi.BracketedPasteEnd...)
	} else {
		payload = []byte(text)
	}
	_ = s.enqueueJob(inputJob{payload: payload})
}

func decodeOSC52Payload(raw []byte) (string, bool) {
	maxEncoded := base64.StdEncoding.EncodedLen(maxOSC52DecodedBytes)
	cleaned := make([]byte, 0, min(len(raw), maxEncoded))
	for _, b := range raw {
		switch b {
		case ' ', '\t', '\r', '\n':
			continue
		}
		if len(cleaned) >= maxEncoded {
			return "", false
		}
		cleaned = append(cleaned, b)
	}
	if len(cleaned) == 0 || bytes.Equal(cleaned, []byte("?")) {
		return "", false
	}
	decoded, err := base64.StdEncoding.DecodeString(string(cleaned))
	if err != nil && !bytes.ContainsRune(cleaned, '=') {
		decoded, err = base64.RawStdEncoding.DecodeString(string(cleaned))
	}
	if err != nil || len(decoded) == 0 || len(decoded) > maxOSC52DecodedBytes {
		return "", false
	}
	return string(decoded), true
}

func (s *Session) Mouse(m uv.MouseEvent) {
	if s == nil || s.VT == nil || !s.MouseReporting {
		return
	}
	switch ev := m.(type) {
	case uv.MouseReleaseEvent:
		if !s.mouseModes[ansi.ModeMouseNormal] &&
			!s.mouseModes[ansi.ModeMouseHighlight] &&
			!s.mouseModes[ansi.ModeMouseButtonEvent] &&
			!s.mouseModes[ansi.ModeMouseAnyEvent] {
			return
		}
	case uv.MouseMotionEvent:
		if ev.Button == uv.MouseNone {
			if !s.mouseModes[ansi.ModeMouseAnyEvent] {
				return
			}
		} else if !s.mouseModes[ansi.ModeMouseButtonEvent] && !s.mouseModes[ansi.ModeMouseAnyEvent] {
			return
		}
	}
	s.VT.SendMouse(m)
}

// Focus notifies the child terminal of focus gain if DEC ?1004 is active.
func (s *Session) Focus() {
	if s != nil && s.FocusReporting {
		_ = s.enqueueJob(inputJob{payload: []byte(ansi.Focus)})
	}
}

// Blur notifies the child terminal of focus loss if DEC ?1004 is active.
func (s *Session) Blur() {
	if s != nil && s.FocusReporting {
		_ = s.enqueueJob(inputJob{payload: []byte(ansi.Blur)})
	}
}

// SetDefaultColors updates the VT emulator's default foreground and background
// colors so OSC 10/11 queries from child TUIs match the active SunBook theme.
func (s *Session) SetDefaultColors(fg, bg color.Color) {
	if s == nil || s.VT == nil {
		return
	}
	if fg != nil {
		s.VT.SetDefaultForegroundColor(fg)
	}
	if bg != nil {
		s.VT.SetDefaultBackgroundColor(bg)
	}
}

// ClearScrollback wipes the main-screen scrollback buffer.
func (s *Session) ClearScrollback() {
	if s != nil && s.VT != nil {
		s.FeedSeq++
		s.VT.ClearScrollback()
	}
}

// SetScrollbackSize updates the maximum number of retained scrollback lines.
func (s *Session) SetScrollbackSize(maxLines int) {
	if s != nil && s.VT != nil && maxLines > 0 {
		s.FeedSeq++
		s.VT.SetScrollbackSize(maxLines)
	}
}

// IsShellIdle reports whether the shell itself currently owns the PTY foreground
// process group (fast single TIOCGPGRP ioctl, no process-table scan).
func (s *Session) IsShellIdle() bool {
	if s == nil || s.cmd == nil || s.cmd.Process == nil {
		return false
	}
	shellPID := s.cmd.Process.Pid
	if shellPID <= 0 {
		return false
	}
	s.fdMu.RLock()
	var pgid int
	if !s.fdClosed && s.file != nil {
		pgid = foregroundPGID(s.file.Fd())
	}
	s.fdMu.RUnlock()
	return pgid > 0 && pgid == shellPID
}

func (s *Session) Resize(w, h int) error {
	w = max(1, w)
	h = max(1, h)
	if w == s.Width && h == s.Height {
		return nil
	}
	if w > 65535 || h > 65535 {
		return fmt.Errorf("terminal dimensions too large")
	}
	s.Width = w
	s.Height = h
	s.FeedSeq++
	s.VT.Resize(w, h)
	s.fdMu.RLock()
	closed := s.fdClosed
	file := s.file
	backend := s.backend
	s.fdMu.RUnlock()
	if closed {
		return nil
	}
	if backend != nil {
		return backend.Resize(w, h)
	}
	if file == nil {
		return nil
	}
	return pty.Setsize(file, &pty.Winsize{Cols: uint16(w), Rows: uint16(h)})
}

func (s *Session) detachIO() {
	s.once.Do(func() {
		close(s.sendStop)
		s.outMu.Lock()
		s.outClosed = true
		s.outBuf = nil
		s.outPending = false
		s.outCond.Broadcast()
		s.outMu.Unlock()

		if s.backend != nil {
			s.fdMu.Lock()
			s.fdClosed = true
			s.fdMu.Unlock()
			_ = s.backend.Close()
		} else {
			var shellPID, fgPGID int
			if s.cmd != nil && s.cmd.Process != nil {
				shellPID = s.cmd.Process.Pid
			}

			s.fdMu.Lock()
			if !s.fdClosed && s.file != nil {
				fgPGID = foregroundPGID(s.file.Fd())
			}
			s.closeFGPGID = fgPGID
			s.fdMu.Unlock()

			s.closeStart = time.Now()
			select {
			case <-s.done:
				// Shell already exited before Kill/Restart. While our PTY master fd is
				// still open, check whether any survivors recorded at shell exit still
				// belong to this original POSIX session and start graceful SIGHUP.
				if shellPID > 0 && len(s.exitSurvivors) > 0 {
					if confirmed := filterConfirmedSessionMembers(shellPID, listSessionMembers(shellPID), s.exitSurvivors, s.exitTTYDev); len(confirmed) > 0 {
						s.closeReapSession = true
						signalMembers(confirmed, syscall.SIGHUP)
					}
				}
			default:
				s.closeAlive = true
				s.closeReapSession = true
				if shellPID > 0 {
					_ = syscall.Kill(-shellPID, syscall.SIGHUP)
				}
				if fgPGID > 0 && fgPGID != shellPID {
					_ = syscall.Kill(-fgPGID, syscall.SIGHUP)
				}
			}

			s.fdMu.Lock()
			s.fdClosed = true
			if s.file != nil {
				_ = s.file.Close()
			}
			s.fdMu.Unlock()
		}

		// Close the pipe before the emulator: vt.Read checks its closed flag
		// without synchronization, so no reader may remain during vt.Close.
		if pipe, ok := s.VT.InputPipe().(io.Closer); ok {
			_ = pipe.Close()
		}
		<-s.inputDone
		<-s.sendDone
		_ = s.VT.Close()
	})
}

type sessionMember struct {
	pid       int
	ppid      int
	pgrp      int
	startTime int64 // opaque per-OS kernel creation timestamp (0 if unavailable)
	ttyDev    int64 // controlling terminal device ID (<=0 if none/unavailable)
}

// filterConfirmedSessionMembers verifies that current members of session sid
// still belong to the original terminal session after its shell leader already
// exited. It rejects the session if pid==sid reappeared (leader PID recycled)
// or if no member matches either a recorded (pid, startTime) survivor or the
// original PTY controlling terminal device.
func filterConfirmedSessionMembers(sid int, members []sessionMember, knownSurvivors map[int]int64, knownTTYDev int64) []sessionMember {
	if sid <= 0 || len(members) == 0 || len(knownSurvivors) == 0 {
		return nil
	}
	confirmed := false
	for _, m := range members {
		if m.pid == sid {
			return nil
		}
		if wantStart, ok := knownSurvivors[m.pid]; ok && wantStart > 0 && m.startTime == wantStart {
			confirmed = true
		} else if knownTTYDev > 0 && m.ttyDev == knownTTYDev {
			confirmed = true
		}
	}
	if !confirmed {
		return nil
	}
	return members
}

func orderSessionMembersParentsFirst(members []sessionMember) []sessionMember {
	if len(members) <= 1 {
		return members
	}
	byPID := make(map[int]sessionMember, len(members))
	for _, m := range members {
		byPID[m.pid] = m
	}
	depth := func(pid int) int {
		d := 0
		cur := pid
		for d < len(members) {
			m, ok := byPID[cur]
			if !ok || m.ppid <= 0 || m.ppid == cur {
				break
			}
			if _, parentInSession := byPID[m.ppid]; !parentInSession {
				break
			}
			cur = m.ppid
			d++
		}
		return d
	}
	ordered := append([]sessionMember(nil), members...)
	sort.Slice(ordered, func(i, j int) bool {
		di, dj := depth(ordered[i].pid), depth(ordered[j].pid)
		if di != dj {
			return di < dj
		}
		return ordered[i].pid < ordered[j].pid
	})
	return ordered
}

// signalMembers delivers sig to the given session members (signaling process
// groups first in parent-before-child order so a parent shell cannot react to
// a child dying before being signaled itself).
func signalMembers(members []sessionMember, sig syscall.Signal) bool {
	ordered := orderSessionMembersParentsFirst(members)
	if len(ordered) == 0 {
		return false
	}
	seenPGRP := make(map[int]bool, len(ordered))
	for _, m := range ordered {
		if m.pgrp > 0 && !seenPGRP[m.pgrp] {
			seenPGRP[m.pgrp] = true
			_ = syscall.Kill(-m.pgrp, sig)
		}
	}
	for _, m := range ordered {
		_ = syscall.Kill(m.pid, sig)
	}
	return true
}

func activeSessionMembers(sid int, shellExited bool) []sessionMember {
	members := listSessionMembers(sid)
	if len(members) == 0 {
		return nil
	}
	if shellExited {
		for _, m := range members {
			if m.pid == sid {
				return nil
			}
		}
	}
	return members
}

func (s *Session) reapProcess() {
	s.reapOnce.Do(func() {
		defer close(s.reapDone)
		if s.backend != nil {
			select {
			case <-s.done:
			case <-time.After(time.Second):
			}
			return
		}
		shellPID := 0
		if s.cmd != nil && s.cmd.Process != nil {
			shellPID = s.cmd.Process.Pid
		}
		if shellPID <= 0 || !s.closeReapSession {
			select {
			case <-s.done:
			case <-time.After(time.Second):
			}
			return
		}

		graceDeadline := s.closeStart.Add(500 * time.Millisecond)
		shellExited := !s.closeAlive
		if !shellExited {
			select {
			case <-s.done:
				shellExited = true
			default:
			}
			// Deliver SIGHUP to any remaining background process groups in this
			// session as well (detachIO already signaled -shellPID and -fgPGID).
			signalMembers(activeSessionMembers(shellPID, shellExited), syscall.SIGHUP)
		}

		// Wait up to the SIGHUP grace period for both the shell (s.done) and all
		// session descendants to exit cleanly. Shell exit notification alone does
		// not finish cleanup if background processes remain in the session.
		for {
			if !shellExited {
				remaining := time.Until(graceDeadline)
				if remaining <= 0 {
					break
				}
				timer := time.NewTimer(remaining)
				select {
				case <-s.done:
					timer.Stop()
					shellExited = true
				case <-timer.C:
				}
				if !shellExited {
					break
				}
			}
			if len(activeSessionMembers(shellPID, true)) == 0 {
				return
			}
			remaining := time.Until(graceDeadline)
			if remaining <= 0 {
				break
			}
			time.Sleep(min(25*time.Millisecond, remaining))
		}

		// Grace period expired with either the shell or session descendants still
		// alive: escalate to SIGKILL and wait until the entire session is gone.
		killDeadline := time.Now().Add(time.Second)
		for {
			if !shellExited {
				select {
				case <-s.done:
					shellExited = true
				default:
				}
			}
			if !shellExited {
				_ = syscall.Kill(-shellPID, syscall.SIGKILL)
				if s.closeFGPGID > 0 && s.closeFGPGID != shellPID {
					_ = syscall.Kill(-s.closeFGPGID, syscall.SIGKILL)
				}
			}
			alive := signalMembers(activeSessionMembers(shellPID, shellExited), syscall.SIGKILL)
			if shellExited && !alive {
				return
			}
			remaining := time.Until(killDeadline)
			if remaining <= 0 {
				return
			}
			step := min(20*time.Millisecond, remaining)
			if !shellExited {
				timer := time.NewTimer(step)
				select {
				case <-s.done:
					timer.Stop()
					shellExited = true
				case <-timer.C:
				}
			} else {
				time.Sleep(step)
			}
		}
	})
}

// Close detaches I/O, closes the VT emulator, and synchronously waits for the
// shell process group to exit (escalating to SIGKILL after 500ms).
func (s *Session) Close() {
	if s == nil {
		return
	}
	s.detachIO()
	s.reapProcess()
}

// CloseAsync immediately detaches I/O and closes the VT emulator so the UI
// stays responsive, then finishes SIGHUP/SIGKILL process reaping in the background.
// The returned channel closes once reaping finishes.
func (s *Session) CloseAsync() <-chan struct{} {
	if s == nil {
		ch := make(chan struct{})
		close(ch)
		return ch
	}
	s.detachIO()
	go s.reapProcess()
	return s.reapDone
}
