//go:build linux

package server

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"sunbook/internal/remote/protocol"
	"sunbook/internal/workspace"
)

const (
	maxLinuxProcScanPIDs   = 2048
	linuxProcScanBudget    = 200 * time.Millisecond
)

func detectListeningPorts(ctx context.Context, _ bool) protocol.NetListPortsResult {
	var rawEntries []linuxProcTCPEntry
	if data, err := os.ReadFile("/proc/net/tcp"); err == nil {
		rawEntries = append(rawEntries, parseLinuxProcNetTCP(string(data), false)...)
	}
	if data, err := os.ReadFile("/proc/net/tcp6"); err == nil {
		rawEntries = append(rawEntries, parseLinuxProcNetTCP(string(data), true)...)
	}
	if len(rawEntries) == 0 {
		return protocol.NetListPortsResult{Source: "procfs", Limited: os.Geteuid() != 0}
	}

	wantedInodes := make(map[string]struct{}, len(rawEntries))
	for _, e := range rawEntries {
		if e.Inode != "" && e.Inode != "0" {
			wantedInodes[e.Inode] = struct{}{}
		}
	}
	inodeOwner := mapLinuxSocketInodes(ctx, wantedInodes)

	selfUID := os.Getuid()
	ports := make([]workspace.RemoteListeningPort, 0, len(rawEntries))
	for _, e := range rawEntries {
		info := inodeOwner[e.Inode]
		var uidPtr *int
		owned := false
		if e.UIDKnown {
			u := e.UID
			uidPtr = &u
			owned = e.UID == selfUID
		}
		ports = append(ports, workspace.RemoteListeningPort{
			Port:        e.Port,
			BindAddress: e.BindAddress,
			Protocol:    e.Protocol,
			PID:         info.pid,
			UID:         uidPtr,
			Process:     info.comm,
			OwnedBySelf: owned,
		})
	}
	return protocol.NetListPortsResult{
		Ports:   ports,
		Source:  "procfs",
		Limited: os.Geteuid() != 0,
	}
}

type procSocketOwner struct {
	pid  int
	comm string
}

func mapLinuxSocketInodes(ctx context.Context, wanted map[string]struct{}) map[string]procSocketOwner {
	res := make(map[string]procSocketOwner, len(wanted))
	if len(wanted) == 0 {
		return res
	}
	procEntries, err := os.ReadDir("/proc")
	if err != nil {
		return res
	}
	deadline := time.Now().Add(linuxProcScanBudget)
	scanned := 0
	for _, ent := range procEntries {
		if len(res) >= len(wanted) || scanned >= maxLinuxProcScanPIDs || time.Now().After(deadline) || ctx.Err() != nil {
			break
		}
		if !ent.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(ent.Name())
		if err != nil || pid <= 0 {
			continue
		}
		scanned++
		fdDir := filepath.Join("/proc", ent.Name(), "fd")
		fds, err := os.ReadDir(fdDir)
		if err != nil {
			continue
		}
		var comm string
		commLoaded := false
		for _, fd := range fds {
			target, err := os.Readlink(filepath.Join(fdDir, fd.Name()))
			if err != nil {
				continue
			}
			inode, ok := strings.CutPrefix(target, "socket:[")
			if !ok || !strings.HasSuffix(inode, "]") {
				continue
			}
			inode = strings.TrimSuffix(inode, "]")
			if _, need := wanted[inode]; !need {
				continue
			}
			if _, already := res[inode]; already {
				continue
			}
			if !commLoaded {
				if rawComm, err := os.ReadFile(filepath.Join("/proc", ent.Name(), "comm")); err == nil {
					comm = strings.TrimSpace(string(rawComm))
				}
				commLoaded = true
			}
			res[inode] = procSocketOwner{pid: pid, comm: comm}
		}
	}
	return res
}

func supportsOSPortOwnerVerification() bool {
	if _, err := os.Stat("/proc/net/tcp"); err == nil {
		return true
	}
	_, err := os.Stat("/proc/net/tcp6")
	return err == nil
}

func verifyOSEstablishedPeerOwnedBySelf(_ context.Context, localAddr, remoteAddr *net.TCPAddr) error {
	if localAddr == nil || remoteAddr == nil {
		return fmt.Errorf("missing TCP endpoint addresses for peer ownership check: %w", os.ErrPermission)
	}
	var entries []establishedTCPEntry
	if data, err := os.ReadFile("/proc/net/tcp"); err == nil {
		entries = append(entries, parseLinuxProcNetTCPEstablished(string(data), false)...)
	}
	if data, err := os.ReadFile("/proc/net/tcp6"); err == nil {
		entries = append(entries, parseLinuxProcNetTCPEstablished(string(data), true)...)
	}
	found, owned := verifyEstablishedPeerEntries(entries, localAddr, remoteAddr, os.Getuid())
	if !found || !owned {
		return fmt.Errorf("established remote peer %s is not owned by current user: %w", remoteAddr.String(), os.ErrPermission)
	}
	return nil
}
