//go:build windows

package workspace

import (
	"os/exec"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

type formatProcHandle struct {
	mu     sync.Mutex
	job    windows.Handle
	killed bool
}

func newFormatProcHandle() *formatProcHandle { return &formatProcHandle{} }

func configureFormatCmd(cmd *exec.Cmd, h *formatProcHandle) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_NO_WINDOW,
	}
	cmd.Cancel = func() error {
		return h.kill(cmd)
	}
}

func (h *formatProcHandle) attach(cmd *exec.Cmd) {
	if h == nil || cmd == nil || cmd.Process == nil || cmd.Process.Pid <= 0 {
		return
	}
	h.mu.Lock()
	if h.killed {
		h.mu.Unlock()
		_ = cmd.Process.Kill()
		return
	}
	h.mu.Unlock()

	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return
	}
	var limit windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	limit.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&limit)),
		uint32(unsafe.Sizeof(limit)),
	); err != nil {
		_ = windows.CloseHandle(job)
		return
	}
	proc, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
	if err != nil {
		_ = windows.CloseHandle(job)
		return
	}
	err = windows.AssignProcessToJobObject(job, proc)
	_ = windows.CloseHandle(proc)
	if err != nil {
		_ = windows.CloseHandle(job)
		return
	}

	h.mu.Lock()
	if h.killed {
		h.mu.Unlock()
		_ = windows.TerminateJobObject(job, 1)
		_ = windows.CloseHandle(job)
		return
	}
	h.job = job
	h.mu.Unlock()
}

func (h *formatProcHandle) kill(cmd *exec.Cmd) error {
	var job windows.Handle
	if h != nil {
		h.mu.Lock()
		h.killed = true
		job = h.job
		h.mu.Unlock()
	}
	var killErr error
	if job != 0 && job != windows.InvalidHandle {
		killErr = windows.TerminateJobObject(job, 1)
	}
	if cmd != nil && cmd.Process != nil {
		if job == 0 || job == windows.InvalidHandle || killErr != nil {
			if err := cmd.Process.Kill(); err != nil && killErr == nil {
				killErr = err
			}
		}
	}
	return killErr
}

func (h *formatProcHandle) close() {
	if h == nil {
		return
	}
	h.mu.Lock()
	job := h.job
	h.job = 0
	h.mu.Unlock()
	if job != 0 && job != windows.InvalidHandle {
		_ = windows.CloseHandle(job)
	}
}
