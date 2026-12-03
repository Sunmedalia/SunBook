package server

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"time"

	"sunbook/internal/remote/mux"
)

// Attach connects stdin/stdout to a running remote server Unix socket.
// This runs on the remote host via `ssh -T host sunbook --server-attach --socket ...`
// so no SSH TCP or Unix socket port-forwarding privileges are required.
func Attach(socketPath string) error {
	if socketPath == "" {
		return errors.New("socket path is required")
	}
	conn, err := net.DialTimeout("unix", socketPath, 5*time.Second)
	if err != nil {
		return fmt.Errorf("connect to sunbook server socket: %w", err)
	}
	defer conn.Close()

	var wg sync.WaitGroup
	errCh := make(chan error, 2)

	wg.Add(2)
	go func() {
		defer wg.Done()
		_, err := io.Copy(conn, os.Stdin)
		if uc, ok := conn.(*net.UnixConn); ok {
			_ = uc.CloseWrite()
		}
		errCh <- err
	}()
	go func() {
		defer wg.Done()
		_, err := io.Copy(os.Stdout, conn)
		errCh <- err
	}()

	err = <-errCh
	_ = conn.Close()
	// Stdin may remain blocked if the server closed first; exit promptly.
	if err != nil && !errors.Is(err, net.ErrClosed) && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

// Ping verifies that a sunbook --server daemon is actively listening and
// responsive on socketPath by completing a mux-level PING/PONG round-trip.
func Ping(socketPath string) error {
	if socketPath == "" {
		return errors.New("socket path is required")
	}
	conn, err := net.DialTimeout("unix", socketPath, 2*time.Second)
	if err != nil {
		return err
	}
	sess := mux.NewClient(conn)
	defer sess.Close()
	return sess.Ping(2 * time.Second)
}
