//go:build !(darwin || linux || freebsd || openbsd || netbsd || dragonfly)

package daemon

import (
	"os"
	"os/signal"
)

func notifyClientSignals(ch chan<- os.Signal) {
	signal.Notify(ch, os.Interrupt)
}
