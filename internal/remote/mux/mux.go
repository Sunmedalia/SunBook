// Package mux implements a lightweight framed binary stream multiplexer over a
// single io.ReadWriteCloser (such as an SSH stdio bridge to a remote Unix socket).
//
// Stream 0 is the implicit high-priority control channel used for JSON-RPC 2.0.
// Data streams (StreamID >= 1) carry raw byte streams for remote PTYs and LSP
// servers with independent credit-based flow control so a noisy terminal can
// never starve control RPCs.
package mux

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"
)

const (
	FrameOpen         byte = 1
	FrameData         byte = 2
	FrameWindowUpdate byte = 3
	FrameClose        byte = 4
	FrameReset        byte = 5
	FramePing         byte = 6
	FramePong         byte = 7
)

const (
	headerSize         = 10
	maxFrameLen        = 4 << 20 // 4 MiB hard cap per frame
	maxChunkSize       = 32 * 1024
	initialWindow      = 256 * 1024
	controlWindow      = 8 << 20
	windowRefillAt     = 64 * 1024
	maxResetTombstones = 8192
)

var (
	ErrSessionClosed = errors.New("mux session closed")
	ErrStreamClosed  = errors.New("mux stream closed")
	ErrFrameTooLarge = errors.New("mux frame exceeds maximum length")
)

type frame struct {
	typ      byte
	flags    byte
	streamID uint32
	payload  []byte
}

// Session multiplexes bidirectional streams over a single transport connection.
type Session struct {
	rw       io.ReadWriteCloser
	isServer bool

	nextID atomic.Uint32

	mu           sync.Mutex
	streams      map[uint32]*Stream
	resetStreams map[uint32]struct{}
	resetOrder   []uint32
	closed       bool
	closeCh      chan struct{}
	closeErr     error

	hiWrite   chan frame
	loWrite   chan frame
	writeWake chan struct{}

	pingMu      sync.Mutex
	pingSeq     uint64
	pingWaiters map[uint64]chan struct{}

	onCloseOnce sync.Once
	onClose     func(error)

	done chan struct{}
}

// NewClient wraps rw as a client-side mux session (assigns odd stream IDs >= 1).
func NewClient(rw io.ReadWriteCloser) *Session {
	return newSession(rw, false)
}

// NewServer wraps rw as a server-side mux session (assigns even stream IDs >= 2).
func NewServer(rw io.ReadWriteCloser) *Session {
	return newSession(rw, true)
}

func newSession(rw io.ReadWriteCloser, isServer bool) *Session {
	s := &Session{
		rw:           rw,
		isServer:     isServer,
		streams:      make(map[uint32]*Stream),
		resetStreams: make(map[uint32]struct{}),
		closeCh:      make(chan struct{}),
		hiWrite:      make(chan frame, 512),
		loWrite:      make(chan frame, 512),
		writeWake:    make(chan struct{}, 1),
		pingWaiters:  make(map[uint64]chan struct{}),
		done:         make(chan struct{}),
	}
	if isServer {
		s.nextID.Store(2)
	} else {
		s.nextID.Store(1)
	}
	// Stream 0 is always open on both peers as the prioritized control channel.
	s.streams[0] = newStream(s, 0, true)
	go s.writeLoop()
	go s.readLoop()
	return s
}

// SetOnClose registers a callback invoked once when the session terminates.
func (s *Session) SetOnClose(fn func(error)) {
	s.mu.Lock()
	closed := s.closed
	err := s.closeErr
	s.onClose = fn
	s.mu.Unlock()
	if closed && fn != nil {
		s.onCloseOnce.Do(func() { fn(err) })
	}
}

// ControlStream returns Stream 0, the prioritized RPC channel.
func (s *Session) ControlStream() *Stream {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.streams[0]
}

// OpenStream allocates a new stream ID and notifies the remote peer.
func (s *Session) OpenStream() (*Stream, error) {
	id := s.nextID.Add(2) - 2
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, ErrSessionClosed
	}
	st := newStream(s, id, false)
	s.streams[id] = st
	s.mu.Unlock()
	if err := s.enqueue(frame{typ: FrameOpen, streamID: id}, true); err != nil {
		s.removeStream(id)
		return nil, err
	}
	return st, nil
}

