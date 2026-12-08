//go:build darwin

package server

import (
	"context"
	"os"
	"os/exec"
	"time"

	"sunbook/internal/remote/protocol"
)

func detectListeningPorts(ctx context.Context, _ bool) protocol.NetListPortsResult {
	lsofBin := "/usr/sbin/lsof"
	if _, err := os.Stat(lsofBin); err != nil {
		if p, lerr := exec.LookPath("lsof"); lerr == nil {
			lsofBin = p
		} else {
			return protocol.NetListPortsResult{Source: "unsupported"}
		}
	}
	pctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()
	out, err := exec.CommandContext(pctx, lsofBin, "-nP", "-iTCP", "-sTCP:LISTEN", "-F", "pcutn").Output()
	if err != nil && len(out) == 0 {
		// lsof exits with code 1 when no matching listening sockets exist for the user.
		return protocol.NetListPortsResult{
			Source:  "lsof",
			Limited: os.Geteuid() != 0,
		}
	}
	return protocol.NetListPortsResult{
		Ports:   parseDarwinLsofPorts(string(out), os.Getuid()),
		Source:  "lsof",
		Limited: os.Geteuid() != 0,
	}
}
