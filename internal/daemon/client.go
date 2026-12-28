package daemon

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"sync"
	"time"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/clipboard"
)

// AttachOptions configures optional per-attach overrides forwarded to the daemon.
type AttachOptions struct{}

// Attach connects to a running daemon socket and proxies devTty I/O and resize
// events until the daemon detaches or exits. It always restores devTty before returning.
func Attach(sockPath, targetDir, targetFile string, devTty tcell.Tty) (DetachPayload, error) {
	return AttachWithOptions(sockPath, targetDir, targetFile, devTty, AttachOptions{})
}

// AttachWithOptions connects to a running daemon socket with optional per-attach
// overrides and proxies devTty I/O and resize events
// until the daemon detaches or exits. It always restores devTty before returning.
func AttachWithOptions(sockPath, targetDir, targetFile string, devTty tcell.Tty, opts AttachOptions) (DetachPayload, error) {
	conn, err := net.DialTimeout("unix", sockPath, 5*time.Second)
	if err != nil {
		return DetachPayload{}, err
	}
	ws, wsErr := devTty.WindowSize()
	if wsErr != nil || ws.Width <= 0 || ws.Height <= 0 {
		ws.Width, ws.Height = 80, 24
	}
	hello := HelloRequest{
		ProtocolVersion: ProtocolVersion,
		Mode:            ModeAttach,
		TargetDir:       CanonicalPath(targetDir),
		TargetFile:      CanonicalPath(targetFile),
		Width:           ws.Width,
		Height:          ws.Height,
		PixelWidth:      ws.PixelWidth,
		PixelHeight:     ws.PixelHeight,
		Env:             CollectClientEnv(),
		ToolEnv:         CollectClientToolEnv(),
		Multiplexer:     string(clipboard.DetectMultiplexer(os.Getenv)),
	}
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if err := WriteJSONFrame(conn, FrameHello, hello); err != nil {
		_ = conn.Close()
		return DetachPayload{}, err
	}
	typ, payload, err := ReadFrame(conn)
	if err != nil {
		_ = conn.Close()
		return DetachPayload{}, fmt.Errorf("daemon handshake failed: %w", err)
	}
	if typ != FrameWelcome {
		_ = conn.Close()
		return DetachPayload{}, fmt.Errorf("unexpected handshake frame %d", typ)
	}
	var welcome WelcomeResponse
	if err := DecodeJSONFrame(payload, &welcome); err != nil {
		_ = conn.Close()
		return DetachPayload{}, err
	}
	if !welcome.OK {
		_ = conn.Close()
		if welcome.Error != "" {
			return DetachPayload{}, errors.New(welcome.Error)
		}
		return DetachPayload{}, errors.New("daemon refused attach")
	}
	_ = conn.SetDeadline(time.Time{})

	if err := devTty.Start(); err != nil {
		_ = conn.Close()
		return DetachPayload{}, err
	}

	var connWriteMu sync.Mutex
	sendFrame := func(frameType byte, data []byte) error {
		connWriteMu.Lock()
		defer connWriteMu.Unlock()
		return WriteFrame(conn, frameType, data)
	}
	sendJSON := func(frameType byte, v any) error {
		connWriteMu.Lock()
		defer connWriteMu.Unlock()
		return WriteJSONFrame(conn, frameType, v)
	}

	stopCh := make(chan struct{})
	stdinDone := make(chan struct{})
	ctrlDone := make(chan struct{})

	resizeCh := make(chan bool, 1)
	devTty.NotifyResize(resizeCh)

	sigCh := make(chan os.Signal, 2)
	notifyClientSignals(sigCh)

	go func() {
		defer close(stdinDone)
		buf := make([]byte, 4096)
		for {
			n, readErr := devTty.Read(buf)
			if n > 0 {
				if err := sendFrame(FrameStdin, buf[:n]); err != nil {
					return
				}
			}
			if readErr != nil {
				select {
				case <-stopCh:
				default:
					// Local TTY vanished (e.g. PTY master closed); notify daemon so it
					// immediately detaches into background and let this client exit.
					_ = sendFrame(FrameClientBye, nil)
					_ = conn.Close()
				}
				return
			}
			select {
			case <-stopCh:
				return
			default:
			}
		}
	}()

	go func() {
		defer close(ctrlDone)
		for {
			select {
			case <-stopCh:
				return
			case <-resizeCh:
				if nextWS, err := devTty.WindowSize(); err == nil && nextWS.Width > 0 && nextWS.Height > 0 {
					_ = sendJSON(FrameResize, ResizePayload{
						Width:       nextWS.Width,
						Height:      nextWS.Height,
						PixelWidth:  nextWS.PixelWidth,
						PixelHeight: nextWS.PixelHeight,
					})
				}
			case <-sigCh:
				_ = sendFrame(FrameClientBye, nil)
				_ = conn.Close()
				return
			}
		}
	}()

	var notice DetachPayload
	var readErr error
	frameBuf := make([]byte, 0, 16*1024)
	for {
		var typ byte
		var payload []byte
		var err error
		typ, payload, err = ReadFrameInto(conn, frameBuf)
		if cap(payload) > cap(frameBuf) && cap(payload) <= 256*1024 {
			frameBuf = payload[:0]
		}
		if err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
				readErr = err
			}
			break
		}
		switch typ {
		case FrameStdout:
			if len(payload) > 0 {
				_ = writeAll(devTty, payload)
			}
		case FrameDetach:
			_ = DecodeJSONFrame(payload, &notice)
			readErr = nil
			goto done
		}
	}

done:
	close(stopCh)
	devTty.NotifyResize(nil)
	signal.Stop(sigCh)
	_ = devTty.Drain()
	select {
	case <-stdinDone:
	case <-time.After(250 * time.Millisecond):
	}
	select {
	case <-ctrlDone:
	case <-time.After(250 * time.Millisecond):
	}
	_ = devTty.Stop()
	_ = devTty.Close()
	_ = conn.Close()
	return notice, readErr
}
