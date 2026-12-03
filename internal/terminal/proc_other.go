//go:build !darwin && !linux

package terminal

func foregroundPGID(fd uintptr) int { return 0 }

func processGroupMembers(pgid int) []ProcessInfo { return nil }

func listSessionMembers(sid int) []sessionMember { return nil }