// GetOrCreateStream returns an existing stream or creates it if the peer's
// FrameOpen has not yet raced ahead of an RPC carrying streamID.
func (s *Session) GetOrCreateStream(id uint32) (*Stream, error) {
	if id == 0 {
		return s.ControlStream(), nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, ErrSessionClosed
	}
	if _, reset := s.resetStreams[id]; reset {
		return nil, ErrStreamClosed
	}
	if st, ok := s.streams[id]; ok {
		return st, nil
	}
	st := newStream(s, id, false)
	s.streams[id] = st
	return st, nil
}

func (s *Session) markStreamResetLocked(id uint32) {
	if id == 0 {
		return
	}
	if _, exists := s.resetStreams[id]; exists {
		return
	}
	if len(s.resetOrder) >= maxResetTombstones {
		oldest := s.resetOrder[0]
		s.resetOrder = s.resetOrder[1:]
		delete(s.resetStreams, oldest)
	}
	s.resetStreams[id] = struct{}{}
	s.resetOrder = append(s.resetOrder, id)
}

func (s *Session) markStreamReset(id uint32) {
	if id == 0 {
		return
	}
	s.mu.Lock()
	delete(s.streams, id)
	s.markStreamResetLocked(id)
	s.mu.Unlock()
}

// Done is closed when the session read loop exits.
func (s *Session) Done() <-chan struct{} { return s.done }

// StartHeartbeat periodically pings the peer and closes the session if a ping
// goes unanswered for timeout.
func (s *Session) StartHeartbeat(interval, timeout time.Duration) {
	if interval <= 0 || timeout <= 0 {
		return
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-s.closeCh:
				return
			case <-ticker.C:
				if err := s.Ping(timeout); err != nil {
					s.closeWithErr(fmt.Errorf("heartbeat failed: %w", err))
					return
				}
			}
		}
	}()
}

// Ping sends a prioritized FramePing and waits up to timeout for FramePong.
func (s *Session) Ping(timeout time.Duration) error {
	ch := make(chan struct{})
	s.pingMu.Lock()
	s.pingSeq++
	seq := s.pingSeq
	s.pingWaiters[seq] = ch
	s.pingMu.Unlock()

	defer func() {
		s.pingMu.Lock()
		delete(s.pingWaiters, seq)
		s.pingMu.Unlock()
	}()

	var payload [8]byte
	binary.BigEndian.PutUint64(payload[:], seq)
	if err := s.enqueue(frame{typ: FramePing, payload: payload[:]}, true); err != nil {
		return err
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-ch:
		return nil
	case <-s.closeCh:
		return ErrSessionClosed
	case <-timer.C:
		return errors.New("ping timeout")
	}
}

// Close closes the mux session and underlying transport.
func (s *Session) Close() error {
	s.closeWithErr(ErrSessionClosed)
	return nil
}

func (s *Session) closeWithErr(err error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.closeErr = err
	close(s.closeCh)
	streams := make([]*Stream, 0, len(s.streams))
	for _, st := range s.streams {
		streams = append(streams, st)
	}
	cb := s.onClose
	s.mu.Unlock()

	_ = s.rw.Close()
	for _, st := range streams {
		st.fail(err)
	}
	if cb != nil {
		s.onCloseOnce.Do(func() { cb(err) })
	}
}

func (s *Session) removeStream(id uint32) {
	if id == 0 {
		return
	}
	s.mu.Lock()
	delete(s.streams, id)
	s.mu.Unlock()
}

func (s *Session) enqueue(f frame, highPrio bool) error {
	ch := s.loWrite
	if highPrio {
		ch = s.hiWrite
	}
	select {
	case <-s.closeCh:
		return ErrSessionClosed
	case ch <- f:
		select {
		case s.writeWake <- struct{}{}:
		default:
		}
		return nil
	}
}

