//go:build linux

package terminal

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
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

	// Fast path: start from the process group leader and walk /proc/<pid>/task/*/children,
	// verifying each member's real pgrp from /proc/<pid>/stat.
	visited := map[int]bool{}
	queue := []int{pgid}
	var out []ProcessInfo
	childrenSupported := true

	if info, matched := readLinuxProcInPGRP(pgid, pgid); matched {
		visited[pgid] = true
		out = append(out, info)
		children, ok := readLinuxChildren(pgid)
		if !ok {
			childrenSupported = false
		}
		queue = children
		for len(queue) > 0 && len(out) < 64 {
			pid := queue[0]
			queue = queue[1:]
			if pid <= 0 || visited[pid] {
				continue
			}
			visited[pid] = true
			if childInfo, ok := readLinuxProcInPGRP(pid, pgid); ok {
				out = append(out, childInfo)
				nextChildren, childOK := readLinuxChildren(pid)
				if !childOK {
					childrenSupported = false
				}
				for _, c := range nextChildren {
					if !visited[c] {
						queue = append(queue, c)
					}
				}
			}
		}
		if childrenSupported {
			return out
		}
	}

	// Fallback path: handles exited process group leaders (where /proc/<pgid> no
	// longer exists while other group members remain in the foreground) and
	// kernels without CONFIG_PROC_CHILDREN.
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return out
	}
	for _, entry := range entries {
		if len(out) >= 64 {
			break
		}
		if !entry.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 0 || visited[pid] {
			continue
		}
		if info, matched := readLinuxProcInPGRP(pid, pgid); matched {
			visited[pid] = true
			out = append(out, info)
		}
	}
	return out
}

func readLinuxProcInPGRP(pid, wantPGID int) (ProcessInfo, bool) {
	base := filepath.Join("/proc", strconv.Itoa(pid))
	statData, err := os.ReadFile(filepath.Join(base, "stat"))
	if err != nil {
		return ProcessInfo{}, false
	}
	ppid, pgrp, ok := parseLinuxStatPGRP(statData)
	if !ok || pgrp != wantPGID {
		return ProcessInfo{}, false
	}

	cmdline, err := os.ReadFile(filepath.Join(base, "cmdline"))
	var args []string
	if err == nil && len(cmdline) > 0 {
		for _, part := range bytes.Split(cmdline, []byte{0}) {
			if len(part) > 0 {
				args = append(args, string(part))
				if len(args) >= 64 {
					break
				}
			}
		}
	}
	if len(args) == 0 {
		comm, commErr := os.ReadFile(filepath.Join(base, "comm"))
		if commErr != nil {
			return ProcessInfo{}, false
		}
		name := strings.TrimSpace(string(comm))
		if name == "" {
			return ProcessInfo{}, false
		}
		args = []string{name}
	}
	execPath, _ := os.Readlink(filepath.Join(base, "exe"))
	return ProcessInfo{
		PID:      pid,
		PPID:     ppid,
		PGID:     pgrp,
		ExecPath: execPath,
		Args:     args,
	}, true
}

func readLinuxChildren(pid int) ([]int, bool) {
	taskDir := filepath.Join("/proc", strconv.Itoa(pid), "task")
	entries, err := os.ReadDir(taskDir)
	if err != nil {
		return nil, false
	}
	var children []int
	readable := false
	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join(taskDir, entry.Name(), "children"))
		if err != nil {
			continue
		}
		readable = true
		for _, field := range strings.Fields(string(data)) {
			if child, err := strconv.Atoi(field); err == nil && child > 0 {
				children = append(children, child)
			}
		}
	}
	return children, readable
}

func listSessionMembers(sid int) []sessionMember {
	if sid <= 0 {
		return nil
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	var members []sessionMember
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 0 {
			continue
		}
		statData, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "stat"))
		if err != nil {
			continue
		}
		state, ppid, pgrp, session, ttyNr, startTime, ok := parseLinuxStatSession(statData)
		if !ok || session != sid || state == 'Z' || state == 'X' || state == 'x' {
			continue
		}
		members = append(members, sessionMember{
			pid:       pid,
			ppid:      ppid,
			pgrp:      pgrp,
			startTime: startTime,
			ttyDev:    ttyNr,
		})
	}
	return members
}
