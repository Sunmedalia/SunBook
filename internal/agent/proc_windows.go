//go:build windows

package agent

import (
	"io"
	"os/exec"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

func configureCommandProcGroup(cmd *exec.Cmd) {
	ConfigureBackgroundCmd(cmd)
}

func killCommandProcGroup(_ *exec.Cmd) {}

// ConfigureBackgroundCmd marks cmd so Windows does not pop up a console window
// when launching background helper processes (MCP servers, lifecycle hooks).
func ConfigureBackgroundCmd(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_NO_WINDOW
}

type winJobCloser struct {
	mu  sync.Mutex
	job windows.Handle
	cmd *exec.Cmd
}

func (c *winJobCloser) Close() error {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	job := c.job
	c.job = 0
	cmd := c.cmd
	c.mu.Unlock()
	if job != 0 && job != windows.InvalidHandle {
		_ = windows.TerminateJobObject(job, 1)
		_ = windows.CloseHandle(job)
		return nil
	}
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	return nil
}

// AttachProcessJob attaches a started subprocess to a Windows Job Object with
// JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE so closing the returned handle or exiting
// SunBook terminates the entire descendant tree cleanly.
func AttachProcessJob(cmd *exec.Cmd) io.Closer {
	if cmd == nil || cmd.Process == nil || cmd.Process.Pid <= 0 {
		return noopCloser{}
	}
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return &winJobCloser{cmd: cmd}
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
		return &winJobCloser{cmd: cmd}
	}
	proc, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
	if err != nil {
		_ = windows.CloseHandle(job)
		return &winJobCloser{cmd: cmd}
	}
	err = windows.AssignProcessToJobObject(job, proc)
	_ = windows.CloseHandle(proc)
	if err != nil {
		_ = windows.CloseHandle(job)
		return &winJobCloser{cmd: cmd}
	}
	return &winJobCloser{job: job, cmd: cmd}
}

type noopCloser struct{}

func (noopCloser) Close() error { return nil }
