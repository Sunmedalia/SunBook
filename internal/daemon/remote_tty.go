package daemon

import (
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gdamore/tcell/v3/tty"
)

const defaultRemoteWriteTimeout = 500 * time.Millisecond

// RemoteTty implements tcell.Tty over a framed Unix domain socket connection
// to an attached sunbook client process.
type RemoteTty struct {
	conn net.Conn

	writeMu          sync.Mutex
	writesClosed     bool
	detachSent       bool
	writeTimeoutNano atomic.Int64
	hardDeadlineNano atomic.Int64

	noticeMu     sync.Mutex
	detachNotice DetachPayload

	wsMu     sync.Mutex
	ws       tty.WindowSize
	resizeCh chan<- bool

	readMu        sync.Mutex
	pending       []byte
	stdinCh       chan []byte
	initReadLimit atomic.Int64
	initBytesRead int
	initReleased  chan struct{}
	initRelOnce   sync.Once

	drainCh   chan struct{}
	drainOnce sync.Once
	eofCh     chan struct{}
	eofOnce   sync.Once
	stopOnce  sync.Once
	closeOnce sync.Once

	readLoopDone chan struct{}
}

func NewRemoteTty(conn net.Conn, initialWS tty.WindowSize) *RemoteTty {
	if initialWS.Width <= 0 {
		initialWS.Width = 80
	}
	if initialWS.Height <= 0 {
		initialWS.Height = 24
	}
	rt := &RemoteTty{
		conn:         conn,
		ws:           initialWS,
		stdinCh:      make(chan []byte, 64),
		initReleased: make(chan struct{}),
		drainCh:      make(chan struct{}),
		eofCh:        make(chan struct{}),
		readLoopDone: make(chan struct{}),
		detachNotice: DetachPayload{Reason: DetachDisconnect},
	}
	rt.writeTimeoutNano.Store(int64(defaultRemoteWriteTimeout))
	go rt.readLoop()
	return rt
}

// SetWriteTimeout overrides the per-write deadline used to prevent a stalled
// client from blocking the daemon's UI event loop indefinitely.
func (r *RemoteTty) SetWriteTimeout(d time.Duration) {
	if d <= 0 {
		d = defaultRemoteWriteTimeout
	}
	r.writeTimeoutNano.Store(int64(d))
}

func (r *RemoteTty) readLoop() {
	defer close(r.readLoopDone)
	defer r.markEOF()
	frameBuf := make([]byte, 0, 4096)
	for {
		typ, payload, err := ReadFrameInto(r.conn, frameBuf)
		if cap(payload) > cap(frameBuf) && cap(payload) <= 64*1024 {
			frameBuf = payload[:0]
		}
		if err != nil {
			return
		}
		switch typ {
		case FrameStdin:
			if len(payload) == 0 {
				continue
			}
			chunk := append([]byte(nil), payload...)
			select {
			case r.stdinCh <- chunk:
			case <-r.drainCh:
				return
			case <-r.eofCh:
				return
			}
		case FrameResize:
			var rp ResizePayload
			if err := DecodeJSONFrame(payload, &rp); err == nil && rp.Width > 0 && rp.Height > 0 {
				r.updateWindowSize(tty.WindowSize{
					Width:       rp.Width,
					Height:      rp.Height,
					PixelWidth:  rp.PixelWidth,
					PixelHeight: rp.PixelHeight,
				})
			}
		case FrameClientBye:
			return
		}
	}
}

func (r *RemoteTty) markEOF() {
	r.eofOnce.Do(func() {
		r.wsMu.Lock()
		r.resizeCh = nil
		r.wsMu.Unlock()
		close(r.eofCh)
	})
}

// Disconnected returns a channel closed when the remote client disconnects.
func (r *RemoteTty) Disconnected() <-chan struct{} {
	return r.eofCh
}

func (r *RemoteTty) updateWindowSize(ws tty.WindowSize) {
	r.wsMu.Lock()
	r.ws = ws
	ch := r.resizeCh
	r.wsMu.Unlock()
	if ch != nil {
		select {
		case ch <- true:
		default:
		}
	}
}

func (r *RemoteTty) Start() error {
	return nil
}

func (r *RemoteTty) Drain() error {
	r.wsMu.Lock()
	r.resizeCh = nil
	r.wsMu.Unlock()
	r.drainOnce.Do(func() { close(r.drainCh) })
	return nil
}

// SetInitReadLimit caps the total bytes Read returns until ReleaseInitReadLimit
// is called. This keeps tcell's internal input channels below capacity during
// Screen.Init() so inputParser.post() cannot block while holding its mutex.
func (r *RemoteTty) SetInitReadLimit(maxBytes int) {
	if maxBytes < 0 {
		maxBytes = 0
	}
	r.initReadLimit.Store(int64(maxBytes))
}

// ReleaseInitReadLimit lifts any init read limit set by SetInitReadLimit.
func (r *RemoteTty) ReleaseInitReadLimit() {
	r.initReadLimit.Store(0)
	r.initRelOnce.Do(func() { close(r.initReleased) })
}

