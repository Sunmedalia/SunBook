package server

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/sourcegraph/jsonrpc2"
	"sunbook/internal/remote/mux"
	"sunbook/internal/remote/protocol"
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
	uidSelf := 1000
	uidOther := 1001
	uidRoot := 0
	combined := []workspace.RemoteListeningPort{
		{Port: 3000, BindAddress: "::", Protocol: "tcp6", PID: 42, UID: &uidSelf, Process: "node", OwnedBySelf: true},
		{Port: 3000, BindAddress: "0.0.0.0", Protocol: "tcp", PID: 42, UID: &uidSelf, Process: "node", OwnedBySelf: true},
		{Port: 22, BindAddress: "0.0.0.0", Protocol: "tcp", PID: 1, UID: &uidRoot, Process: "sshd", OwnedBySelf: false},
		{Port: 8080, BindAddress: "127.0.0.1", Protocol: "tcp", PID: 99, UID: &uidOther, Process: "docker-proxy", OwnedBySelf: false},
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

func TestNormalizeListeningPortsPreservesDistinctOwnersAndEndpoints(t *testing.T) {
	uidSelf := 1000
	uidOther := 1001

	// Regression: IPv4 listener owned by another account + IPv6 listener owned by
	// self on the same port must NOT merge or transfer OwnedBySelf/PID/Process to
	// the IPv4 endpoint.
	raw := []workspace.RemoteListeningPort{
		{Port: 3000, BindAddress: "127.0.0.1", Protocol: "tcp", PID: 0, UID: &uidOther, Process: "", OwnedBySelf: false},
		{Port: 3000, BindAddress: "::1", Protocol: "tcp6", PID: 42, UID: &uidSelf, Process: "vite", OwnedBySelf: true},
		// Unknown PID dual-stack cannot be confirmed as the same process; preserve both.
		{Port: 4000, BindAddress: "0.0.0.0", Protocol: "tcp", PID: 0, UID: &uidSelf, OwnedBySelf: true},
		{Port: 4000, BindAddress: "::", Protocol: "tcp6", PID: 0, UID: &uidSelf, OwnedBySelf: true},
		// Specific NIC + loopback of same PID must stay separate endpoints.
		{Port: 5000, BindAddress: "10.0.0.5", Protocol: "tcp", PID: 77, UID: &uidSelf, Process: "api", OwnedBySelf: true},
		{Port: 5000, BindAddress: "127.0.0.1", Protocol: "tcp", PID: 77, UID: &uidSelf, Process: "api", OwnedBySelf: true},
		// Confirmed same PID + same UID dual-stack wildcard merges cleanly to IPv4.
		{Port: 6000, BindAddress: "::", Protocol: "tcp6", PID: 88, UID: &uidSelf, Process: "next", OwnedBySelf: true},
		{Port: 6000, BindAddress: "0.0.0.0", Protocol: "tcp", PID: 88, UID: &uidSelf, Process: "next", OwnedBySelf: true},
	}

	norm := normalizeListeningPorts(raw, false)
	if len(norm) != 7 {
		t.Fatalf("expected 7 normalized endpoints, got %d: %+v", len(norm), norm)
	}

	var foundV4Other, foundV6Self bool
	for _, p := range norm {
		if p.Port == 3000 && p.BindAddress == "127.0.0.1" {
			foundV4Other = true
			if p.OwnedBySelf || p.PID != 0 || p.Process != "" || p.UID == nil || *p.UID != uidOther {
				t.Fatalf("other user's IPv4 endpoint inherited self ownership/process: %+v", p)
			}
		}
		if p.Port == 3000 && p.BindAddress == "::1" {
			foundV6Self = true
			if !p.OwnedBySelf || p.PID != 42 || p.Process != "vite" || p.UID == nil || *p.UID != uidSelf {
				t.Fatalf("self IPv6 endpoint corrupted: %+v", p)
			}
		}
	}
	if !foundV4Other || !foundV6Self {
		t.Fatalf("expected both 127.0.0.1:3000 (other) and ::1:3000 (self) to remain distinct, got %+v", norm)
	}

	var p4000Addrs []string
	var p5000Addrs []string
	var p6000Addrs []string
	for _, p := range norm {
		switch p.Port {
		case 4000:
			p4000Addrs = append(p4000Addrs, p.BindAddress)
		case 5000:
			p5000Addrs = append(p5000Addrs, p.BindAddress)
		case 6000:
			p6000Addrs = append(p6000Addrs, p.BindAddress)
		}
	}
	if len(p4000Addrs) != 2 {
		t.Fatalf("expected unknown-PID 4000 IPv4+IPv6 listeners to stay distinct, got %v", p4000Addrs)
	}
	if len(p5000Addrs) != 2 {
		t.Fatalf("expected specific NIC + loopback 5000 listeners to stay distinct, got %v", p5000Addrs)
	}
	if len(p6000Addrs) != 1 || p6000Addrs[0] != "0.0.0.0" {
		t.Fatalf("expected confirmed dual-stack 6000 listener to collapse to 0.0.0.0, got %v", p6000Addrs)
	}
}

func TestParseDarwinLsofPorts(t *testing.T) {
	sample := `p1234
cnode
u501
f10
tIPv4
n127.0.0.1:5173
f11
tIPv6
n[::1]:5173
p2222
cControlCenter
u501
f5
tIPv4
n*:5000
p3333
cpython3
u501
f7
tIPv4
n*:8000 (LISTEN)
f8
tIPv6
n*:8081 (LISTEN)
f9
tIPv6
n[::1]:9000
p4444
cother-svc
u502
f4
tIPv4
n127.0.0.1:7000
p5555
cunknown-uid-svc
f4
tIPv4
n127.0.0.1:7001
`
	raw := parseDarwinLsofPorts(sample, 501)
	if len(raw) != 8 {
		t.Fatalf("expected 8 raw lsof records, got %d: %+v", len(raw), raw)
	}
	norm := normalizeListeningPorts(raw, false)
	// ControlCenter:5000 must be filtered out; 5173 dual-stack of same PID+UID merged to 127.0.0.1.
	if len(norm) != 6 {
		t.Fatalf("expected 6 normalized darwin ports, got %+v", norm)
	}
	byPort := map[int]workspace.RemoteListeningPort{}
	for _, p := range norm {
		byPort[p.Port] = p
	}
	if p := byPort[5173]; p.BindAddress != "127.0.0.1" || p.Process != "node" || !p.OwnedBySelf || p.UID == nil || *p.UID != 501 {
		t.Fatalf("unexpected 5173: %+v", p)
	}
	if p := byPort[8000]; p.BindAddress != "0.0.0.0" || p.Protocol != "tcp" || !p.OwnedBySelf {
		t.Fatalf("unexpected 8000 (IPv4 wildcard): %+v", p)
	}
	if p := byPort[8081]; p.BindAddress != "::" || p.Protocol != "tcp6" || !p.OwnedBySelf {
		t.Fatalf("expected IPv6 wildcard *:8081 to preserve ::/tcp6, got %+v", p)
	}
	if p := byPort[9000]; p.BindAddress != "::1" || p.Protocol != "tcp6" || !p.OwnedBySelf {
		t.Fatalf("unexpected 9000: %+v", p)
	}
	if p := byPort[7000]; p.OwnedBySelf || p.UID == nil || *p.UID != 502 {
		t.Fatalf("other user's lsof port 7000 must have OwnedBySelf=false and UID=502, got %+v", p)
	}
	if p := byPort[7001]; p.OwnedBySelf || p.UID != nil {
		t.Fatalf("lsof port 7001 without UID must have OwnedBySelf=false and UID=nil, got %+v", p)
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

func TestServerNetDialOnResetStreamReturnsCanceledWithoutDialing(t *testing.T) {
	srv, rpcConn, _, cleanup := startWatchTestServer(t, defaultWatchOptions())
	defer cleanup()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Target TCP server that counts accepted connections.
	targetLn, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer targetLn.Close()
	accepted := make(chan struct{}, 1)
	go func() {
		conn, err := targetLn.Accept()
		if err != nil {
			return
		}
		_ = conn.Close()
		accepted <- struct{}{}
	}()

	// Dial a separate mux client directly so we control FrameReset ordering before net.dial.
	rawConn, err := net.Dial("unix", srv.opts.SocketPath)
	if err != nil {
		t.Fatal(err)
	}
	defer rawConn.Close()
	_ = rpcConn // keep helper server alive

	cMux := mux.NewClient(rawConn)
	defer cMux.Close()
	cRPC := jsonrpc2.NewConn(ctx, jsonrpc2.NewBufferedStream(cMux.ControlStream(), jsonrpc2.VSCodeObjectCodec{}), jsonrpc2.HandlerWithError(func(context.Context, *jsonrpc2.Conn, *jsonrpc2.Request) (any, error) {
		return nil, nil
	}))
	var hello protocol.AuthHelloResult
	if err := cRPC.Call(ctx, protocol.MethodAuthHello, protocol.AuthHelloParams{
		ProtocolVersion: protocol.ProtocolVersion,
		ClientBuildID:   "0.5.8-watch-test",
		Token:           srv.Token(),
	}, &hello); err != nil {
		t.Fatal(err)
	}

	st, err := cMux.OpenStream()
	if err != nil {
		t.Fatal(err)
	}
	// Reset the stream and flush with Ping so server receives FrameReset BEFORE net.dial arrives.
	if err := st.Reset(); err != nil {
		t.Fatal(err)
	}
	if err := cMux.Ping(2 * time.Second); err != nil {
		t.Fatal(err)
	}

	var dialRes protocol.BoolResult
	err = cRPC.Call(ctx, protocol.MethodNetDial, protocol.NetDialParams{
		StreamID: st.ID(),
		Network:  "tcp",
		Address:  targetLn.Addr().String(),
	}, &dialRes)
	if err == nil {
		t.Fatal("expected net.dial on already-reset stream to fail with canceled error")
	}
	select {
	case <-accepted:
		t.Fatal("server dialed target TCP endpoint for an already-reset stream")
	case <-time.After(100 * time.Millisecond):
	}
	if srv.ActiveTunnels() != 0 {
		t.Fatalf("expected 0 active tunnels after rejected late net.dial, got %d", srv.ActiveTunnels())
	}
}

func TestParseAndVerifyEstablishedPeerOwnership(t *testing.T) {
	// Linux /proc/net/tcp established 4-tuple:
	// client 127.0.0.1:50000 (0xC350) -> server 127.0.0.1:3000 (0x0BB8)
	// reverse peer row: local=127.0.0.1:3000, rem=127.0.0.1:50000
	sampleLinuxV4 := `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 0100007F:C350 0100007F:0BB8 01 00000000:00000000 00:00000000 00000000  1000        0 111 1 0
   1: 0100007F:0BB8 0100007F:C350 01 00000000:00000000 00:00000000 00000000  1000        0 222 1 0
   2: 0100007F:0BB9 0100007F:C351 01 00000000:00000000 00:00000000 00000000  1001        0 333 1 0
`
	v4Entries := parseLinuxProcNetTCPEstablished(sampleLinuxV4, false)
	if len(v4Entries) != 3 {
		t.Fatalf("expected 3 established Linux v4 entries, got %d: %+v", len(v4Entries), v4Entries)
	}
	found, owned := verifyEstablishedPeerEntries(
		v4Entries,
		&net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 50000},
		&net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 3000},
		1000,
	)
	if !found || !owned {
		t.Fatalf("expected self-owned Linux v4 peer to pass, got found=%v owned=%v", found, owned)
	}
	found, owned = verifyEstablishedPeerEntries(
		v4Entries,
		&net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 50001},
		&net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 3001},
		1000,
	)
	if !found || owned {
		t.Fatalf("expected foreign-owned Linux v4 peer (UID 1001) to fail, got found=%v owned=%v", found, owned)
	}

	// Linux /proc/net/tcp6 dual-stack IPv4-mapped IPv6 peer (::ffff:127.0.0.1):
	// word0=00000000 word1=00000000 word2=FFFF0000 (little-endian -> 00 00 ff ff) word3=0100007F (127.0.0.1)
	sampleLinuxV6Mapped := `  sl  local_address                         remote_address                        st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 0000000000000000FFFF00000100007F:0BB8 0000000000000000FFFF00000100007F:C350 01 00000000:00000000 00:00000000 00000000  1000        0 444 1 0
`
	v6Mapped := parseLinuxProcNetTCPEstablished(sampleLinuxV6Mapped, true)
	found, owned = verifyEstablishedPeerEntries(
		v6Mapped,
		&net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 50000},
		&net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 3000},
		1000,
	)
	if !found || !owned {
		t.Fatalf("expected IPv4-mapped IPv6 peer in /proc/net/tcp6 to match IPv4 tuple, got found=%v owned=%v entries=%+v", found, owned, v6Mapped)
	}

	// macOS lsof established output (self, foreign, and missing UID).
	sampleDarwin := `p100
cselfsrv
u501
f5
tIPv4
n127.0.0.1:3000->127.0.0.1:50000
f6
tIPv6
n[::1]:3000->[::1]:50002
p200
cothersrv
u502
f5
tIPv4
n127.0.0.1:3001->127.0.0.1:50001
p300
cunknownsrv
f5
tIPv4
n127.0.0.1:3002->127.0.0.1:50003
`
	darwinEntries := parseDarwinLsofEstablished(sampleDarwin)
	if found, owned := verifyEstablishedPeerEntries(darwinEntries,
		&net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 50000},
		&net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 3000},
		501,
	); !found || !owned {
		t.Fatalf("expected self-owned darwin v4 peer to pass, got found=%v owned=%v", found, owned)
	}
	if found, owned := verifyEstablishedPeerEntries(darwinEntries,
		&net.TCPAddr{IP: net.ParseIP("::1"), Port: 50002},
		&net.TCPAddr{IP: net.ParseIP("::1"), Port: 3000},
		501,
	); !found || !owned {
		t.Fatalf("expected self-owned darwin v6 peer to pass, got found=%v owned=%v", found, owned)
	}
	if found, owned := verifyEstablishedPeerEntries(darwinEntries,
		&net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 50001},
		&net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 3001},
		501,
	); !found || owned {
		t.Fatalf("expected foreign darwin peer (UID 502) to fail, got found=%v owned=%v", found, owned)
	}
	if found, owned := verifyEstablishedPeerEntries(darwinEntries,
		&net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 50003},
		&net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 3002},
		501,
	); !found || owned {
		t.Fatalf("expected unknown-UID darwin peer to fail, got found=%v owned=%v", found, owned)
	}

	// Live OS verification on this host when supported.
	if supportsOSPortOwnerVerification() {
		ln, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Skipf("cannot bind loopback listener: %v", err)
		}
		defer ln.Close()
		accepted := make(chan net.Conn, 1)
		go func() {
			c, err := ln.Accept()
			if err == nil {
				accepted <- c
			}
		}()
		c, err := net.Dial("tcp4", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		srvConn := <-accepted
		defer srvConn.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := verifyOSEstablishedPeerOwnedBySelf(ctx, c.LocalAddr().(*net.TCPAddr), c.RemoteAddr().(*net.TCPAddr)); err != nil {
			t.Fatalf("live verifyOSEstablishedPeerOwnedBySelf failed for own loopback socket: %v", err)
		}
	}
}
