package server

import (
	"encoding/binary"
	"encoding/hex"
	"net"
	"strconv"
	"strings"

	"sunbook/internal/workspace"
)

type linuxProcTCPEntry struct {
	BindAddress string
	Port        int
	Protocol    string
	UID         int
	UIDKnown    bool
	Inode       string
}

// parseLinuxProcNetTCP parses /proc/net/tcp or /proc/net/tcp6 and extracts
// TCP_LISTEN (state 0A) entries. Addresses in /proc/net/tcp{,6} are encoded in
// host byte order per 32-bit word.
func parseLinuxProcNetTCP(raw string, isIPv6 bool) []linuxProcTCPEntry {
	var out []linuxProcTCPEntry
	lines := strings.Split(raw, "\n")
	for i, line := range lines {
		if i == 0 {
			continue // skip header
		}
		fields := strings.Fields(line)
		if len(fields) < 10 {
			continue
		}
		// Column 3 is socket state; "0A" == TCP_LISTEN.
		if !strings.EqualFold(fields[3], "0A") {
			continue
		}
		hexIP, hexPort, ok := strings.Cut(fields[1], ":")
		if !ok {
			continue
		}
		port64, err := strconv.ParseUint(hexPort, 16, 16)
		if err != nil || port64 == 0 {
			continue
		}
		ipStr, ok := decodeLinuxProcHexIP(hexIP, isIPv6)
		if !ok {
			continue
		}
		uid, uidErr := strconv.Atoi(fields[7])
		uidKnown := uidErr == nil && uid >= 0
		inode := fields[9]
		proto := "tcp"
		if isIPv6 {
			proto = "tcp6"
		}
		out = append(out, linuxProcTCPEntry{
			BindAddress: ipStr,
			Port:        int(port64),
			Protocol:    proto,
			UID:         uid,
			UIDKnown:    uidKnown,
			Inode:       inode,
		})
	}
	return out
}

func decodeLinuxProcHexIP(hexIP string, isIPv6 bool) (string, bool) {
	if !isIPv6 {
		if len(hexIP) != 8 {
			return "", false
		}
		v, err := strconv.ParseUint(hexIP, 16, 32)
		if err != nil {
			return "", false
		}
		var b [4]byte
		binary.NativeEndian.PutUint32(b[:], uint32(v))
		return net.IP(b[:]).String(), true
	}
	if len(hexIP) != 32 {
		return "", false
	}
	raw, err := hex.DecodeString(hexIP)
	if err != nil || len(raw) != 16 {
		return "", false
	}
	var ip [16]byte
	for w := range 4 {
		// Each 8-hex-char group in /proc/net/tcp6 represents a 32-bit word printed in hex;
		// decode as uint32 and store with NativeEndian to recover network-order bytes.
		word, err := strconv.ParseUint(hexIP[w*8:(w+1)*8], 16, 32)
		if err != nil {
			return "", false
		}
		binary.NativeEndian.PutUint32(ip[w*4:(w+1)*4], uint32(word))
	}
	return net.IP(ip[:]).String(), true
}

// parseDarwinLsofPorts parses `lsof -nP -iTCP -sTCP:LISTEN -F pcutn` output into
// RemoteListeningPort entries. Ownership is only marked OwnedBySelf when the
// record carries a parsed UID matching selfUID (when selfUID >= 0).
func parseDarwinLsofPorts(raw string, selfUID int) []workspace.RemoteListeningPort {
	var out []workspace.RemoteListeningPort
	var curPID int
	var curCmd string
	var curUID int
	var curUIDKnown bool
	var curType string
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimRight(line, "\r")
		if len(line) < 2 {
			continue
		}
		prefix := line[0]
		val := line[1:]
		switch prefix {
		case 'p':
			curPID, _ = strconv.Atoi(strings.TrimSpace(val))
			curCmd = ""
			curUID = 0
			curUIDKnown = false
			curType = ""
		case 'c':
			curCmd = strings.TrimSpace(val)
		case 'u':
			if uid, err := strconv.Atoi(strings.TrimSpace(val)); err == nil && uid >= 0 {
				curUID = uid
				curUIDKnown = true
			} else {
				curUID = 0
				curUIDKnown = false
			}
		case 'f':
			curType = ""
		case 't':
			curType = strings.TrimSpace(val)
		case 'n':
			addr, port, proto, ok := parseLsofListenName(val, curType)
			if !ok {
				continue
			}
			var uidPtr *int
			owned := false
			if curUIDKnown {
				u := curUID
				uidPtr = &u
				owned = selfUID >= 0 && curUID == selfUID
			}
			out = append(out, workspace.RemoteListeningPort{
				Port:        port,
				BindAddress: addr,
				Protocol:    proto,
				PID:         curPID,
				UID:         uidPtr,
				Process:     curCmd,
				OwnedBySelf: owned,
			})
		}
	}
	return out
}

