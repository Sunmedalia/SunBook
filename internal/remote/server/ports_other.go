//go:build !linux && !darwin

package server

import (
	"context"
	"fmt"
	"net"
	"os"

	"sunbook/internal/remote/protocol"
)

func supportsOSPortOwnerVerification() bool {
	return false
}

func detectListeningPorts(_ context.Context, _ bool) protocol.NetListPortsResult {
	return protocol.NetListPortsResult{Source: "unsupported"}
}

func verifyOSEstablishedPeerOwnedBySelf(_ context.Context, _, remoteAddr *net.TCPAddr) error {
	return fmt.Errorf("established peer ownership verification unsupported on this platform (%v): %w", remoteAddr, os.ErrPermission)
}
