//go:build !darwin && !linux

package terminal

import "syscall"

func foregroundPGID(fd uintptr) int { return 0 }

func processGroupMembers(pgid int) []ProcessInfo { return nil }

func killSessionMembers(sid int, sig syscall.Signal) {}