func parseLsofListenName(name, sockType string) (bindAddr string, port int, proto string, ok bool) {
	s := strings.TrimSpace(name)
	// Strip optional trailing " (LISTEN)" if present.
	if idx := strings.IndexByte(s, ' '); idx >= 0 {
		s = s[:idx]
	}
	if s == "" {
		return "", 0, "", false
	}
	isIPv6Type := strings.EqualFold(strings.TrimSpace(sockType), "IPv6")
	// lsof emits "*:3000" for both IPv4 and IPv6 wildcard listeners, distinguished
	// by the preceding `tIPv4` / `tIPv6` field, as well as "127.0.0.1:5173",
	// "[::1]:8000", "[::]:8080", and specific NIC addresses.
	if strings.HasPrefix(s, "*:") {
		p, err := strconv.Atoi(strings.TrimPrefix(s, "*:"))
		if err != nil || p < 1 || p > 65535 {
			return "", 0, "", false
		}
		if isIPv6Type {
			return "::", p, "tcp6", true
		}
		return "0.0.0.0", p, "tcp", true
	}
	host, portStr, err := net.SplitHostPort(s)
	if err != nil {
		return "", 0, "", false
	}
	p, err := strconv.Atoi(portStr)
	if err != nil || p < 1 || p > 65535 {
		return "", 0, "", false
	}
	if host == "*" || host == "" {
		if isIPv6Type {
			return "::", p, "tcp6", true
		}
		return "0.0.0.0", p, "tcp", true
	}
	proto = "tcp"
	if strings.Contains(host, ":") || isIPv6Type {
		proto = "tcp6"
	}
	return host, p, proto, true
}

type establishedTCPEntry struct {
	LocalIP    net.IP
	LocalPort  int
	RemoteIP   net.IP
	RemotePort int
	UID        int
	UIDKnown   bool
}

func parseLinuxProcHexEndpoint(raw string, isIPv6 bool) (net.IP, int, bool) {
	hexIP, hexPort, ok := strings.Cut(raw, ":")
	if !ok {
		return nil, 0, false
	}
	port64, err := strconv.ParseUint(hexPort, 16, 16)
	if err != nil || port64 == 0 {
		return nil, 0, false
	}
	ipStr, ok := decodeLinuxProcHexIP(hexIP, isIPv6)
	if !ok {
		return nil, 0, false
	}
	ip := net.ParseIP(ipStr)
	if ip == nil {
		return nil, 0, false
	}
	return ip, int(port64), true
}

// isTransferableLinuxTCPState reports whether a Linux /proc/net/tcp{,6} hex
// socket state represents a post-handshake connection that can still transfer
// data (ESTABLISHED, FIN_WAIT1, FIN_WAIT2, CLOSE_WAIT), excluding pre-handshake
// and closed/TIME_WAIT states (where Linux clears socket ownership to uid 0).
func isTransferableLinuxTCPState(hexState string) bool {
	switch strings.ToUpper(strings.TrimSpace(hexState)) {
	case "01", // TCP_ESTABLISHED
		"04", // TCP_FIN_WAIT1
		"05", // TCP_FIN_WAIT2
		"08": // TCP_CLOSE_WAIT
		return true
	default:
		return false
	}
}

func isTransferableDarwinTCPState(state string) bool {
	switch strings.ToUpper(strings.TrimSpace(state)) {
	case "ESTABLISHED", "FIN_WAIT_1", "FIN_WAIT1", "FIN_WAIT_2", "FIN_WAIT2", "CLOSE_WAIT":
		return true
	default:
		return false
	}
}

