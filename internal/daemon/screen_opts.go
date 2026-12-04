package daemon

import (
	"os"
	"sync"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/terminal"
)

// screenInitMu serializes terminal capability environment updates and tScreen.Init
// across sequential or overlapping client handshakes.
var screenInitMu sync.Mutex

const (
	// initRemoteReadLimit caps bytes delivered to tcell during Screen.Init()
	// below tcell's internal inQ+eventQ capacity (256) so terminal probe replies
	// pass through while early paste bursts cannot block inputParser.post().
	initRemoteReadLimit     = 220
	maxBufferedScreenEvents = 65536
)

// InitRemoteScreen creates and initializes a tcell.Screen backed by ColorTty(rt)
// using the attaching client's terminal capability environment variables.
func InitRemoteScreen(rt *RemoteTty, env map[string]string) (tcell.Screen, *terminal.ColorTty, error) {
	screenInitMu.Lock()
	defer screenInitMu.Unlock()

	if env != nil {
		applyClientEnv(env)
	}
	var opts []tcell.TerminfoScreenOption
	if termName := env["TERM"]; termName != "" {
		opts = append(opts, tcell.OptTerm(termName))
	}
	rt.SetInitReadLimit(initRemoteReadLimit)
	inputTTY := terminal.NewInputTty(rt, env["TERM"])
	colorTTY := terminal.NewColorTty(inputTTY)
	screen, err := tcell.NewTerminfoScreenFromTty(colorTTY, opts...)
	if err != nil {
		rt.ReleaseInitReadLimit()
		return nil, nil, err
	}
	if err := screen.Init(); err != nil {
		rt.ReleaseInitReadLimit()
		return nil, nil, err
	}
	wrapped := newSafeRemoteScreen(screen, rt)
	rt.ReleaseInitReadLimit()
	return wrapped, colorTTY, nil
}

// safeRemoteScreen wraps a remote tcell.Screen to avoid two upstream tcell/v3
// queue-backpressure deadlocks:
//  1. inputParser.post() blocks on inQ while holding inputParser.l; if EventQ
//     fills up before the consumer reads it, EnableMouse/SetPixelMouse deadlocks.
//  2. tScreen.Fini() closes t.quit (killing filterEvents, the sole reader of
//     inQ) before waiting for mainLoop in disengageFinish(), deadlocking Fini()
//     if mainLoop is blocked in inputParser.post().
type safeRemoteScreen struct {
	tcell.Screen
	rt       *RemoteTty
	outQ     chan tcell.Event
	stopPump chan struct{}
	pumpDone chan struct{}
	finiOnce sync.Once
}

func newSafeRemoteScreen(raw tcell.Screen, rt *RemoteTty) *safeRemoteScreen {
	s := &safeRemoteScreen{
		Screen:   raw,
		rt:       rt,
		outQ:     make(chan tcell.Event, 64),
		stopPump: make(chan struct{}),
		pumpDone: make(chan struct{}),
	}
	go s.runPump(raw.EventQ())
	return s
}

func isCriticalScreenEvent(ev tcell.Event) bool {
	switch ev.(type) {
	case *tcell.EventError, *tcell.EventResize, *tcell.EventPaste:
		return true
	default:
		return false
	}
}

func (s *safeRemoteScreen) runPump(rawQ <-chan tcell.Event) {
	defer close(s.pumpDone)
	defer close(s.outQ)
	var queue []tcell.Event
	overflowReported := false
	for {
		if len(queue) == 0 {
			select {
			case ev, ok := <-rawQ:
				if !ok {
					return
				}
				queue = append(queue, ev)
			case <-s.stopPump:
				for range rawQ {
				}
				return
			}
			continue
		}
		select {
		case ev, ok := <-rawQ:
			if !ok {
				return
			}
			if paste, ok := ev.(*tcell.EventPaste); ok && paste.Start() {
				overflowReported = false
			}
			if len(queue) < maxBufferedScreenEvents || isCriticalScreenEvent(ev) {
				queue = append(queue, ev)
				continue
			}
			if _, isKey := ev.(*tcell.EventKey); isKey && !overflowReported {
				notice := &terminal.EventInputOverflow{}
				notice.SetEventNow()
				queue = append(queue, notice)
				overflowReported = true
			}
		case s.outQ <- queue[0]:
			queue[0] = nil
			queue = queue[1:]
			if len(queue) == 0 {
				overflowReported = false
				if cap(queue) > 256 {
					queue = nil
				} else {
					queue = queue[:0]
				}
			}
		case <-s.stopPump:
			for range rawQ {
			}
			return
		}
	}
}

func (s *safeRemoteScreen) EventQ() chan tcell.Event {
	return s.outQ
}

func (s *safeRemoteScreen) Fini() {
	s.finiOnce.Do(func() {
		if s.rt != nil {
			_ = s.rt.Drain()
			s.rt.ReleaseInitReadLimit()
		}
		close(s.stopPump)
		_ = s.Screen.Suspend()
		s.Screen.Fini()
		<-s.pumpDone
	})
}

func applyClientEnv(env map[string]string) {
	for _, key := range clientEnvAllowlist {
		if val, ok := env[key]; ok {
			_ = os.Setenv(key, val)
		} else {
			_ = os.Unsetenv(key)
		}
	}
}
