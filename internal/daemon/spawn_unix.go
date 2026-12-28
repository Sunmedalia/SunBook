//go:build darwin || linux || freebsd || openbsd || netbsd || dragonfly

package daemon

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

// SpawnHelperArg is an internal argument used to double-exec the daemon so it
// is immediately reparented to PID 1 and never becomes a zombie while the
// launching client process is still running.
const SpawnHelperArg = "--daemon-spawn-helper"

// IgnoreSIGHUP detaches the daemon process from terminal hangup signals.
func IgnoreSIGHUP() {
	signal.Ignore(syscall.SIGHUP)
}

// RunSpawnHelper runs in the short-lived intermediate launcher process to start
// the actual Setsid daemon grandchild and exit immediately.
func RunSpawnHelper(args []string) error {
	exe, err := os.Executable()
	if err != nil {
		SignalReady(3, err)
		return err
	}
	devNull, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		SignalReady(3, err)
		return err
	}
	defer devNull.Close()

	readyFile := os.NewFile(3, "daemon-ready")
	if readyFile == nil {
		return errors.New("missing daemon ready pipe fd 3")
	}
	defer readyFile.Close()

	cmd := exec.Command(exe, args...)
	cmd.Stdin = devNull
	cmd.Stdout = devNull
	cmd.Stderr = devNull
	cmd.ExtraFiles = []*os.File{readyFile}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		_, _ = fmt.Fprintf(readyFile, "ERR:%s\n", strings.ReplaceAll(err.Error(), "\n", " "))
		return err
	}
	_ = cmd.Process.Release()
	return nil
}

// SpawnAndWait launches a detached sunbook daemon process directly with
// Setsid=true (single exec, avoiding an intermediate Go process launch) and
// waits on an anonymous startup pipe (child fd 3) until READY or error.
// A background waiter reaps the child if it exits before the client does;
// when the client detaches and exits first, PID 1 adopts the daemon.
func SpawnAndWait(exe string, args []string, timeout time.Duration) error {
	if timeout <= 0 {
		timeout = 8 * time.Second
	}
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	defer r.Close()

	devNull, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		_ = w.Close()
		return err
	}
	defer devNull.Close()

	fullArgs := append([]string{"--daemon-ready-fd=3"}, args...)
	cmd := exec.Command(exe, fullArgs...)
	cmd.Stdin = devNull
	cmd.Stdout = devNull
	cmd.Stderr = devNull
	cmd.ExtraFiles = []*os.File{w}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}

	if err := cmd.Start(); err != nil {
		_ = w.Close()
		return err
	}
	_ = w.Close()

	// Reap the daemon if it exits while this client is still running so it
	// never sits as a zombie; if this client exits first, PID 1 adopts it.
	go func() {
		_ = cmd.Wait()
	}()

	type result struct {
		line string
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		reader := bufio.NewReader(r)
		line, err := reader.ReadString('\n')
		ch <- result{line: strings.TrimSpace(line), err: err}
	}()

	select {
	case res := <-ch:
		if res.line == "READY" {
			return nil
		}
		if msg, ok := strings.CutPrefix(res.line, "ERR:"); ok {
			return errors.New(strings.TrimSpace(msg))
		}
		if res.err != nil {
			return fmt.Errorf("sunbook daemon failed during startup: %w", res.err)
		}
		return fmt.Errorf("unexpected daemon startup reply: %q", res.line)
	case <-time.After(timeout):
		return errors.New("timed out waiting for sunbook daemon to start")
	}
}

// SignalReady reports daemon startup status back to the launching client over
// the inherited pipe fd (if readyFD >= 3) and closes the fd.
func SignalReady(readyFD int, startErr error) {
	if readyFD < 3 {
		return
	}
	f := os.NewFile(uintptr(readyFD), "daemon-ready")
	if f == nil {
		return
	}
	defer f.Close()
	if startErr != nil {
		_, _ = fmt.Fprintf(f, "ERR:%s\n", strings.ReplaceAll(startErr.Error(), "\n", " "))
		return
	}
	_, _ = f.WriteString("READY\n")
}
