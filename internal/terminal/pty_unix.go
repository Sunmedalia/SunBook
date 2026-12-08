//go:build unix

package terminal

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"syscall"
	"time"

	"github.com/creack/pty"
)

type localPTY struct{}

func startLocalPTY(shell string, args []string, dir string, env []string, w, h int) (io.ReadWriter, *os.File, *exec.Cmd, *localPTY, error) {
	cmd := exec.Command(shell, args...)
	cmd.Dir = dir
	cmd.Env = env
	f, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: uint16(w), Rows: uint16(h)})
	if err != nil {
		return nil, nil, nil, nil, err
	}
	return f, f, cmd, nil, nil
}

func (s *Session) waitLocalPTY(readDone <-chan struct{}) (int, error) {
	if s.cmd == nil {
		<-readDone
		return 0, nil
	}
	waitErr := s.cmd.Wait()
	// Snapshot any surviving processes still belonging to this POSIX session
	// right as cmd.Wait() reaps the shell (before closing s.done) so a later
	// Kill/Restart on an already-exited tab can confirm original session
	// ownership without risking PID reuse.
	if s.cmd.Process != nil && s.cmd.Process.Pid > 0 {
		shellPID := s.cmd.Process.Pid
		if survivors := listSessionMembers(shellPID); len(survivors) > 0 {
			s.exitSurvivors = make(map[int]int64, len(survivors))
			for _, m := range survivors {
				if m.pid == shellPID {
					continue
				}
				s.exitSurvivors[m.pid] = m.startTime
				if s.exitTTYDev <= 0 && m.ttyDev > 0 {
					s.exitTTYDev = m.ttyDev
				}
			}
		}
	}
	// Allow trailing PTY output to drain on normal shell exit without letting
	// an orphaned process holding the slave tty block exit notification forever.
	select {
	case <-readDone:
	case <-s.sendStop:
	case <-time.After(100 * time.Millisecond):
	}
	code := 0
	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			code = exitErr.ExitCode()
		} else {
			code = -1
		}
	}
	return code, waitErr
}

func (s *Session) resizeLocalPTY(w, h int) error {
	s.fdMu.RLock()
	closed := s.fdClosed
	file := s.file
	s.fdMu.RUnlock()
	if closed || file == nil {
		return nil
	}
	return pty.Setsize(file, &pty.Winsize{Cols: uint16(w), Rows: uint16(h)})
}

func (s *Session) detachLocalPTY() {
	var shellPID, fgPGID int
	if s.cmd != nil && s.cmd.Process != nil {
		shellPID = s.cmd.Process.Pid
	}

	s.fdMu.Lock()
	if !s.fdClosed && s.file != nil {
		fgPGID = foregroundPGID(s.file.Fd())
	}
	s.closeFGPGID = fgPGID
	s.fdMu.Unlock()

	s.closeStart = time.Now()
	select {
	case <-s.done:
		// Shell already exited before Kill/Restart. While our PTY master fd is
		// still open, check whether any survivors recorded at shell exit still
		// belong to this original POSIX session and start graceful SIGHUP.
		if shellPID > 0 && len(s.exitSurvivors) > 0 {
			if confirmed := filterConfirmedSessionMembers(shellPID, listSessionMembers(shellPID), s.exitSurvivors, s.exitTTYDev); len(confirmed) > 0 {
				s.closeReapSession = true
				signalMembers(confirmed, syscall.SIGHUP)
			}
		}
	default:
		s.closeAlive = true
		s.closeReapSession = true
		if shellPID > 0 {
			_ = syscall.Kill(-shellPID, syscall.SIGHUP)
		}
		if fgPGID > 0 && fgPGID != shellPID {
			_ = syscall.Kill(-fgPGID, syscall.SIGHUP)
		}
	}

	s.fdMu.Lock()
	s.fdClosed = true
	if s.file != nil {
		_ = s.file.Close()
	}
	s.fdMu.Unlock()
}

// signalMembers delivers sig to the given session members (signaling process
// groups first in parent-before-child order so a parent shell cannot react to
// a child dying before being signaled itself).
func signalMembers(members []sessionMember, sig syscall.Signal) bool {
	ordered := orderSessionMembersParentsFirst(members)
	if len(ordered) == 0 {
		return false
	}
	seenPGRP := make(map[int]bool, len(ordered))
	for _, m := range ordered {
		if m.pgrp > 0 && !seenPGRP[m.pgrp] {
			seenPGRP[m.pgrp] = true
			_ = syscall.Kill(-m.pgrp, sig)
		}
	}
	for _, m := range ordered {
		_ = syscall.Kill(m.pid, sig)
	}
	return true
}

func (s *Session) reapLocalPTY() {
	shellPID := 0
	if s.cmd != nil && s.cmd.Process != nil {
		shellPID = s.cmd.Process.Pid
	}
	if shellPID <= 0 || !s.closeReapSession {
		select {
		case <-s.done:
		case <-time.After(time.Second):
		}
		return
	}

	graceDeadline := s.closeStart.Add(500 * time.Millisecond)
	shellExited := !s.closeAlive
	if !shellExited {
		select {
		case <-s.done:
			shellExited = true
		default:
		}
		// Deliver SIGHUP to any remaining background process groups in this
		// session as well (detachLocalPTY already signaled -shellPID and -fgPGID).
		signalMembers(activeSessionMembers(shellPID, shellExited), syscall.SIGHUP)
	}

	// Wait up to the SIGHUP grace period for both the shell (s.done) and all
	// session descendants to exit cleanly. Shell exit notification alone does
	// not finish cleanup if background processes remain in the session.
	for {
		if !shellExited {
			remaining := time.Until(graceDeadline)
			if remaining <= 0 {
				break
			}
			timer := time.NewTimer(remaining)
			select {
			case <-s.done:
				timer.Stop()
				shellExited = true
			case <-timer.C:
			}
			if !shellExited {
				break
			}
		}
		if len(activeSessionMembers(shellPID, true)) == 0 {
			return
		}
		remaining := time.Until(graceDeadline)
		if remaining <= 0 {
			break
		}
		time.Sleep(min(25*time.Millisecond, remaining))
	}

	// Grace period expired with either the shell or session descendants still
	// alive: escalate to SIGKILL and wait until the entire session is gone.
	killDeadline := time.Now().Add(time.Second)
	for {
		if !shellExited {
			select {
			case <-s.done:
				shellExited = true
			default:
			}
		}
		if !shellExited {
			_ = syscall.Kill(-shellPID, syscall.SIGKILL)
			if s.closeFGPGID > 0 && s.closeFGPGID != shellPID {
				_ = syscall.Kill(-s.closeFGPGID, syscall.SIGKILL)
			}
		}
		alive := signalMembers(activeSessionMembers(shellPID, shellExited), syscall.SIGKILL)
		if shellExited && !alive {
			return
		}
		remaining := time.Until(killDeadline)
		if remaining <= 0 {
			return
		}
		step := min(20*time.Millisecond, remaining)
		if !shellExited {
			timer := time.NewTimer(step)
			select {
			case <-s.done:
				timer.Stop()
				shellExited = true
			case <-timer.C:
			}
		} else {
			time.Sleep(step)
		}
	}
}
