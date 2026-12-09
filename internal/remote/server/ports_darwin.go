//go:build darwin

package server

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"time"

	"sunbook/internal/remote/protocol"
)

func findLsofBinary() string {
	const defaultLsof = "/usr/sbin/lsof"
	if _, err := os.Stat(defaultLsof); err == nil {
		return defaultLsof
	}
	if p, err := exec.LookPath("lsof"); err == nil {
		return p
	}
	return ""
}

func supportsOSPortOwnerVerification() bool {
	return findLsofBinary() != ""
}

func detectListeningPorts(ctx context.Context, _ bool) protocol.NetListPortsResult {
	lsofBin := findLsofBinary()
	if lsofBin == "" {
		return protocol.NetListPortsResult{Source: "unsupported"}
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

func verifyOSEstablishedPeerOwnedBySelf(ctx context.Context, localAddr, remoteAddr *net.TCPAddr) error {
	if localAddr == nil || remoteAddr == nil {
		return fmt.Errorf("missing TCP endpoint addresses for peer ownership check: %w", os.ErrPermission)
	}
	lsofBin := findLsofBinary()
	if lsofBin == "" {
		return fmt.Errorf("cannot verify established peer owner without lsof: %w", os.ErrPermission)
	}
	selfUID := os.Getuid()
	portFilter := fmt.Sprintf("-iTCP:%d", localAddr.Port)
	// lsof inspects process FDs, so the peer's accepted socket appears once
	// accept() runs; retry briefly only when the reverse tuple is not yet visible.
	backoffs := []time.Duration{0, 15 * time.Millisecond, 35 * time.Millisecond, 75 * time.Millisecond}
	for _, delay := range backoffs {
		if delay > 0 {
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
		pctx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
		// Query all TCP sockets on localAddr.Port with -F pcutnT and filter
		// post-handshake transferable states (ESTABLISHED, FIN_WAIT_1,
		// FIN_WAIT_2, CLOSE_WAIT) in Go so half-closed banner/streaming peers
		// remain verifiable while rejecting TIME_WAIT/LISTEN/pre-handshake.
		out, _ := exec.CommandContext(pctx, lsofBin, "-nP", portFilter, "-F", "pcutnT").Output()
		cancel()
		entries := parseDarwinLsofEstablished(string(out))
		found, owned := verifyEstablishedPeerEntries(entries, localAddr, remoteAddr, selfUID)
		if found {
			if owned {
				return nil
			}
			return fmt.Errorf("established remote peer %s is owned by another user: %w", remoteAddr.String(), os.ErrPermission)
		}
	}
	return fmt.Errorf("could not verify current-user ownership of established remote peer %s: %w", remoteAddr.String(), os.ErrPermission)
}
