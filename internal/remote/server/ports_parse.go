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