// SetDetachNotice configures the FrameDetach payload sent when Stop/Close runs.
// Uses its own mutex so callers never wait on a blocked Write().
func (r *RemoteTty) SetDetachNotice(reason, message string, exitCode int) {
	r.noticeMu.Lock()
	r.detachNotice = DetachPayload{
		Reason:   reason,
		Message:  message,
		ExitCode: exitCode,
	}
	r.noticeMu.Unlock()
}

// SetWriteDeadline bounds teardown writes or interrupts a stalled Write without
// acquiring writeMu (net.Conn.SetWriteDeadline is safe for concurrent use).
// Clearing the hard deadline (t.IsZero()) never removes the per-write timeout.
func (r *RemoteTty) SetWriteDeadline(t time.Time) error {
	if t.IsZero() {
		r.hardDeadlineNano.Store(0)
		return nil
	}
	r.hardDeadlineNano.Store(t.UnixNano())
	return r.conn.SetWriteDeadline(t)
}

func (r *RemoteTty) effectiveWriteDeadline() time.Time {
	timeout := time.Duration(r.writeTimeoutNano.Load())
	if timeout <= 0 {
		timeout = defaultRemoteWriteTimeout
	}
	dl := time.Now().Add(timeout)
	if hard := r.hardDeadlineNano.Load(); hard > 0 {
		hardTime := time.Unix(0, hard)
		if hardTime.Before(dl) {
			return hardTime
		}
	}
	return dl
}

func (r *RemoteTty) failWriteLocked() {
	r.writesClosed = true
	r.markEOF()
	r.closeOnce.Do(func() {
		_ = r.conn.Close()
	})
}

func (r *RemoteTty) Stop() error {
	r.stopOnce.Do(func() {
		r.wsMu.Lock()
		r.resizeCh = nil
		r.wsMu.Unlock()
		_ = r.Drain()
		r.writeMu.Lock()
		if !r.detachSent && !r.writesClosed {
			r.noticeMu.Lock()
			notice := r.detachNotice
			r.noticeMu.Unlock()
			if notice.Reason == "" {
				notice.Reason = DetachDisconnect
			}
			_ = r.conn.SetWriteDeadline(r.effectiveWriteDeadline())
			_ = WriteJSONFrame(r.conn, FrameDetach, notice)
			r.detachSent = true
		}
		r.writesClosed = true
		r.writeMu.Unlock()
	})
	return nil
}

func (r *RemoteTty) Close() error {
	_ = r.Stop()
	var err error
	r.closeOnce.Do(func() {
		err = r.conn.Close()
	})
	<-r.readLoopDone
	return err
}

func (r *RemoteTty) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	r.readMu.Lock()
	defer r.readMu.Unlock()

	select {
	case <-r.drainCh:
		return 0, io.EOF
	default:
	}

	maxN := len(p)
	limit := int(r.initReadLimit.Load())
	if limit > 0 {
		rem := limit - r.initBytesRead
		if rem <= 0 {
			select {
			case <-r.initReleased:
				limit = 0
			case <-r.drainCh:
				return 0, io.EOF
			case <-r.eofCh:
				return 0, io.EOF
			}
		} else if rem < maxN {
			maxN = rem
		}
	}
	target := p[:maxN]

	if len(r.pending) > 0 {
		n := copy(target, r.pending)
		r.pending = r.pending[n:]
		if limit > 0 {
			r.initBytesRead += n
		}
		return n, nil
	}

	select {
	case <-r.drainCh:
		return 0, io.EOF
	case chunk := <-r.stdinCh:
		n := copy(target, chunk)
		if n < len(chunk) {
			r.pending = append(r.pending[:0], chunk[n:]...)
		}
		if limit > 0 {
			r.initBytesRead += n
		}
		return n, nil
	case <-r.eofCh:
		select {
		case chunk := <-r.stdinCh:
			n := copy(target, chunk)
			if n < len(chunk) {
				r.pending = append(r.pending[:0], chunk[n:]...)
			}
			if limit > 0 {
				r.initBytesRead += n
			}
			return n, nil
		default:
			return 0, io.EOF
		}
	}
}

func (r *RemoteTty) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	if r.writesClosed {
		return 0, io.ErrClosedPipe
	}
	_ = r.conn.SetWriteDeadline(r.effectiveWriteDeadline())
	if err := WriteFrame(r.conn, FrameStdout, p); err != nil {
		r.failWriteLocked()
		return 0, err
	}
	return len(p), nil
}

func (r *RemoteTty) NotifyResize(ch chan<- bool) {
	r.wsMu.Lock()
	r.resizeCh = ch
	r.wsMu.Unlock()
}

func (r *RemoteTty) WindowSize() (tty.WindowSize, error) {
	r.wsMu.Lock()
	defer r.wsMu.Unlock()
	return r.ws, nil
}
