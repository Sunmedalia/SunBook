package daemon

import (
	"io"
	"net"
	"sync"
	"time"

	"github.com/gdamore/tcell/v3/tty"
)

// RemoteTty implements tcell.Tty over a framed Unix domain socket connection
// to an attached sunbook client process.
type RemoteTty struct {
	conn net.Conn

	writeMu      sync.Mutex
	writesClosed bool
	detachSent   bool
	detachNotice DetachPayload

	wsMu     sync.Mutex
	ws       tty.WindowSize
	resizeCh chan<- bool

	readMu  sync.Mutex
	pending []byte
	stdinCh chan []byte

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
		drainCh:      make(chan struct{}),
		eofCh:        make(chan struct{}),
		readLoopDone: make(chan struct{}),
		detachNotice: DetachPayload{Reason: DetachDisconnect},
	}
	go rt.readLoop()
	return rt
}

func (r *RemoteTty) readLoop() {
	defer close(r.readLoopDone)
	defer r.markEOF()
	for {
		typ, payload, err := ReadFrame(r.conn)
		if err != nil {
			return
		}
		switch typ {
		case FrameStdin:
			if len(payload) == 0 {
				continue
			}
			select {
			case r.stdinCh <- payload:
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
	r.eofOnce.Do(func() { close(r.eofCh) })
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
	r.drainOnce.Do(func() { close(r.drainCh) })
	return nil
}

// SetDetachNotice configures the FrameDetach payload sent when Stop/Close runs.
func (r *RemoteTty) SetDetachNotice(reason, message string, exitCode int) {
	r.writeMu.Lock()
	r.detachNotice = DetachPayload{
		Reason:   reason,
		Message:  message,
		ExitCode: exitCode,
	}
	r.writeMu.Unlock()
}

// SetWriteDeadline bounds teardown writes when detaching a stalled client.
func (r *RemoteTty) SetWriteDeadline(t time.Time) error {
	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	return r.conn.SetWriteDeadline(t)
}

func (r *RemoteTty) Stop() error {
	r.stopOnce.Do(func() {
		r.wsMu.Lock()
		r.resizeCh = nil
		r.wsMu.Unlock()
		_ = r.Drain()
		r.writeMu.Lock()
		if !r.detachSent && !r.writesClosed {
			notice := r.detachNotice
			if notice.Reason == "" {
				notice.Reason = DetachDisconnect
			}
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

	if len(r.pending) > 0 {
		n := copy(p, r.pending)
		r.pending = r.pending[n:]
		return n, nil
	}

	select {
	case <-r.drainCh:
		return 0, io.EOF
	case chunk := <-r.stdinCh:
		n := copy(p, chunk)
		if n < len(chunk) {
			r.pending = append(r.pending[:0], chunk[n:]...)
		}
		return n, nil
	case <-r.eofCh:
		select {
		case chunk := <-r.stdinCh:
			n := copy(p, chunk)
			if n < len(chunk) {
				r.pending = append(r.pending[:0], chunk[n:]...)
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
	if err := WriteFrame(r.conn, FrameStdout, p); err != nil {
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