func (s *Session) writeLoop() {
	bw := bufio.NewWriterSize(s.rw, 64*1024)
	var hdr [headerSize]byte
	writeOne := func(f frame) error {
		hdr[0] = f.typ
		hdr[1] = f.flags
		binary.BigEndian.PutUint32(hdr[2:6], f.streamID)
		binary.BigEndian.PutUint32(hdr[6:10], uint32(len(f.payload)))
		if _, err := bw.Write(hdr[:]); err != nil {
			return err
		}
		if len(f.payload) > 0 {
			if _, err := bw.Write(f.payload); err != nil {
				return err
			}
		}
		return nil
	}
	for {
		// Always drain high-priority frames (Stream 0 RPC, Ping/Pong, WindowUpdate) first.
		var f frame
		var ok bool
		select {
		case f = <-s.hiWrite:
			ok = true
		default:
			select {
			case <-s.closeCh:
				return
			case f = <-s.hiWrite:
				ok = true
			case f = <-s.loWrite:
				ok = true
			}
		}
		if !ok {
			return
		}
		if err := writeOne(f); err != nil {
			s.closeWithErr(err)
			return
		}
		// Coalesce immediately queued frames before flushing, preserving hiWrite priority.
		for range 16 {
			select {
			case nf := <-s.hiWrite:
				if err := writeOne(nf); err != nil {
					s.closeWithErr(err)
					return
				}
				continue
			default:
			}
			select {
			case nf := <-s.loWrite:
				if err := writeOne(nf); err != nil {
					s.closeWithErr(err)
					return
				}
			default:
				goto flush
			}
		}
	flush:
		if err := bw.Flush(); err != nil {
			s.closeWithErr(err)
			return
		}
	}
}

func (s *Session) readLoop() {
	defer close(s.done)
	br := bufio.NewReaderSize(s.rw, 64*1024)
	var hdr [headerSize]byte
	for {
		if _, err := io.ReadFull(br, hdr[:]); err != nil {
			s.closeWithErr(err)
			return
		}
		typ := hdr[0]
		streamID := binary.BigEndian.Uint32(hdr[2:6])
		length := binary.BigEndian.Uint32(hdr[6:10])
		if length > maxFrameLen {
			s.closeWithErr(ErrFrameTooLarge)
			return
		}
		var payload []byte
		if length > 0 {
			payload = make([]byte, length)
			if _, err := io.ReadFull(br, payload); err != nil {
				s.closeWithErr(err)
				return
			}
		}
		switch typ {
		case FramePing:
			_ = s.enqueue(frame{typ: FramePong, payload: payload}, true)
		case FramePong:
			if len(payload) == 8 {
				seq := binary.BigEndian.Uint64(payload)
				s.pingMu.Lock()
				if ch, ok := s.pingWaiters[seq]; ok {
					close(ch)
					delete(s.pingWaiters, seq)
				}
				s.pingMu.Unlock()
			}
		case FrameOpen:
			_, _ = s.GetOrCreateStream(streamID)
		case FrameData:
			st, err := s.GetOrCreateStream(streamID)
			if err != nil {
				if errors.Is(err, ErrStreamClosed) {
					continue
				}
				return
			}
			st.pushData(payload)
		case FrameWindowUpdate:
			if len(payload) == 4 {
				delta := int(binary.BigEndian.Uint32(payload))
				s.mu.Lock()
				st := s.streams[streamID]
				s.mu.Unlock()
				if st != nil {
					st.addSendWindow(delta)
				}
			}
		case FrameClose:
			s.mu.Lock()
			st := s.streams[streamID]
			s.mu.Unlock()
			if st != nil {
				st.markRemoteEOF()
			}
		case FrameReset:
			s.mu.Lock()
			st := s.streams[streamID]
			if streamID != 0 {
				delete(s.streams, streamID)
				s.markStreamResetLocked(streamID)
			}
			s.mu.Unlock()
			if st != nil {
				st.fail(ErrStreamClosed)
			}
		}
	}
}

// Stream is a single full-duplex byte stream inside a mux Session.
type Stream struct {
	session *Session
	id      uint32
	control bool

	readMu     sync.Mutex
	readBuf    []byte
	readOffset int
	readNotify chan struct{}
	remoteEOF  bool
	readErr    error
	consumed   int

	writeMu     sync.Mutex
	sendWindow  int
	winNotify   chan struct{}
	localClosed bool
	writeErr    error

	sendMu    sync.Mutex
	closeSent bool
	resetSent bool

	resetOnce sync.Once
	resetCh   chan struct{}
}

