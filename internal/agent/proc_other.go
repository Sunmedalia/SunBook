//go:build !unix

package agent

import "os/exec"

func configureCommandProcGroup(cmd *exec.Cmd) {
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return cmd.Process.Kill()
	}
}

func killCommandProcGroup(_ *exec.Cmd) {}
