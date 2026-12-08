//go:build windows

package server

import (
	"errors"
	"os"
	"os/exec"
)

func startServerPTY(*exec.Cmd, int, int) (*os.File, error) {
	return nil, errors.New("remote server PTY is only supported on Unix hosts")
}

func resizeServerPTY(*os.File, int, int) error {
	return errors.New("remote server PTY is only supported on Unix hosts")
}