func newStream(s *Session, id uint32, control bool) *Stream {
	win := initialWindow
	if control {
		win = controlWindow
	}
	return &Stream{
		session:    s,
		id:         id,
		control:    control,
		readNotify: make(chan struct{}, 1),
		sendWindow: win,
		winNotify:  make(chan struct{}, 1),
		resetCh:    make(chan struct{}),
	}
}

func (st *Stream) ID() uint32 { return st.id }

// IsRemoteClosed reports whether the remote peer has already closed or reset
// this stream (or the underlying session has terminated).
func (st *Stream) IsRemoteClosed() bool {
	st.readMu.Lock()
	closed := st.remoteEOF || st.readErr != nil
	st.readMu.Unlock()
	return closed
}

// IsBothClosed reports whether both local write and remote write directions
// have closed cleanly or via reset.
func (st *Stream) IsBothClosed() bool {
	st.writeMu.Lock()
	localClosed := st.localClosed
	st.writeMu.Unlock()
	if !localClosed {
		return false
	}
	return st.IsRemoteClosed()
}

// ResetNotify returns a channel closed when the stream is forcefully reset
// (locally or by a peer FrameReset) or when the underlying session closes.
// Graceful half-close (FrameClose) does NOT close this channel.
func (st *Stream) ResetNotify() <-chan struct{} {
	return st.resetCh
}

func (st *Stream) pushData(data []byte) {
	if len(data) == 0 {
		return
	}
	st.readMu.Lock()
	if st.remoteEOF || st.readErr != nil {
		st.readMu.Unlock()
		return
	}
	if st.readOffset > 0 && st.readOffset == len(st.readBuf) {
		st.readBuf = st.readBuf[:0]
		st.readOffset = 0
	}
	st.readBuf = append(st.readBuf, data...)
	st.readMu.Unlock()
	select {
	case st.readNotify <- struct{}{}:
	default:
	}
}

func (st *Stream) markRemoteEOF() {
	st.readMu.Lock()
	st.remoteEOF = true
	st.readMu.Unlock()
	select {
	case st.readNotify <- struct{}{}:
	default:
	}
	st.writeMu.Lock()
	localClosed := st.localClosed
	st.writeMu.Unlock()
	if localClosed {
		st.session.removeStream(st.id)
	}
}

func (st *Stream) fail(err error) {
	if err == nil {
		err = ErrStreamClosed
	}
	st.readMu.Lock()
	if st.readErr == nil {
		st.readErr = err
	}
	st.remoteEOF = true
	st.readMu.Unlock()
	select {
	case st.readNotify <- struct{}{}:
	default:
	}

	st.writeMu.Lock()
	if st.writeErr == nil {
		st.writeErr = err
	}
	st.localClosed = true
	st.writeMu.Unlock()
	select {
	case st.winNotify <- struct{}{}:
	default:
	}
	st.resetOnce.Do(func() {
		close(st.resetCh)
	})
}

func (st *Stream) addSendWindow(delta int) {
	if delta <= 0 {
		return
	}
	st.writeMu.Lock()
	st.sendWindow += delta
	st.writeMu.Unlock()
	select {
	case st.winNotify <- struct{}{}:
	default:
	}
}

