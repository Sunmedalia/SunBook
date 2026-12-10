//go:build windows

package acp

import (
	"os"
	"os/exec"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	winProcJobsMu sync.Mutex
	winProcJobs   = make(map[int]windows.Handle)
)

func configureProcGroup(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_NO_WINDOW
}

func attachProcGroupJob(cmd *exec.Cmd) func() {
	if cmd == nil || cmd.Process == nil || cmd.Process.Pid <= 0 {
		return nil
	}
	pid := cmd.Process.Pid
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil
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
		return nil
	}
	proc, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(pid))
	if err != nil {
		_ = windows.CloseHandle(job)
		return nil
	}
	err = windows.AssignProcessToJobObject(job, proc)
	_ = windows.CloseHandle(proc)
	if err != nil {
		_ = windows.CloseHandle(job)
		return nil
	}

	winProcJobsMu.Lock()
	winProcJobs[pid] = job
	winProcJobsMu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			winProcJobsMu.Lock()
			if cur, ok := winProcJobs[pid]; ok && cur == job {
				delete(winProcJobs, pid)
			}
			winProcJobsMu.Unlock()
			_ = windows.TerminateJobObject(job, 1)
			_ = windows.CloseHandle(job)
		})
	}
}

func signalProcGroupTerm(pid int) {
	signalProcGroupKill(pid)
}

func signalProcGroupKill(pid int) {
	if pid <= 0 {
		return
	}
	winProcJobsMu.Lock()
	job := winProcJobs[pid]
	winProcJobsMu.Unlock()
	if job != 0 && job != windows.InvalidHandle {
		_ = windows.TerminateJobObject(job, 1)
		return
	}
	if p, err := os.FindProcess(pid); err == nil {
		_ = p.Kill()
	}
}

func procGroupAlive(_ int) bool { return false }

func reapLingeringProcGroup(pid int) {
	if pid <= 0 {
		return
	}
	winProcJobsMu.Lock()
	job, ok := winProcJobs[pid]
	if ok {
		delete(winProcJobs, pid)
	}
	winProcJobsMu.Unlock()
	if ok && job != 0 && job != windows.InvalidHandle {
		_ = windows.TerminateJobObject(job, 1)
		_ = windows.CloseHandle(job)
	}
}
