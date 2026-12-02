package terminal

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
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
	defaultSubmitDelay = 60 * time.Millisecond
	inputChunkSize     = 1024
)

// ErrUnbracketedMultiline is returned when SendInput is asked to insert
// multi-line text without submitting into a terminal that has not enabled
// DEC ?2004 bracketed paste mode, unless AllowUnbracketedMultiline is set.
var ErrUnbracketedMultiline = errors.New("target terminal does not have bracketed paste enabled; multi-line input would execute immediately")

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

// Session owns the PTY and emulator. The UI applies output through Feed, so
// rendering and emulator mutations are serialized on the UI event loop.
type Session struct {
	VT             *vt.Emulator
	file           *os.File
	cmd            *exec.Cmd
	done           chan struct{}
	inputDone      chan struct{}
	sendCh         chan inputJob
	sendStop       chan struct{}
	sendDone       chan struct{}
	once           sync.Once
	writeMu        sync.Mutex
	fdMu           sync.RWMutex
	fdClosed       bool
	Width, Height  int
	MouseReporting bool
	BracketedPaste bool
	AltScreen      bool
	Title          string
	mouseModes     map[ansi.Mode]bool
}

func Start(shell, dir string, w, h int, output func([]byte), exited func(error)) (*Session, error) {
	cmd := exec.Command(shell)
	cmd.Dir = dir
	for _, v := range os.Environ() {
		if len(v) >= 5 && v[:5] == "TERM=" {
			continue
		}
		cmd.Env = append(cmd.Env, v)
	}
	cmd.Env = append(cmd.Env, "TERM=xterm-256color", "COLORTERM=truecolor")
	f, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: uint16(w), Rows: uint16(h)})
	if err != nil {
		return nil, err
	}
	s := &Session{
		VT:         vt.NewEmulator(w, h),
		file:       f,
		cmd:        cmd,
		done:       make(chan struct{}),
		inputDone:  make(chan struct{}),
		sendCh:     make(chan inputJob, 32),
		sendStop:   make(chan struct{}),
		sendDone:   make(chan struct{}),
		Width:      w,
		Height:     h,
		mouseModes: map[ansi.Mode]bool{},
	}
	s.VT.SetScrollbackSize(10000)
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
		}
	}
	s.VT.SetCallbacks(vt.Callbacks{
		EnableMode:  func(mode ansi.Mode) { setMode(mode, true) },
		DisableMode: func(mode ansi.Mode) { setMode(mode, false) },
		AltScreen:   func(enabled bool) { s.AltScreen = enabled },
		Title:       func(title string) { s.Title = sanitizeTitle(title) },
	})
	writer := lockedWriter{mu: &s.writeMu, w: f}
	// Replies, key encodings and bracketed paste are emitted by the VT through Read.
	go func() { defer close(s.inputDone); _, _ = io.Copy(writer, s.VT) }()
	go s.runSendLoop(writer)
	go func() {
		buf := make([]byte, 32768)
		for {
			n, e := f.Read(buf)
			if n > 0 {
				output(append([]byte(nil), buf[:n]...))
			}
			if e != nil {
				break
			}
		}
		err := cmd.Wait()
		close(s.done)
		exited(err)
	}()
	return s, nil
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

	job := inputJob{
		payload:     payload,
		submit:      opts.Submit,
		submitDelay: delay,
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

func (s *Session) Feed(p []byte)         { _, _ = s.VT.Write(p) }
func (s *Session) Key(k uv.Key)          { s.VT.SendKey(uv.KeyPressEvent(k)) }
func (s *Session) Paste(text string)     { s.VT.Paste(text) }
func (s *Session) Mouse(m uv.MouseEvent) { s.VT.SendMouse(m) }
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
	s.VT.Resize(w, h)
	return pty.Setsize(s.file, &pty.Winsize{Cols: uint16(w), Rows: uint16(h)})
}
func (s *Session) Close() {
	s.once.Do(func() {
		close(s.sendStop)
		_ = syscall.Kill(-s.cmd.Process.Pid, syscall.SIGHUP)
		s.fdMu.Lock()
		s.fdClosed = true
		_ = s.file.Close()
		s.fdMu.Unlock()
		// Close the pipe before the emulator: vt.Read checks its closed flag
		// without synchronization, so no reader may remain during vt.Close.
		if pipe, ok := s.VT.InputPipe().(io.Closer); ok {
			_ = pipe.Close()
		}
		<-s.inputDone
		<-s.sendDone
		_ = s.VT.Close()
		select {
		case <-s.done:
		case <-time.After(500 * time.Millisecond):
			_ = syscall.Kill(-s.cmd.Process.Pid, syscall.SIGKILL)
			select {
			case <-s.done:
			case <-time.After(time.Second):
			}
		}
	})
}
