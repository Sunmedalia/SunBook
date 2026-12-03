//go:build darwin || linux || freebsd || openbsd || netbsd || dragonfly

package daemon

import (
	"os"
	"os/signal"
	"syscall"
)

func notifyClientSignals(ch chan<- os.Signal) {
	signal.Notify(ch, syscall.SIGHUP, syscall.SIGTERM)
}
