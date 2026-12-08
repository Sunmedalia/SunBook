//go:build unix

package server

import (
	"os"
	"os/exec"

	"github.com/creack/pty"
)

func startServerPTY(cmd *exec.Cmd, w, h int) (*os.File, error) {
	return pty.StartWithSize(cmd, &pty.Winsize{Cols: uint16(w), Rows: uint16(h)})
}

func resizeServerPTY(f *os.File, w, h int) error {
	return pty.Setsize(f, &pty.Winsize{Cols: uint16(w), Rows: uint16(h)})
}