func (st *Stream) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for {
		st.readMu.Lock()
		avail := len(st.readBuf) - st.readOffset
		if avail > 0 {
			n := copy(p, st.readBuf[st.readOffset:])
			st.readOffset += n
			if st.readOffset == len(st.readBuf) {
				if cap(st.readBuf) > 256*1024 {
					st.readBuf = nil
				} else {
					st.readBuf = st.readBuf[:0]
				}
				st.readOffset = 0
			}
			var refill uint32
			if !st.control {
				st.consumed += n
				if st.consumed >= windowRefillAt {
					refill = uint32(st.consumed)
					st.consumed = 0
				}
			}
			st.readMu.Unlock()
			if refill > 0 {
				var buf [4]byte
				binary.BigEndian.PutUint32(buf[:], refill)
				_ = st.session.enqueue(frame{typ: FrameWindowUpdate, streamID: st.id, payload: buf[:]}, true)
			}
			return n, nil
		}
		if st.remoteEOF {
			err := st.readErr
			st.readMu.Unlock()
			if err != nil && !errors.Is(err, io.EOF) {
				return 0, err
			}
			return 0, io.EOF
		}
		st.readMu.Unlock()

		select {
		case <-st.readNotify:
		case <-st.session.closeCh:
			st.readMu.Lock()
			avail := len(st.readBuf) - st.readOffset
			err := st.readErr
			st.readMu.Unlock()
			if avail > 0 {
				continue
			}
			if err != nil && !errors.Is(err, io.EOF) {
				return 0, err
			}
			return 0, io.EOF
		}
	}
}

func (st *Stream) Write(p []byte) (int, error) {
	written := 0
	for len(p) > 0 {
		chunk := min(len(p), maxChunkSize)
		if !st.control {
			for {
				st.writeMu.Lock()
				if st.localClosed {
					err := st.writeErr
					st.writeMu.Unlock()
					if err == nil {
						err = ErrStreamClosed
					}
					return written, err
				}
				if st.sendWindow > 0 {
					if chunk > st.sendWindow {
						chunk = st.sendWindow
					}
					st.sendWindow -= chunk
					st.writeMu.Unlock()
					break
				}
				st.writeMu.Unlock()
				select {
				case <-st.winNotify:
				case <-st.session.closeCh:
					return written, ErrSessionClosed
				}
			}
		} else {
			st.writeMu.Lock()
			if st.localClosed {
				err := st.writeErr
				st.writeMu.Unlock()
				if err == nil {
					err = ErrStreamClosed
				}
				return written, err
			}
			st.writeMu.Unlock()
		}

		payload := make([]byte, chunk)
		copy(payload, p[:chunk])
		st.sendMu.Lock()
		if st.closeSent {
			st.sendMu.Unlock()
			return written, ErrStreamClosed
		}
		err := st.session.enqueue(frame{typ: FrameData, streamID: st.id, payload: payload}, st.control)
		st.sendMu.Unlock()
		if err != nil {
			return written, err
		}
		written += chunk
		p = p[chunk:]
	}
	return written, nil
}

// CloseWrite closes the local write side of the stream and sends FrameClose to
// signal EOF to the remote peer while keeping the read side open so any
// remaining response data from the peer can still be received (TCP half-close).
func (st *Stream) CloseWrite() error {
	st.writeMu.Lock()
	st.localClosed = true
	st.writeMu.Unlock()
	select {
	case st.winNotify <- struct{}{}:
	default:
	}

	st.sendMu.Lock()
	if !st.closeSent {
		st.closeSent = true
		// Enqueue FrameClose at the same priority as FrameData so EOF can never
		// overtake queued data frames for this stream.
		_ = st.session.enqueue(frame{typ: FrameClose, streamID: st.id}, st.control)
	}
	st.sendMu.Unlock()

	if st.IsRemoteClosed() {
		st.session.removeStream(st.id)
	}
	return nil
}

// Reset forcefully aborts both directions of the stream and sends FrameReset so
// the remote peer immediately terminates any attached resource (such as a remote
// TCP tunnel socket) even if FrameClose was already sent for half-close.
func (st *Stream) Reset() error {
	st.sendMu.Lock()
	st.closeSent = true
	sendReset := !st.resetSent
	st.resetSent = true
	if sendReset {
		_ = st.session.enqueue(frame{typ: FrameReset, streamID: st.id}, true)
	}
	st.sendMu.Unlock()

	st.fail(ErrStreamClosed)
	st.session.markStreamReset(st.id)
	return nil
}

func (st *Stream) Close() error {
	_ = st.CloseWrite()

	st.readMu.Lock()
	st.remoteEOF = true
	st.readMu.Unlock()
	select {
	case st.readNotify <- struct{}{}:
	default:
	}
	st.session.removeStream(st.id)
	return nil
}
