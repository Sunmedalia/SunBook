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
	visited := map[int]bool{}
	queue := []int{pgid}
	var out []ProcessInfo

	for len(queue) > 0 && len(out) < 64 {
		pid := queue[0]
		queue = queue[1:]
		if pid <= 0 || visited[pid] {
			continue
		}
		visited[pid] = true

		info, ok := readLinuxProc(pid, pgid)
		if ok {
			out = append(out, info)
		}
		for _, child := range readLinuxChildren(pid) {
			if !visited[child] {
				queue = append(queue, child)
			}
		}
	}
	return out
}

func readLinuxProc(pid, pgid int) (ProcessInfo, bool) {
	base := filepath.Join("/proc", strconv.Itoa(pid))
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
		PGID:     pgid,
		ExecPath: execPath,
		Args:     args,
	}, true
}

func readLinuxChildren(pid int) []int {
	taskDir := filepath.Join("/proc", strconv.Itoa(pid), "task")
	entries, err := os.ReadDir(taskDir)
	if err != nil {
		return nil
	}
	var children []int
	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join(taskDir, entry.Name(), "children"))
		if err != nil {
			continue
		}
		for _, field := range strings.Fields(string(data)) {
			if child, err := strconv.Atoi(field); err == nil && child > 0 {
				children = append(children, child)
			}
		}
	}
	return children
}
