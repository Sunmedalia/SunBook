package mux

import (
	"bytes"
	"crypto/rand"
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
