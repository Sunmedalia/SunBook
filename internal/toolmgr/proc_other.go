//go:build !darwin && !linux && !freebsd && !openbsd && !netbsd && !dragonfly

package toolmgr

import (
	"os/exec"
	"time"
)

func configureCommandCancellation(cmd *exec.Cmd) {
	cmd.WaitDelay = 500 * time.Millisecond
}
