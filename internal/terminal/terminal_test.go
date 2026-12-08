package terminal

import (
	"image/color"
	"io"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	uv "github.com/charmbracelet/ultraviolet"
)

func TestPTYInteractiveResizeAndInterrupt(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX /bin/sh PTY test")
	}
	output := make(chan []byte, 256)
	exited := make(chan error, 1)
	s, e := Start("/bin/sh", t.TempDir(), 80, 12, func(p []byte) { output <- p }, func(e error) { exited <- e })
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	wait := func(needle string) {
		t.Helper()
		deadline := time.NewTimer(5 * time.Second)
		defer deadline.Stop()
		var raw strings.Builder
		for {
			select {
			case p := <-output:
				s.Feed(p)
				raw.Write(p)
				if strings.Contains(strings.Join(strings.Fields(raw.String()), " "), needle) {
					return
				}
			case e := <-exited:
				t.Fatal("early exit", e)
			case <-deadline.C:
				t.Fatalf("no %q in %q", needle, raw.String())
			}
		}
	}
	s.Paste("printf '\\033[31mHELLO_%s\\033[0m\\n' ANSI\n")
	wait("HELLO_ANSI")
	if !strings.Contains(s.VT.String(), "HELLO_ANSI") {
		t.Fatal("VT did not render output")
	}
	if e = s.Resize(91, 17); e != nil {
		t.Fatal(e)
	}
	s.Paste("stty size\n")
	wait("17 91")
	s.Paste("sleep 20\n")
	time.Sleep(100 * time.Millisecond)
	s.Key(uv.Key{Code: 'c', Mod: uv.ModCtrl})
	s.Paste("printf 'INTERRUPTED_%s\\n' OK\n")
	wait("INTERRUPTED_OK")
	s.Paste("exit\n")
	select {
	case <-exited:
	case <-time.After(3 * time.Second):
		t.Fatal("shell did not exit")
	}
}

func TestPTYMouseReporting(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX /bin/sh PTY test")
	}
	out := make(chan []byte, 128)
	s, e := Start("/bin/sh", t.TempDir(), 80, 12, func(p []byte) { out <- p }, func(error) {})
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	wait := func(needle string) {
		t.Helper()
		var raw strings.Builder
		deadline := time.After(4 * time.Second)
		for {
			select {
			case p := <-out:
				s.Feed(p)
				raw.Write(p)
				if strings.Contains(strings.Join(strings.Fields(raw.String()), " "), needle) {
					return
				}
			case <-deadline:
				t.Fatalf("missing %q in %q", needle, raw.String())
			}
		}
	}
	s.Paste("stty raw -echo; printf 'READY_%s\\n' MOUSE; dd bs=1 count=9 2>/dev/null | od -An -tx1; stty sane\n")
	wait("READY_MOUSE")
	s.Feed([]byte("\x1b[?1000h\x1b[?1006h"))
	if !s.MouseReporting {
		t.Fatal("mouse reporting not enabled")
	}
	s.Mouse(uv.MouseClickEvent{X: 2, Y: 1, Button: uv.MouseLeft})
	wait("1b 5b 3c 30 3b 33 3b 32 4d")
	s.Feed([]byte("\x1b[?1000l"))
	if s.MouseReporting {
		t.Fatal("mouse reporting not disabled")
	}
}

