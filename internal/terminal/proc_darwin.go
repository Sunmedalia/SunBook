//go:build darwin

package terminal

import (
	"bytes"
	"encoding/binary"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

const (
	darwinCtlKern       = 1
	darwinKernProcArgs2 = 49
	darwinSZOMB         = 5 // <sys/proc.h> SZOMB: awaiting collection by parent
)

func foregroundPGID(fd uintptr) int {
	pgid, err := unix.IoctlGetInt(int(fd), unix.TIOCGPGRP)
	if err != nil || pgid <= 0 {
		return 0
	}
	return pgid
}

func processGroupMembers(pgid int) []ProcessInfo {
	if pgid <= 0 {
		return nil
	}
	kprocs, err := unix.SysctlKinfoProcSlice("kern.proc.pgrp", pgid)
	if err != nil || len(kprocs) == 0 {
		// Fallback to inspecting the process group leader directly.
		if execPath, args, ok := darwinProcArgs(pgid); ok {
			return []ProcessInfo{{PID: pgid, PGID: pgid, ExecPath: execPath, Args: args}}
		}
		return nil
	}
	out := make([]ProcessInfo, 0, len(kprocs))
	for _, kp := range kprocs {
		pid := int(kp.Proc.P_pid)
		if pid <= 0 {
			continue
		}
		info := ProcessInfo{
			PID:  pid,
			PPID: int(kp.Eproc.Ppid),
			PGID: pgid,
		}
		if execPath, args, ok := darwinProcArgs(pid); ok {
			info.ExecPath = execPath
			info.Args = args
		} else if comm := darwinCString(kp.Proc.P_comm[:]); comm != "" {
			info.Args = []string{comm}
		}
		out = append(out, info)
	}
	return out
}

func darwinCString(raw []byte) string {
	if i := bytes.IndexByte(raw, 0); i >= 0 {
		raw = raw[:i]
	}
	return string(raw)
}

func darwinProcArgs(pid int) (string, []string, bool) {
	mib := [3]int32{darwinCtlKern, darwinKernProcArgs2, int32(pid)}
	var size uintptr
	if err := darwinSysctl(mib[:], nil, &size); err != nil || size < 4 {
		return "", nil, false
	}
	if size > 1<<20 {
		size = 1 << 20
	}
	buf := make([]byte, size)
	if err := darwinSysctl(mib[:], &buf[0], &size); err != nil || size < 4 {
		return "", nil, false
	}
	return parseDarwinProcArgs2(buf[:size])
}

func darwinSysctl(mib []int32, old *byte, oldlen *uintptr) error {
	_, _, errno := unix.Syscall6(
		unix.SYS___SYSCTL,
		uintptr(unsafe.Pointer(&mib[0])),
		uintptr(len(mib)),
		uintptr(unsafe.Pointer(old)),
		uintptr(unsafe.Pointer(oldlen)),
		0,
		0,
	)
	if errno != 0 {
		return syscall.Errno(errno)
	}
	return nil
}

func parseDarwinProcArgs2(raw []byte) (string, []string, bool) {
	if len(raw) < 4 {
		return "", nil, false
	}
	argc := int(binary.LittleEndian.Uint32(raw[:4]))
	if argc < 0 || argc > 1024 {
		argc = 1024
	}
	rest := raw[4:]
	nul := bytes.IndexByte(rest, 0)
	if nul < 0 {
		return string(rest), nil, true
	}
	execPath := string(rest[:nul])
	i := nul
	for i < len(rest) && rest[i] == 0 {
		i++
	}
	limit := min(argc, 64)
	args := make([]string, 0, limit)
	for len(args) < limit && i < len(rest) {
		end := bytes.IndexByte(rest[i:], 0)
		if end < 0 {
			args = append(args, string(rest[i:]))
			break
		}
		args = append(args, string(rest[i:i+end]))
		i += end + 1
	}
	return execPath, args, true
}

func listSessionMembers(sid int) []sessionMember {
	if sid <= 0 {
		return nil
	}
	kprocs, err := unix.SysctlKinfoProcSlice("kern.proc.all", 0)
	if err != nil {
		return nil
	}
	var members []sessionMember
	for _, kp := range kprocs {
		pid := int(kp.Proc.P_pid)
		if pid <= 0 || kp.Proc.P_stat == darwinSZOMB {
			continue
		}
		if s, err := unix.Getsid(pid); err != nil || s != sid {
			continue
		}
		members = append(members, sessionMember{
			pid:       pid,
			ppid:      int(kp.Eproc.Ppid),
			pgrp:      int(kp.Eproc.Pgid),
			startTime: int64(kp.Proc.P_starttime.Sec)*1_000_000 + int64(kp.Proc.P_starttime.Usec),
			ttyDev:    int64(kp.Eproc.Tdev),
		})
	}
	return members
}
