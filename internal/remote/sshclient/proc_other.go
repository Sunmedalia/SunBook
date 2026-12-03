//go:build !unix

package sshclient

import "os/exec"

func detachControllingTTY(cmd *exec.Cmd) {}
