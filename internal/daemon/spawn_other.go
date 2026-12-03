//go:build !(darwin || linux || freebsd || openbsd || netbsd || dragonfly)

package daemon

import "time"

const SpawnHelperArg = "--daemon-spawn-helper"

func IgnoreSIGHUP() {}

func RunSpawnHelper([]string) error { return ErrUnsupported }

func SpawnAndWait(string, []string, time.Duration) error { return ErrUnsupported }

func SignalReady(int, error) {}