func TestSessionDefaultColorsAnswerOSC11Query(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX /bin/sh PTY test")
	}
	out := make(chan []byte, 128)
	s, err := StartWithOptions(StartOptions{
		Shell:     "/bin/sh",
		Dir:       t.TempDir(),
		Width:     80,
		Height:    12,
		DefaultFG: color.RGBA{R: 0x24, G: 0x29, B: 0x2e, A: 0xff},
		DefaultBG: color.RGBA{R: 0xf8, G: 0xf8, B: 0xf8, A: 0xff},
		OnOutput:  func(p []byte) { out <- p },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	wait := func(needle string) {
		t.Helper()
		var raw strings.Builder
		deadline := time.After(4 * time.Second)
		for {
			select {
			case p := <-out:
				s.Feed(p)
				raw.Write(p)
				if strings.Contains(strings.Join(strings.Fields(raw.String()), " "), needle) {
					return
				}
			case <-deadline:
				t.Fatalf("missing %q in %q", needle, raw.String())
			}
		}
	}
	s.Paste("stty raw -echo; printf 'READY_OSC11\\n'; printf '\\033]11;?\\007'; dd bs=1 count=24 2>/dev/null | od -An -tx1; stty sane\n")
	wait("READY_OSC11")
	// 0xf8 scaled to 16-bit hex is f8f8; verify reply contains f8f8/f8f8/f8f8 (hex 66 38 66 38).
	wait("66 38 66 38")
}

type stubPTYBackend struct {
	r       *io.PipeReader
	w       *io.PipeWriter
	inR     *io.PipeReader
	inW     *io.PipeWriter
	mu      sync.Mutex
	resized [][2]int
	closed  bool
}

func newStubPTYBackend() *stubPTYBackend {
	r, w := io.Pipe()
	inR, inW := io.Pipe()
	return &stubPTYBackend{r: r, w: w, inR: inR, inW: inW}
}

func (b *stubPTYBackend) Read(p []byte) (int, error)  { return b.r.Read(p) }
func (b *stubPTYBackend) Write(p []byte) (int, error) { return b.inW.Write(p) }
func (b *stubPTYBackend) Wait() error                 { return nil }
func (b *stubPTYBackend) Resize(w, h int) error {
	b.mu.Lock()
	b.resized = append(b.resized, [2]int{w, h})
	b.mu.Unlock()
	return nil
}
func (b *stubPTYBackend) Inspect(shell, _ string) (Inspection, bool) {
	return Inspection{Shell: shell, Foreground: "remote-cmd"}, true
}
func (b *stubPTYBackend) Close() error {
	b.mu.Lock()
	b.closed = true
	b.mu.Unlock()
	_ = b.w.Close()
	_ = b.r.Close()
	_ = b.inW.Close()
	_ = b.inR.Close()
	return nil
}

func TestStartBackendWithOptionsCoalescedLifecycle(t *testing.T) {
	be := newStubPTYBackend()
	ready := make(chan struct{}, 4)
	exited := make(chan ExitInfo, 1)

	s, err := StartBackendWithOptions(be, StartOptions{
		Dir:         "/srv/app",
		Width:       80,
		Height:      24,
		OnDataReady: func() { ready <- struct{}{} },
		OnExited:    func(info ExitInfo) { exited <- info },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// Ensure Wait() returning nil does not prematurely exit before stream EOF.
	select {
	case info := <-exited:
		t.Fatalf("backend exited prematurely before EOF: %+v", info)
	case <-time.After(50 * time.Millisecond):
	}

	if _, err := be.w.Write([]byte("REMOTE_HELLO\r\n")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ready:
	case <-time.After(2 * time.Second):
		t.Fatal("OnDataReady did not fire for backend output")
	}
	chunk, _ := s.DrainOutput(4096)
	s.Feed(chunk)
	if !strings.Contains(s.VT.String(), "REMOTE_HELLO") {
		t.Fatalf("expected REMOTE_HELLO in VT, got %q", s.VT.String())
	}
	if err := s.Resize(100, 30); err != nil {
		t.Fatal(err)
	}
	be.mu.Lock()
	resized := append([][2]int(nil), be.resized...)
	be.mu.Unlock()
	if len(resized) != 1 || resized[0] != [2]int{100, 30} {
		t.Fatalf("unexpected backend resize calls: %v", resized)
	}
	if insp := s.Inspect("/bin/bash"); insp.Foreground != "remote-cmd" {
		t.Fatalf("expected remote Inspect foreground, got %+v", insp)
	}

	done := s.CloseAsync()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("CloseAsync did not complete for backend")
	}
	select {
	case <-exited:
	case <-time.After(2 * time.Second):
		t.Fatal("OnExited did not fire after backend close")
	}
}

type titleInspectStubBackend struct {
	*stubPTYBackend
	insp      Inspection
	lastTitle string
}

func (b *titleInspectStubBackend) Inspect(_ string, title string) (Inspection, bool) {
	b.mu.Lock()
	b.lastTitle = title
	b.mu.Unlock()
	return b.insp, true
}

func TestRemoteInspectOSCTitleFallback(t *testing.T) {
	// Case 1: Remote older server omits Agent when foreground is a runtime wrapper ("node")
	// and ForegroundPGID != ShellPID — client fallback should detect agent from OSC title.
	be := &titleInspectStubBackend{
		stubPTYBackend: newStubPTYBackend(),
		insp: Inspection{
			ShellPID:       100,
			ForegroundPGID: 200,
			Foreground:     "node",
		},
	}
	s, err := StartBackendWithOptions(be, StartOptions{Width: 80, Height: 24})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.Feed([]byte("\x1b]2;Claude Code\x07"))
	got := s.Inspect("/bin/bash")
	if got.Agent != "claude" || got.AgentName != "Claude Code" {
		t.Fatalf("expected OSC title fallback to detect claude, got %+v", got)
	}
	be.mu.Lock()
	sentTitle := be.lastTitle
	be.mu.Unlock()
	if !strings.Contains(sentTitle, "Claude") {
		t.Fatalf("expected OSC title passed to backend Inspect, got %q", sentTitle)
	}

	// Case 2: Idle at shell (ForegroundPGID == ShellPID) must NOT falsely trigger on stale OSC title.
	be.insp = Inspection{
		ShellPID:       100,
		ForegroundPGID: 100,
		Foreground:     "bash",
	}
	gotIdle := s.Inspect("/bin/bash")
	if gotIdle.Agent != "" {
		t.Fatalf("idle shell with stale OSC title must not detect agent, got %+v", gotIdle)
	}
}

type blockingWriteBackend struct {
	*stubPTYBackend
	writeEntered chan struct{}
	writeRelease chan struct{}
	enterOnce    sync.Once
}

func (b *blockingWriteBackend) Write(p []byte) (int, error) {
	b.enterOnce.Do(func() { close(b.writeEntered) })
	<-b.writeRelease
	return 0, io.ErrClosedPipe
}

func TestCloseAsyncDoesNotBlockOnStalledBackendWrite(t *testing.T) {
	be := &blockingWriteBackend{
		stubPTYBackend: newStubPTYBackend(),
		writeEntered:   make(chan struct{}),
		writeRelease:   make(chan struct{}),
	}
	s, err := StartBackendWithOptions(be, StartOptions{Width: 80, Height: 24})
	if err != nil {
		t.Fatal(err)
	}

	f := false
	if err := s.SendInput("hello", InputOptions{BracketedPaste: &f}); err != nil {
		t.Fatalf("SendInput: %v", err)
	}
	select {
	case <-be.writeEntered:
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for sendLoop to enter Write")
	}

	start := time.Now()
	reapDone := s.CloseAsync()
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		close(be.writeRelease)
		t.Fatalf("CloseAsync blocked caller for %v while Write was stalled", elapsed)
	}

	// Releasing the stalled Write allows background reapProcess + VT.Close to finish.
	close(be.writeRelease)
	select {
	case <-reapDone:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for background reapDone after Write unblocked")
	}
}
