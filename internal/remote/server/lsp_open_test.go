package server

import (
	"strings"
	"testing"

	"sunbook/internal/config"
	"sunbook/internal/remote/protocol"
)

func TestOpenLSPRejectsPluginRelativeCommand(t *testing.T) {
	sess := &clientSession{}
	_, err := sess.openLSP(protocol.LSPOpenParams{
		StreamID: 1,
		Root:     t.TempDir(),
		Server: config.Server{
			Command: "./bundled-lsp",
		},
	})
	if err == nil {
		t.Fatal("expected openLSP to reject relative ./ command")
	}
	if !strings.Contains(err.Error(), "Remote-SSH") {
		t.Fatalf("unexpected error: %v", err)
	}
}
