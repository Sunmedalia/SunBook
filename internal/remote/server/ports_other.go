//go:build !linux && !darwin

package server

import (
	"context"

	"sunbook/internal/remote/protocol"
)

func detectListeningPorts(_ context.Context, _ bool) protocol.NetListPortsResult {
	return protocol.NetListPortsResult{Source: "unsupported"}
}