// parseLinuxProcNetTCPEstablished parses /proc/net/tcp or /proc/net/tcp6 and
// extracts post-handshake transferable (ESTABLISHED, FIN_WAIT1, FIN_WAIT2,
// CLOSE_WAIT) 4-tuple rows with kernel socket UIDs.
func parseLinuxProcNetTCPEstablished(raw string, isIPv6 bool) []establishedTCPEntry {
	var out []establishedTCPEntry
	for i, line := range strings.Split(raw, "\n") {
		if i == 0 {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 10 {
			continue
		}
		// Column 3 is socket state.
		if !isTransferableLinuxTCPState(fields[3]) {
			continue
		}
		localIP, localPort, ok := parseLinuxProcHexEndpoint(fields[1], isIPv6)
		if !ok {
			continue
		}
		remoteIP, remotePort, ok := parseLinuxProcHexEndpoint(fields[2], isIPv6)
		if !ok {
			continue
		}
		uid, uidErr := strconv.Atoi(fields[7])
		out = append(out, establishedTCPEntry{
			LocalIP:    localIP,
			LocalPort:  localPort,
			RemoteIP:   remoteIP,
			RemotePort: remotePort,
			UID:        uid,
			UIDKnown:   uidErr == nil && uid >= 0,
		})
	}
	return out
}

func parseHostPortIP(raw string) (net.IP, int, bool) {
	host, portStr, err := net.SplitHostPort(strings.TrimSpace(raw))
	if err != nil {
		return nil, 0, false
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return nil, 0, false
	}
	// Strip optional IPv6 zone identifier (e.g. fe80::1%en0).
	if idx := strings.IndexByte(host, '%'); idx >= 0 {
		host = host[:idx]
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return nil, 0, false
	}
	return ip, port, true
}

// parseDarwinLsofEstablished parses `lsof -nP -iTCP:<port> -F pcutnT` output
// into 4-tuple post-handshake transferable socket records (ESTABLISHED,
// FIN_WAIT_1, FIN_WAIT_2, CLOSE_WAIT) with numeric UIDs.
func parseDarwinLsofEstablished(raw string) []establishedTCPEntry {
	var out []establishedTCPEntry
	var curUID int
	var curUIDKnown bool
	var curName string
	var curState string

	flushFD := func() {
		name := curName
		state := curState
		curName = ""
		curState = ""
		if name == "" {
			return
		}
		if !isTransferableDarwinTCPState(state) {
			return
		}
		s := strings.TrimSpace(name)
		if idx := strings.IndexByte(s, ' '); idx >= 0 {
			s = s[:idx]
		}
		lhs, rhs, ok := strings.Cut(s, "->")
		if !ok {
			return
		}
		localIP, localPort, ok := parseHostPortIP(lhs)
		if !ok {
			return
		}
		remoteIP, remotePort, ok := parseHostPortIP(rhs)
		if !ok {
			return
		}
		out = append(out, establishedTCPEntry{
			LocalIP:    localIP,
			LocalPort:  localPort,
			RemoteIP:   remoteIP,
			RemotePort: remotePort,
			UID:        curUID,
			UIDKnown:   curUIDKnown,
		})
	}

	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimRight(line, "\r")
		if len(line) < 2 {
			continue
		}
		prefix := line[0]
		val := line[1:]
		switch prefix {
		case 'p':
			flushFD()
			curUID = 0
			curUIDKnown = false
		case 'u':
			if uid, err := strconv.Atoi(strings.TrimSpace(val)); err == nil && uid >= 0 {
				curUID = uid
				curUIDKnown = true
			} else {
				curUID = 0
				curUIDKnown = false
			}
		case 'f':
			flushFD()
		case 'n':
			if curName != "" {
				flushFD()
			}
			curName = val
		case 'T':
			if st, ok := strings.CutPrefix(val, "ST="); ok {
				curState = strings.TrimSpace(st)
			}
		}
	}
	flushFD()
	return out
}

// verifyEstablishedPeerEntries locates the reverse peer 4-tuple corresponding to
// an outbound TCP connection (localAddr -> remoteAddr) and reports whether a
// peer socket was found and whether every matching peer socket belongs to selfUID.
func verifyEstablishedPeerEntries(entries []establishedTCPEntry, localAddr, remoteAddr *net.TCPAddr, selfUID int) (found bool, ownedBySelf bool) {
	if localAddr == nil || remoteAddr == nil || localAddr.IP == nil || remoteAddr.IP == nil || selfUID < 0 {
		return false, false
	}
	owned := true
	for _, e := range entries {
		if e.LocalPort != remoteAddr.Port || e.RemotePort != localAddr.Port {
			continue
		}
		if !e.LocalIP.Equal(remoteAddr.IP) || !e.RemoteIP.Equal(localAddr.IP) {
			continue
		}
		found = true
		if !e.UIDKnown || e.UID != selfUID {
			owned = false
		}
	}
	if !found {
		return false, false
	}
	return true, owned
}
