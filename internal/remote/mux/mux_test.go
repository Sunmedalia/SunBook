package mux

import (
	"bytes"
	"crypto/rand"
	"errors"
	"io"
	"net"
	"sync"
	"testing"
	"time"
)

func TestMuxConcurrentStreamsAndFlowControl(t *testing.T) {
	cConn, sConn := net.Pipe()
	client := NewClient(cConn)
	server := NewServer(sConn)
	defer client.Close()
	defer server.Close()

	// Echo handler for two large concurrent data streams (> initialWindow to trigger WindowUpdate).
	const payloadSize = 512 * 1024 // 2x initialWindow
	payloadA := make([]byte, payloadSize)
	payloadB := make([]byte, payloadSize)
	_, _ = rand.Read(payloadA)
	_, _ = rand.Read(payloadB)

	stA, err := client.OpenStream()
	if err != nil {
		t.Fatal(err)
	}
	stB, err := client.OpenStream()
	if err != nil {
		t.Fatal(err)
	}

	echoServer := func(id uint32) {
		st, err := server.GetOrCreateStream(id)
		if err != nil {
			t.Errorf("server stream %d: %v", id, err)
			return
		}
		_, _ = io.Copy(st, st)
		_ = st.Close()
	}
	go echoServer(stA.ID())
	go echoServer(stB.ID())

	var wg sync.WaitGroup
	check := func(st *Stream, data []byte) {
		defer wg.Done()
		go func() {
			if _, err := st.Write(data); err != nil {
				t.Errorf("write stream %d: %v", st.ID(), err)
			}
			// Send Close to signal EOF to server echo once done writing? Wait:
			// Close also closes local read! So read exact bytes first.
		}()
		got := make([]byte, len(data))
		if _, err := io.ReadFull(st, got); err != nil {
			t.Errorf("read stream %d: %v", st.ID(), err)
			return
		}
		if !bytes.Equal(got, data) {
			t.Errorf("stream %d data mismatch", st.ID())
		}
		_ = st.Close()
	}
	wg.Add(2)
	go check(stA, payloadA)
	go check(stB, payloadB)
	wg.Wait()
}

