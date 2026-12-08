package server

import (
	"context"
	"net"
	"testing"
	"time"

	"sunbook/internal/workspace"
)

func TestParseLinuxProcNetTCPAndDedup(t *testing.T) {
	// Little-endian sample on x86_64/arm64 Linux:
	// 0100007F -> 127.0.0.1, 00000000 -> 0.0.0.0
	// 0BB8 -> 3000, 1435 -> 5173, 0016 -> 22
	sampleV4 := `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 0100007F:1435 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 12345 1 0000000000000000 100 0 0 10 0
   1: 00000000:0BB8 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 23456 1 0000000000000000 100 0 0 10 0
   2: 00000000:0016 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 34567 1 0000000000000000 100 0 0 10 0
   3: 0100007F:9999 0100007F:1435 01 00000000:00000000 00:00000000 00000000  1000        0 45678 1 0000000000000000 100 0 0 10 0
`
	v4 := parseLinuxProcNetTCP(sampleV4, false)
	if len(v4) != 3 {
		t.Fatalf("expected 3 TCP_LISTEN entries (ignoring st=01), got %d: %+v", len(v4), v4)
	}
	if v4[0].Port != 5173 || v4[0].UID != 1000 || v4[0].Inode != "12345" {
		t.Fatalf("unexpected v4[0]: %+v", v4[0])
	}
	if v4[1].Port != 3000 || v4[1].BindAddress != "0.0.0.0" {
		t.Fatalf("unexpected v4[1]: %+v", v4[1])
	}

	// IPv6 dual-stack listener on [::]:3000 and loopback [::1]:8000 (0x1F40).
	sampleV6 := `  sl  local_address                         remote_address                        st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000000000000000000000000000:0BB8 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 55555 1 0
   1: 00000000000000000000000001000000:1F40 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 66666 1 0
`
	v6 := parseLinuxProcNetTCP(sampleV6, true)
	if len(v6) != 2 || v6[0].Port != 3000 || v6[1].Port != 8000 {
		t.Fatalf("unexpected v6 entries: %+v", v6)
	}

	// Combine and verify deduplication & system port filtering.
	combined := []workspace.RemoteListeningPort{
		{Port: 3000, BindAddress: "::", Protocol: "tcp6", OwnedBySelf: true},
		{Port: 3000, BindAddress: "0.0.0.0", Protocol: "tcp", PID: 42, Process: "node", OwnedBySelf: true},
		{Port: 22, BindAddress: "0.0.0.0", Protocol: "tcp", PID: 1, Process: "sshd", OwnedBySelf: false},
		{Port: 8080, BindAddress: "127.0.0.1", Protocol: "tcp", PID: 99, Process: "docker-proxy", OwnedBySelf: false},
	}
	norm := normalizeListeningPorts(combined, false)
	if len(norm) != 2 {
		t.Fatalf("expected 2 non-system deduped ports, got %+v", norm)
	}
	if norm[0].Port != 3000 || norm[0].BindAddress != "0.0.0.0" || norm[0].Process != "node" || !norm[0].OwnedBySelf {
		t.Fatalf("expected OwnedBySelf IPv4-preferred port 3000 first, got %+v", norm[0])
	}
	if norm[1].Port != 8080 {
		t.Fatalf("expected port 8080 second, got %+v", norm[1])
	}

	normWithSys := normalizeListeningPorts(combined, true)
	if len(normWithSys) != 3 {
		t.Fatalf("expected 3 ports when includeSystem=true, got %+v", normWithSys)
	}
}

func TestParseDarwinLsofPorts(t *testing.T) {
	sample := `p1234
cnode
n127.0.0.1:5173
n[::1]:5173
p2222
cControlCenter
n*:5000
p3333
cpython3
n*:8000 (LISTEN)
n[::1]:9000
`
	raw := parseDarwinLsofPorts(sample)
	if len(raw) != 5 {
		t.Fatalf("expected 5 raw lsof records, got %d: %+v", len(raw), raw)
	}
	norm := normalizeListeningPorts(raw, false)
	// ControlCenter:5000 must be filtered out; 5173 dual-stack merged to 127.0.0.1.
	if len(norm) != 3 {
		t.Fatalf("expected 3 normalized darwin ports, got %+v", norm)
	}
	if norm[0].Port != 5173 || norm[0].BindAddress != "127.0.0.1" || norm[0].Process != "node" {
		t.Fatalf("unexpected norm[0]: %+v", norm[0])
	}
	if norm[1].Port != 8000 || norm[1].BindAddress != "0.0.0.0" || norm[1].Process != "python3" {
		t.Fatalf("unexpected norm[1]: %+v", norm[1])
	}
	if norm[2].Port != 9000 || norm[2].BindAddress != "::1" || norm[2].Protocol != "tcp6" {
		t.Fatalf("unexpected norm[2]: %+v", norm[2])
	}
}

func TestLiveLoopbackPortDetection(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Skipf("cannot bind loopback port in this environment: %v", err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cache := newPortProbeCache()
	res := cache.list(ctx, true)
	if res.Source == "unsupported" {
		t.Skip("port detection unsupported on this OS")
	}
	found := false
	for _, p := range res.Ports {
		if p.Port == port {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected live loopback listener on port %d in probe result (source=%s): %+v", port, res.Source, res.Ports)
	}
}
