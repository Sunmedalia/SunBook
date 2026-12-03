//go:build !(darwin || linux || freebsd || openbsd || netbsd || dragonfly)

package daemon

import "time"

func IgnoreSIGHUP() {}

func SpawnAndWait(string, []string, time.Duration) error { return ErrUnsupported }

func SignalReady(int, error) {}