func TestMuxControlPriorityUnderDataSaturation(t *testing.T) {
	cConn, sConn := net.Pipe()
	client := NewClient(cConn)
	server := NewServer(sConn)
	defer client.Close()
	defer server.Close()

	dataStream, err := client.OpenStream()
	if err != nil {
		t.Fatal(err)
	}
	srvData, err := server.GetOrCreateStream(dataStream.ID())
	if err != nil {
		t.Fatal(err)
	}
	// Drain server side slowly to keep loWrite busy.
	stopDrain := make(chan struct{})
	go func() {
		buf := make([]byte, 4096)
		for {
			select {
			case <-stopDrain:
				return
			default:
				if _, err := srvData.Read(buf); err != nil {
					return
				}
			}
		}
	}()
	defer close(stopDrain)

	// Flood dataStream in background.
	flood := bytes.Repeat([]byte("X"), 16*1024)
	go func() {
		for range 32 {
			if _, err := dataStream.Write(flood); err != nil {
				return
			}
		}
	}()

	// Control stream ping must stay fast even while dataStream is saturated.
	start := time.Now()
	if err := client.Ping(2 * time.Second); err != nil {
		t.Fatalf("ping failed under saturation: %v", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("control ping starved: took %v", elapsed)
	}
}

func TestMuxHeartbeatTimeout(t *testing.T) {
	// Blackhole connection that never answers pings.
	cConn, sConn := net.Pipe()
	defer sConn.Close()
	go func() { _, _ = io.Copy(io.Discard, sConn) }()

	client := NewClient(cConn)
	defer client.Close()
	closedCh := make(chan error, 1)
	client.SetOnClose(func(err error) { closedCh <- err })
	client.StartHeartbeat(20*time.Millisecond, 50*time.Millisecond)

	select {
	case err := <-closedCh:
		if err == nil {
			t.Fatal("expected heartbeat error")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("heartbeat did not expire dead transport")
	}
}

type pauseableConn struct {
	io.ReadWriteCloser
	mu       sync.Mutex
	paused   bool
	unpaused chan struct{}
	hitPause chan struct{}
}

func newPauseableConn(rw io.ReadWriteCloser) *pauseableConn {
	return &pauseableConn{
		ReadWriteCloser: rw,
		hitPause:        make(chan struct{}, 1),
	}
}

func (p *pauseableConn) PauseWrites() {
	p.mu.Lock()
	if !p.paused {
		p.paused = true
		p.unpaused = make(chan struct{})
	}
	p.mu.Unlock()
}

func (p *pauseableConn) ResumeWrites() {
	p.mu.Lock()
	if p.paused {
		p.paused = false
		close(p.unpaused)
		p.unpaused = nil
	}
	p.mu.Unlock()
}

func (p *pauseableConn) Close() error {
	p.ResumeWrites()
	return p.ReadWriteCloser.Close()
}

func (p *pauseableConn) Write(b []byte) (int, error) {
	p.mu.Lock()
	ch := p.unpaused
	p.mu.Unlock()
	if ch != nil {
		select {
		case p.hitPause <- struct{}{}:
		default:
		}
		<-ch
	}
	return p.ReadWriteCloser.Write(b)
}

func TestMuxStreamDeliversQueuedDataBeforeEOF(t *testing.T) {
	cConn, sConn := net.Pipe()
	pausedConn := newPauseableConn(cConn)
	client := NewClient(pausedConn)
	server := NewServer(sConn)
	defer client.Close()
	defer server.Close()

	st, err := client.OpenStream()
	if err != nil {
		t.Fatal(err)
	}
	srvSt, err := server.GetOrCreateStream(st.ID())
	if err != nil {
		t.Fatal(err)
	}

	// Ensure stream setup is flushed, then pause the transport writer before the
	// final write + immediate Close so both FrameData and FrameClose queue up.
	if err := client.Ping(2 * time.Second); err != nil {
		t.Fatalf("initial ping failed: %v", err)
	}

	pausedConn.PauseWrites()
	defer pausedConn.ResumeWrites()

	// Trigger writeLoop to enter Write() and block on the pause gate via a
	// control write, guaranteeing subsequent data+close frames queue in loWrite.
	if _, err := client.ControlStream().Write([]byte("gate")); err != nil {
		t.Fatalf("control gate write failed: %v", err)
	}
	select {
	case <-pausedConn.hitPause:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for transport writer to pause")
	}

	payload := bytes.Repeat([]byte("final-pty-output-line\n"), 200)
	if _, err := st.Write(payload); err != nil {
		t.Fatalf("final Write failed: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}

	// Drain control gate bytes on server in background so net.Pipe never blocks.
	go func() {
		buf := make([]byte, 16)
		_, _ = server.ControlStream().Read(buf)
	}()

	pausedConn.ResumeWrites()

	gotCh := make(chan []byte, 1)
	errCh := make(chan error, 1)
	go func() {
		got, err := io.ReadAll(srvSt)
		if err != nil {
			errCh <- err
			return
		}
		gotCh <- got
	}()

	select {
	case err := <-errCh:
		t.Fatalf("ReadAll failed: %v", err)
	case got := <-gotCh:
		if !bytes.Equal(got, payload) {
			t.Fatalf("delivered payload mismatch: got %d bytes, want %d bytes", len(got), len(payload))
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for stream data before EOF")
	}
}

func TestMuxStreamHalfCloseWritePreservesPeerResponse(t *testing.T) {
	cConn, sConn := net.Pipe()
	client := NewClient(cConn)
	server := NewServer(sConn)
	defer client.Close()
	defer server.Close()

	st, err := client.OpenStream()
	if err != nil {
		t.Fatal(err)
	}
	srvSt, err := server.GetOrCreateStream(st.ID())
	if err != nil {
		t.Fatal(err)
	}

	reqPayload := []byte("GET /status HTTP/1.0\r\n\r\n")
	respPayload := bytes.Repeat([]byte("HALF_CLOSE_RESPONSE_CHUNK_0123456789\n"), 8000) // ~296 KiB (> initialWindow)

	srvErr := make(chan error, 1)
	go func() {
		gotReq, err := io.ReadAll(srvSt)
		if err != nil {
			srvErr <- err
			return
		}
		if !bytes.Equal(gotReq, reqPayload) {
			srvErr <- io.ErrUnexpectedEOF
			return
		}
		if _, err := srvSt.Write(respPayload); err != nil {
			srvErr <- err
			return
		}
		srvErr <- srvSt.CloseWrite()
	}()

	if _, err := st.Write(reqPayload); err != nil {
		t.Fatalf("client write failed: %v", err)
	}
	if err := st.CloseWrite(); err != nil {
		t.Fatalf("client CloseWrite failed: %v", err)
	}
	if _, err := st.Write([]byte("after-close-write")); err == nil {
		t.Fatal("expected write after CloseWrite to fail")
	}

	gotResp, err := io.ReadAll(st)
	if err != nil {
		t.Fatalf("client ReadAll after CloseWrite failed: %v", err)
	}
	if !bytes.Equal(gotResp, respPayload) {
		t.Fatalf("response mismatch: got %d bytes, want %d bytes", len(gotResp), len(respPayload))
	}
	select {
	case err := <-srvErr:
		if err != nil {
			t.Fatalf("server half-close goroutine failed: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for server half-close goroutine")
	}

	// Both sides sent FrameClose, so the stream should be reclaimed from client.streams.
	client.mu.Lock()
	_, stillPresent := client.streams[st.ID()]
	client.mu.Unlock()
	if stillPresent {
		t.Fatalf("stream %d remained in client stream map after mutual CloseWrite", st.ID())
	}
}

func TestMuxStreamResetNotifiesPeerEvenAfterCloseWrite(t *testing.T) {
	cConn, sConn := net.Pipe()
	client := NewClient(cConn)
	server := NewServer(sConn)
	defer client.Close()
	defer server.Close()

	st, err := client.OpenStream()
	if err != nil {
		t.Fatal(err)
	}
	srvSt, err := server.GetOrCreateStream(st.ID())
	if err != nil {
		t.Fatal(err)
	}

	// Graceful half-close sends FrameClose and must NOT fire peer ResetNotify.
	if err := st.CloseWrite(); err != nil {
		t.Fatalf("CloseWrite failed: %v", err)
	}
	if _, err := io.ReadAll(srvSt); err != nil {
		t.Fatalf("peer ReadAll after CloseWrite failed: %v", err)
	}
	select {
	case <-srvSt.ResetNotify():
		t.Fatal("graceful CloseWrite must not trigger peer ResetNotify")
	case <-time.After(50 * time.Millisecond):
	}
	if st.IsBothClosed() {
		t.Fatal("expected IsBothClosed=false while peer write side is still open")
	}

	// Subsequent Reset() must still emit FrameReset and wake peer ResetNotify.
	if err := st.Reset(); err != nil {
		t.Fatalf("Reset failed: %v", err)
	}
	select {
	case <-srvSt.ResetNotify():
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for peer ResetNotify after Reset()")
	}
	if _, err := srvSt.Write([]byte("after-reset")); err == nil {
		t.Fatal("expected peer Write to fail after FrameReset")
	}
}

func TestMuxResetStreamNotRecreatedByQueuedDataOrWindowUpdate(t *testing.T) {
	cConn, sConn := net.Pipe()
	pausedConn := newPauseableConn(cConn)
	client := NewClient(pausedConn)
	server := NewServer(sConn)
	defer client.Close()
	defer server.Close()

	st, err := client.OpenStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := server.GetOrCreateStream(st.ID()); err != nil {
		t.Fatal(err)
	}
	if err := client.Ping(2 * time.Second); err != nil {
		t.Fatalf("initial ping failed: %v", err)
	}

	// Pause transport writes so high-priority FrameReset overtakes queued FrameData.
	pausedConn.PauseWrites()
	defer pausedConn.ResumeWrites()

	if _, err := client.ControlStream().Write([]byte("gate")); err != nil {
		t.Fatalf("control gate write failed: %v", err)
	}
	select {
	case <-pausedConn.hitPause:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for transport writer to pause")
	}

	if _, err := st.Write([]byte("queued-data-overtaken-by-reset")); err != nil {
		t.Fatalf("queued Write failed: %v", err)
	}
	if err := st.Reset(); err != nil {
		t.Fatalf("Reset failed: %v", err)
	}

	go func() {
		buf := make([]byte, 16)
		_, _ = server.ControlStream().Read(buf)
	}()

	pausedConn.ResumeWrites()

	// Also send a late FrameWindowUpdate for the already-reset stream ID.
	var winBuf [4]byte
	winBuf[3] = 64
	_ = client.enqueue(frame{typ: FrameWindowUpdate, streamID: st.ID(), payload: winBuf[:]}, false)

	// Drain both hiWrite and loWrite queues via a low-priority data write on another
	// stream plus a Ping to guarantee all frames above have been processed by server.readLoop.
	probeSt, err := client.OpenStream()
	if err != nil {
		t.Fatalf("probe OpenStream failed: %v", err)
	}
	srvProbe, err := server.GetOrCreateStream(probeSt.ID())
	if err != nil {
		t.Fatalf("server probe GetOrCreateStream failed: %v", err)
	}
	if _, err := probeSt.Write([]byte("flush")); err != nil {
		t.Fatalf("probe Write failed: %v", err)
	}
	got := make([]byte, 5)
	if _, err := io.ReadFull(srvProbe, got); err != nil || string(got) != "flush" {
		t.Fatalf("probe flush failed: %q err=%v", string(got), err)
	}
	if err := client.Ping(2 * time.Second); err != nil {
		t.Fatalf("session unhealthy after dropping late frames for reset stream: %v", err)
	}

	server.mu.Lock()
	_, stillPresent := server.streams[st.ID()]
	server.mu.Unlock()
	if stillPresent {
		t.Fatalf("reset stream %d was recreated in server.streams by queued data/window frames", st.ID())
	}

	if _, err := server.GetOrCreateStream(st.ID()); !errors.Is(err, ErrStreamClosed) {
		t.Fatalf("expected ErrStreamClosed for tombstoned stream %d, got %v", st.ID(), err)
	}
}
