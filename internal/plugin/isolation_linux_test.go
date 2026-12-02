//go:build linux

package plugin

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLinuxLandlockFileBoundariesAndInheritance(t *testing.T) {
	if detectedLandlockABI() < 1 {
		t.Skip("kernel does not support Landlock LSM")
	}
	_, entry := fixture(t, "isolation", nil)
	outside := filepath.Join(t.TempDir(), "host-document")
	if err := os.WriteFile(outside, []byte("private host content"), 0600); err != nil {
		t.Fatal(err)
	}
	p, err := startProcess(entry)
	if err != nil {
		t.Fatal(err)
	}
	defer p.stop()

	for _, command := range []string{"read", "write", "child-read", "symlink-read", "hardlink-read"} {
		t.Run(command, func(t *testing.T) {
			if result := probe(t, p, command, outside); !strings.HasPrefix(result.Message, "denied:") {
				t.Fatalf("host file access escaped Landlock: %+v", result)
			}
		})
	}
	if result := probe(t, p, "read", filepath.Join(entry.Directory, "plugin.json")); result.Message != "allowed" {
		t.Fatalf("plugin cannot read its own package: %+v", result)
	}
	if result := probe(t, p, "write", filepath.Join(entry.Directory, "tampered")); !strings.HasPrefix(result.Message, "denied:") {
		t.Fatalf("plugin overwrote installed package: %+v", result)
	}
	if result := probe(t, p, "write", filepath.Join(p.scratch, "allowed")); result.Message != "allowed" {
		t.Fatalf("private scratch write failed: %+v", result)
	}
	neighbor, err := startProcess(entry)
	if err != nil {
		t.Fatal(err)
	}
	defer neighbor.stop()
	if result := probe(t, neighbor, "read", filepath.Join(p.scratch, "allowed")); !strings.HasPrefix(result.Message, "denied:") {
		t.Fatalf("neighbor plugin read another scratch dir: %+v", result)
	}
	if err := p.ping(context.Background()); err != nil {
		t.Fatal("denied operations broke plugin availability:", err)
	}
}

func TestLinuxLandlockNetworkRequiresPermission(t *testing.T) {
	if detectedLandlockABI() < 4 {
		t.Skip("kernel Landlock ABI < 4 does not restrict TCP networking")
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	for _, allowed := range []bool{false, true} {
		name := "blocked"
		var perms []string
		if allowed {
			name, perms = "permitted", []string{Network}
		}
		t.Run(name, func(t *testing.T) {
			_, entry := fixture(t, "isolation", perms)
			p, err := startProcess(entry)
			if err != nil {
				t.Fatal(err)
			}
			defer p.stop()
			result := probe(t, p, "network", listener.Addr().String())
			if (result.Message == "allowed") != allowed {
				t.Fatalf("TCP network enforcement mismatch (allowed=%v): %+v", allowed, result)
			}
		})
	}
}
