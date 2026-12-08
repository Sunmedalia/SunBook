package ui

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"

	"sunbook/internal/clipboard"
	"sunbook/internal/config"
	"sunbook/internal/workspace"
)

const (
	remotePortDetectInterval = 5 * time.Second
	maxAutoForwardedPorts    = 8
)

func (a *App) portManager() workspace.PortForwardManager {
	if !a.isRemote() {
		return nil
	}
	pm, _ := a.workspace().(workspace.PortForwardManager)
	return pm
}

func (a *App) activeForwardedPortCount() int {
	pm := a.portManager()
	if pm == nil {
		return 0
	}
	return pm.ActiveForwardCount()
}

func (a *App) forwardedPorts() []workspace.PortForwardStatus {
	pm := a.portManager()
	if pm == nil {
		return nil
	}
	return pm.ListForwards()
}

func isLoopbackHost(host string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	h = strings.TrimPrefix(strings.TrimSuffix(h, "]"), "[")
	return h == "" || h == "127.0.0.1" || h == "localhost" || h == "::1"
}

func formatRemoteTarget(spec workspace.PortForwardSpec) string {
	host := strings.TrimSpace(spec.RemoteHost)
	if host == "" || host == "127.0.0.1" {
		return fmt.Sprintf(":%d", spec.RemotePort)
	}
	return net.JoinHostPort(host, strconv.Itoa(spec.RemotePort))
}

func formatForwardedPortURL(st workspace.PortForwardStatus) string {
	if st.LocalAddr == "" {
		return ""
	}
	switch strings.ToLower(st.Spec.Protocol) {
	case "https":
		return "https://" + st.LocalAddr
	case "tcp":
		return st.LocalAddr
	default:
		return "http://" + st.LocalAddr
	}
}

func formatByteCount(b uint64) string {
	switch {
	case b >= 1<<30:
		return fmt.Sprintf("%.1fG", float64(b)/(1<<30))
	case b >= 1<<20:
		return fmt.Sprintf("%.1fM", float64(b)/(1<<20))
	case b >= 1<<10:
		return fmt.Sprintf("%.1fK", float64(b)/(1<<10))
	default:
		return fmt.Sprintf("%dB", b)
	}
}

// parsePortForwardInput parses ergonomic port forwarding inputs:
//   - "3000" -> auto local -> remote 127.0.0.1:3000
//   - "8080:3000" -> explicit 127.0.0.1:8080 -> remote 127.0.0.1:3000
//   - "10.0.0.5:5432" / "[::1]:8000" -> auto local -> remote host:port
//   - "15432:10.0.0.5:5432" / "8080:[::1]:8000" -> explicit local -> remote host:port
//   - "127.0.0.1:8080:127.0.0.1:3000" -> explicit local -> remote host:port
//   - "http://localhost:3000" / "https://10.0.0.5:8443" -> sets protocol hint
//
// Any explicit non-loopback local bind address (e.g. "0.0.0.0:8080:3000") is rejected.
func parsePortForwardInput(raw string) (workspace.PortForwardSpec, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return workspace.PortForwardSpec{}, fmt.Errorf("enter a port or [local:]host:port (for example 3000 or 8080:3000)")
	}
	proto := "http"
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "https://") {
		proto = "https"
		s = s[len("https://"):]
	} else if strings.HasPrefix(lower, "http://") {
		proto = "http"
		s = s[len("http://"):]
	} else if strings.HasPrefix(lower, "tcp://") {
		proto = "tcp"
		s = s[len("tcp://"):]
	}
	if slash := strings.IndexByte(s, '/'); slash >= 0 {
		s = s[:slash]
	}
	s = strings.TrimSpace(s)

	parsePort := func(str string) (int, error) {
		p, err := strconv.Atoi(strings.TrimSpace(str))
		if err != nil || p < 1 || p > 65535 {
			return 0, fmt.Errorf("invalid port %q (must be 1..65535)", str)
		}
		return p, nil
	}

	// Case 1: plain port number "3000".
	if !strings.Contains(s, ":") {
		rp, err := parsePort(s)
		if err != nil {
			return workspace.PortForwardSpec{}, err
		}
		return workspace.PortForwardSpec{
			RemoteHost: "127.0.0.1",
			RemotePort: rp,
			Protocol:   proto,
			Source:     workspace.PortSourceManual,
		}, nil
	}

	// Case 2: exact host:port without local prefix (e.g. "[::1]:8000", "10.0.0.5:5432", "8080:3000").
	if host, portStr, err := net.SplitHostPort(s); err == nil {
		rp, err := parsePort(portStr)
		if err != nil {
			return workspace.PortForwardSpec{}, err
		}
		// Numeric left side like "8080:3000" means localPort:remotePort on remote loopback.
		if lp, lerr := parsePort(host); lerr == nil {
			return workspace.PortForwardSpec{
				RemoteHost:    "127.0.0.1",
				RemotePort:    rp,
				LocalPort:     lp,
				ExplicitLocal: true,
				Protocol:      proto,
				Source:        workspace.PortSourceManual,
			}, nil
		}
		if host == "" {
			host = "127.0.0.1"
		}
		return workspace.PortForwardSpec{
			RemoteHost: host,
			RemotePort: rp,
			Protocol:   proto,
			Source:     workspace.PortSourceManual,
		}, nil
	}

	// Case 3: prefixed with local port or bindAddr:localPort, e.g.:
	//   "15432:10.0.0.5:5432", "8080:[::1]:8000", "0.0.0.0:8080:3000", "127.0.0.1:8080:10.0.0.5:5432"
	firstColon := strings.IndexByte(s, ':')
	if firstColon <= 0 {
		return workspace.PortForwardSpec{}, fmt.Errorf("invalid port forward expression %q", raw)
	}
	first := s[:firstColon]
	rest := s[firstColon+1:]

	// Subcase 3a: "<localPort>:<remoteHost>:<remotePort>" (supports "[::1]:8000" in rest).
	if lp, err := parsePort(first); err == nil {
		rHost, rPortStr, serr := net.SplitHostPort(rest)
		if serr != nil {
			return workspace.PortForwardSpec{}, fmt.Errorf("invalid remote host:port in %q", raw)
		}
		rp, perr := parsePort(rPortStr)
		if perr != nil {
			return workspace.PortForwardSpec{}, perr
		}
		if rHost == "" {
			rHost = "127.0.0.1"
		}
		return workspace.PortForwardSpec{
			RemoteHost:    rHost,
			RemotePort:    rp,
			LocalPort:     lp,
			ExplicitLocal: true,
			Protocol:      proto,
			Source:        workspace.PortSourceManual,
		}, nil
	}

	// Subcase 3b: "<localBindHost>:<localPort>:<remotePort>" or "<localBindHost>:<localPort>:<remoteHost>:<remotePort>".
	bindHost := first
	if strings.HasPrefix(s, "[") {
		endBracket := strings.Index(s, "]:")
		if endBracket < 0 {
			return workspace.PortForwardSpec{}, fmt.Errorf("invalid IPv6 address in %q", raw)
		}
		bindHost = s[1:endBracket]
		rest = s[endBracket+2:]
	}
	if !isLoopbackHost(bindHost) {
		return workspace.PortForwardSpec{}, fmt.Errorf("local bind address %q is not allowed: port forwarding is restricted to 127.0.0.1 for security", bindHost)
	}
	secondColon := strings.IndexByte(rest, ':')
	if secondColon <= 0 {
		return workspace.PortForwardSpec{}, fmt.Errorf("invalid port forward expression %q", raw)
	}
	lp, err := parsePort(rest[:secondColon])
	if err != nil {
		return workspace.PortForwardSpec{}, err
	}
	tail := rest[secondColon+1:]
	if !strings.Contains(tail, ":") {
		rp, err := parsePort(tail)
		if err != nil {
			return workspace.PortForwardSpec{}, err
		}
		return workspace.PortForwardSpec{
			RemoteHost:    "127.0.0.1",
			RemotePort:    rp,
			LocalPort:     lp,
			ExplicitLocal: true,
			Protocol:      proto,
			Source:        workspace.PortSourceManual,
		}, nil
	}
	rHost, rPortStr, serr := net.SplitHostPort(tail)
	if serr != nil {
		return workspace.PortForwardSpec{}, fmt.Errorf("invalid remote target in %q", raw)
	}
	rp, perr := parsePort(rPortStr)
	if perr != nil {
		return workspace.PortForwardSpec{}, perr
	}
	if rHost == "" {
		rHost = "127.0.0.1"
	}
	return workspace.PortForwardSpec{
		RemoteHost:    rHost,
		RemotePort:    rp,
		LocalPort:     lp,
		ExplicitLocal: true,
		Protocol:      proto,
		Source:        workspace.PortSourceManual,
	}, nil
}

func (a *App) promptForwardPort() {
	if a.portManager() == nil {
		a.notify("Port forwarding requires an active Remote-SSH connection")
		return
	}
	a.compactPrompt("Forward Remote Port", "", "3000 | 8080:3000 | 10.0.0.5:5432 (binds 127.0.0.1 only)", func(raw string) {
		spec, err := parsePortForwardInput(raw)
		if err != nil {
			a.showError(err)
			return
		}
		a.forwardPortWithSecurityCheck(spec)
	})
}

func (a *App) forwardPortWithSecurityCheck(spec workspace.PortForwardSpec) {
	if a.portManager() == nil {
		a.notify("Port forwarding requires an active Remote-SSH connection")
		return
	}
	if a.readOnly && spec.Source == workspace.PortSourceManual {
		localLabel := "127.0.0.1:<auto>"
		if spec.ExplicitLocal && spec.LocalPort > 0 {
			localLabel = fmt.Sprintf("127.0.0.1:%d", spec.LocalPort)
		}
		remoteLabel := net.JoinHostPort(spec.RemoteHost, strconv.Itoa(spec.RemotePort))
		a.setModal(&modal{
			Title:      "Forward Port in Read-Only Workspace?",
			AutoHeight: true,
			Body: []string{
				"Current remote workspace is Read-Only (untrusted).",
				fmt.Sprintf("Target: %s → remote %s", localLabel, remoteLabel),
				"Local listener binds strictly to 127.0.0.1.",
			},
			Items: []item{
				{
					Label:  "Confirm Forward Port",
					Detail: localLabel + " → " + remoteLabel,
					Action: func() { a.executeForwardPort(spec) },
				},
				{Label: "Cancel"},
			},
			Hint: "↑/↓ choose · Enter confirms · Esc cancels",
		})
		return
	}
	a.executeForwardPort(spec)
}

func (a *App) executeForwardPort(spec workspace.PortForwardSpec) {
	pm := a.portManager()
	if pm == nil {
		a.notify("Port forwarding requires an active Remote-SSH connection")
		return
	}
	st, err := pm.ForwardPort(spec)
	if err != nil {
		if errors.Is(err, workspace.ErrDuplicatePortForward) {
			a.notify(fmt.Sprintf("Already forwarded: %s → %s", st.LocalAddr, formatRemoteTarget(st.Spec)))
			return
		}
		if errors.Is(err, workspace.ErrLocalPortInUse) || errors.Is(err, workspace.ErrLocalPortPermission) {
			a.promptLocalPortConflict(spec, err)
			return
		}
		a.showError(err)
		return
	}
	a.syncDaemonState(false)
	targetDesc := formatRemoteTarget(st.Spec)
	if !isLoopbackHost(st.Spec.RemoteHost) {
		targetDesc = "remote intranet " + targetDesc
	}
	if st.FallbackPort {
		a.notify(fmt.Sprintf("Local port %d busy · forwarded %s → %s", spec.RemotePort, st.LocalAddr, targetDesc))
	} else {
		a.notify(fmt.Sprintf("Forwarded %s → %s", st.LocalAddr, targetDesc))
	}
}

func (a *App) promptLocalPortConflict(spec workspace.PortForwardSpec, bindErr error) {
	title := fmt.Sprintf("Local Port Conflict (127.0.0.1:%d)", spec.LocalPort)
	if errors.Is(bindErr, workspace.ErrLocalPortPermission) {
		title = fmt.Sprintf("Local Port Permission Denied (127.0.0.1:%d)", spec.LocalPort)
	}
	a.setModal(&modal{
		Title:      title,
		AutoHeight: true,
		Body: []string{
			bindErr.Error(),
			fmt.Sprintf("Remote target: %s", formatRemoteTarget(spec)),
		},
		Items: []item{
			{
				Label:  "Use Automatic Local Port",
				Detail: "Bind an available ephemeral 127.0.0.1 port automatically",
				Action: func() {
					autoSpec := spec
					autoSpec.LocalPort = 0
					autoSpec.ExplicitLocal = false
					a.executeForwardPort(autoSpec)
				},
			},
			{
				Label:  "Choose Another Local Port…",
				Detail: "Enter an unused port on 127.0.0.1",
				Action: func() {
					a.compactPrompt("Local Port on 127.0.0.1", "", "e.g. 8080", func(raw string) {
						lp, err := strconv.Atoi(strings.TrimSpace(raw))
						if err != nil || lp < 1 || lp > 65535 {
							a.showError(fmt.Errorf("invalid local port %q", raw))
							return
						}
						retrySpec := spec
						retrySpec.LocalPort = lp
						retrySpec.ExplicitLocal = true
						a.executeForwardPort(retrySpec)
					})
				},
			},
			{Label: "Cancel"},
		},
		Hint: "↑/↓ choose · Enter accepts · Esc cancels",
	})
}

func (a *App) showPortsManager() {
	pm := a.portManager()
	if pm == nil {
		a.notify("Port forwarding requires an active Remote-SSH connection")
		return
	}
	// Kick off a fresh async port probe whenever the Ports Manager opens.
	if pm.SupportsPortDetection() {
		a.refreshDetectedRemotePorts(false)
	}
	a.openPortsManagerModal()
}

func (a *App) openPortsManagerModal() {
	pm := a.portManager()
	if pm == nil {
		return
	}
	r := a.ensureRemote()
	forwards := pm.ListForwards()
	forwardedEndpoints := make(map[string]bool, len(forwards))
	for _, f := range forwards {
		forwardedEndpoints[remoteEndpointKey(f.Spec.RemoteHost, f.Spec.RemotePort)] = true
	}

	items := []item{
		{
			Label:  "+ Forward a Port…",
			Detail: "Bind 127.0.0.1:<local> → remote loopback or intranet host:port",
			Action: a.promptForwardPort,
		},
	}

	for _, f := range forwards {
		f := f
		icon := "●"
		if f.State == workspace.PortStatePaused {
			icon = "◐"
		} else if f.State == workspace.PortStateError {
			icon = "✕"
		}
		localPart := f.LocalAddr
		if localPart == "" {
			localPart = "unbound"
		}
		label := fmt.Sprintf("%s %s → %s", icon, localPart, formatRemoteTarget(f.Spec))
		if f.Spec.Label != "" {
			label += " · " + f.Spec.Label
		}
		var details []string
		details = append(details, string(f.State))
		if f.ActiveConns > 0 {
			details = append(details, fmt.Sprintf("%d active", f.ActiveConns))
		}
		if f.TotalConns > 0 {
			details = append(details, fmt.Sprintf("%d total", f.TotalConns))
		}
		if f.BytesIn+f.BytesOut > 0 {
			details = append(details, fmt.Sprintf("↓%s ↑%s", formatByteCount(f.BytesIn), formatByteCount(f.BytesOut)))
		}
		if a.isPortSavedForCurrentHost(f.Spec) {
			details = append(details, "saved")
		}
		if f.LastError != "" {
			details = append(details, f.LastError)
		}
		items = append(items, item{
			Label:  label,
			Detail: strings.Join(details, " · "),
			Search: label + " " + f.Spec.Label + " " + f.LocalAddr,
			Action: func() { a.showPortActionsModal(f) },
		})
	}

	if pm.SupportsPortDetection() {
		items = append(items, item{
			Label:  "↻ Refresh Detected Remote Ports",
			Detail: a.detectedPortsSummary(),
			Action: func() {
				a.refreshDetectedRemotePorts(false)
				a.notify("Refreshing remote listening ports…")
			},
		})
		for _, dp := range r.detectedPorts {
			dp := dp
			remoteHost := remoteDialHostForListeningPort(dp)
			if forwardedEndpoints[remoteEndpointKey(remoteHost, dp.Port)] {
				continue
			}
			proc := dp.Process
			if proc == "" {
				proc = "listening"
			}
			detail := fmt.Sprintf("%s · %s", proc, dp.BindAddress)
			if dp.PID > 0 {
				detail += fmt.Sprintf(" · pid %d", dp.PID)
			}
			detail += " · Enter to forward"
			items = append(items, item{
				Label:  fmt.Sprintf("○ Detected %s (%s)", formatDetectedPortLabel(dp), proc),
				Detail: detail,
				Search: fmt.Sprintf("%d %s %s %s", dp.Port, proc, dp.BindAddress, remoteHost),
				Action: func() {
					a.forwardPortWithSecurityCheck(workspace.PortForwardSpec{
						RemoteHost: remoteHost,
						RemotePort: dp.Port,
						Label:      dp.Process,
						Protocol:   "http",
						Source:     workspace.PortSourceManual,
					})
				},
			})
		}
	} else {
		items = append(items, item{
			Label:  "Remote Port Auto-Detection Unavailable",
			Detail: "Update remote sunbook-server for automatic port detection (manual forwarding still works)",
		})
	}

	if len(forwards) > 0 {
		items = append(items, item{
			Label:  "Stop All Forwarded Ports",
			Detail: fmt.Sprintf("Close all %d local listeners", len(forwards)),
			Action: a.stopAllForwardedPorts,
		})
	}
	items = append(items, item{
		Label:  "Auto-Detect Mode…",
		Detail: a.effectiveAutoForwardLabel(),
		Action: a.chooseRemoteAutoForwardMode,
	})

	subtitle := fmt.Sprintf("%s · %d forwarded · 127.0.0.1 only", a.workspace().Target().Authority(), len(forwards))
	if a.readOnly {
		subtitle += " · Read-Only (auto-forward disabled)"
	}
	a.setModal(&modal{
		Title:        "Remote-SSH: Forwarded Ports",
		Subtitle:     subtitle,
		InputEnabled: true,
		Filter:       true,
		AutoHeight:   true,
		Placeholder:  "Filter forwarded or detected ports…",
		Items:        items,
		Hint:         "↑/↓ choose · Enter manages/forwards · Esc closes",
	})
}

func (a *App) detectedPortsSummary() string {
	r := a.ensureRemote()
	if r.portDetectRunning {
		return "Probing remote host…"
	}
	if r.detectedErr != "" {
		return "Last error: " + r.detectedErr
	}
	if !r.detectedLoaded {
		return "Probe listening TCP ports on remote host"
	}
	return fmt.Sprintf("%d listening port(s) via %s", len(r.detectedPorts), r.detectedSource)
}

func (a *App) showPortActionsModal(st workspace.PortForwardStatus) {
	pm := a.portManager()
	if pm == nil {
		return
	}
	urlStr := formatForwardedPortURL(st)
	var items []item
	if urlStr != "" {
		items = append(items, item{
			Label:  "Copy Local URL / Address",
			Detail: urlStr,
			Action: func() {
				a.writeClipboard(urlStr, false)
				a.notify("Copied " + urlStr)
			},
		})
		if st.Spec.Protocol != "tcp" {
			detail := "Open " + urlStr + " in local browser"
			if !canOpenLocalBrowser() {
				detail = "Local browser unavailable · copies " + urlStr
			}
			items = append(items, item{
				Label:  "Open in Local Browser",
				Detail: detail,
				Action: func() { a.openForwardedPortInBrowser(st) },
			})
		}
	}
	if st.State == workspace.PortStateError {
		items = append(items, item{
			Label:  "Retry Bind",
			Detail: st.LastError,
			Action: func() {
				res, err := pm.RetryForward(st.Spec.ID)
				if err != nil {
					a.showError(err)
					return
				}
				a.syncDaemonState(false)
				a.notify("Resumed " + res.LocalAddr + " → " + formatRemoteTarget(res.Spec))
			},
		})
	}
	items = append(items,
		item{
			Label:  "Change Local Port…",
			Detail: "Currently " + st.LocalAddr + " (0 for auto)",
			Action: func() {
				def := ""
				if st.ActualLocalPort > 0 {
					def = strconv.Itoa(st.ActualLocalPort)
				}
				a.compactPrompt("New Local Port (127.0.0.1)", def, "Port 1..65535 or 0 for auto", func(raw string) {
					lp, err := strconv.Atoi(strings.TrimSpace(raw))
					if err != nil || lp < 0 || lp > 65535 {
						a.showError(fmt.Errorf("invalid local port %q", raw))
						return
					}
					res, err := pm.RelocateForwardLocalPort(st.Spec.ID, lp, lp > 0)
					if err != nil {
						a.showError(err)
						return
					}
					a.syncDaemonState(false)
					a.notify(fmt.Sprintf("Relocated %s → %s", res.LocalAddr, formatRemoteTarget(res.Spec)))
				})
			},
		},
		item{
			Label:  "Edit Label…",
			Detail: st.Spec.Label,
			Action: func() {
				a.compactPrompt("Port Label", st.Spec.Label, "e.g. Vite Dev, Jupyter, Postgres", func(raw string) {
					if err := pm.UpdateForwardLabel(st.Spec.ID, raw); err != nil {
						a.showError(err)
						return
					}
					a.notify("Updated port label")
				})
			},
		},
	)

	saved := a.isPortSavedForCurrentHost(st.Spec)
	hostKey := a.workspace().Target().HostKey()
	saveLabel := "Save Rule to Host Config"
	saveDetail := "Auto-restore when reconnecting to " + hostKey + " (trusted workspaces only)"
	if saved {
		saveLabel = "Remove Saved Rule from Host Config"
		saveDetail = "Stop auto-restoring this port for " + hostKey
	}
	items = append(items, item{
		Label:  saveLabel,
		Detail: saveDetail,
		Action: func() { a.toggleSavePortForCurrentHost(st) },
	})
	items = append(items, item{
		Label:  "Stop Forwarding",
		Detail: "Close local listener " + st.LocalAddr,
		Action: func() {
			_ = pm.StopForward(st.Spec.ID)
			a.syncDaemonState(false)
			a.notify("Stopped forwarding " + formatRemoteTarget(st.Spec))
		},
	})

	body := []string{
		fmt.Sprintf("Local:  %s (loopback only)", st.LocalAddr),
		fmt.Sprintf("Remote: %s (%s)", net.JoinHostPort(st.Spec.RemoteHost, strconv.Itoa(st.Spec.RemotePort)), st.State),
		fmt.Sprintf("Traffic: %d active / %d total conns · ↓%s ↑%s", st.ActiveConns, st.TotalConns, formatByteCount(st.BytesIn), formatByteCount(st.BytesOut)),
	}
	if st.LastError != "" {
		body = append(body, "Last error: "+st.LastError)
	}
	a.setModal(&modal{
		Title:      "Forwarded Port " + formatRemoteTarget(st.Spec),
		AutoHeight: true,
		Body:       body,
		Items:      items,
		Hint:       "↑/↓ choose · Enter runs · Esc closes",
	})
}

func (a *App) stopPortPrompt() {
	pm := a.portManager()
	if pm == nil {
		a.notify("Not connected to a remote SSH host")
		return
	}
	forwards := pm.ListForwards()
	if len(forwards) == 0 {
		a.notify("No active forwarded ports")
		return
	}
	items := make([]item, 0, len(forwards))
	for _, f := range forwards {
		f := f
		items = append(items, item{
			Label:  fmt.Sprintf("%s → %s", f.LocalAddr, formatRemoteTarget(f.Spec)),
			Detail: f.Spec.Label,
			Action: func() {
				_ = pm.StopForward(f.Spec.ID)
				a.syncDaemonState(false)
				a.notify("Stopped forwarding " + formatRemoteTarget(f.Spec))
			},
		})
	}
	a.setModal(&modal{
		Title:        "Stop Forwarded Port",
		InputEnabled: true,
		Filter:       true,
		AutoHeight:   true,
		Items:        items,
		Hint:         "Enter stops selected port · Esc closes",
	})
}

func (a *App) stopAllForwardedPorts() {
	pm := a.portManager()
	if pm == nil {
		a.notify("Not connected to a remote SSH host")
		return
	}
	if len(pm.ListForwards()) == 0 {
		a.notify("No active forwarded ports")
		return
	}
	pm.StopAllForwards()
	a.syncDaemonState(false)
	a.notify("Stopped all forwarded ports")
}

func canOpenLocalBrowser() bool {
	if clipboard.IsSSHSession() {
		return false
	}
	switch runtime.GOOS {
	case "darwin":
		_, err := exec.LookPath("open")
		return err == nil
	case "linux":
		if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
			return false
		}
		_, err := exec.LookPath("xdg-open")
		return err == nil
	default:
		return false
	}
}

func (a *App) openForwardedPortInBrowser(st workspace.PortForwardStatus) {
	urlStr := formatForwardedPortURL(st)
	if urlStr == "" {
		return
	}
	if !canOpenLocalBrowser() {
		a.writeClipboard(urlStr, false)
		a.notify("Copied " + urlStr + " (local browser unavailable)")
		return
	}
	var cmd *exec.Cmd
	if runtime.GOOS == "darwin" {
		cmd = exec.Command("open", urlStr)
	} else {
		cmd = exec.Command("xdg-open", urlStr)
	}
	if err := cmd.Start(); err != nil {
		a.writeClipboard(urlStr, false)
		a.notify("Copied " + urlStr + " (browser launch failed)")
		return
	}
	go func() { _ = cmd.Wait() }()
	a.notify("Opened " + urlStr + " in browser")
}

func (a *App) isPortSavedForCurrentHost(spec workspace.PortForwardSpec) bool {
	if !a.isRemote() {
		return false
	}
	host := a.workspace().Target().HostKey()
	hc, ok := a.cfg.SSH.Hosts[host]
	if !ok {
		return false
	}
	wantHost := spec.RemoteHost
	if wantHost == "" {
		wantHost = "127.0.0.1"
	}
	for _, fp := range hc.ForwardedPorts {
		h := fp.RemoteHost
		if h == "" {
			h = "127.0.0.1"
		}
		if strings.EqualFold(h, wantHost) && fp.RemotePort == spec.RemotePort {
			return true
		}
	}
	return false
}

func (a *App) toggleSavePortForCurrentHost(st workspace.PortForwardStatus) {
	if !a.isRemote() {
		return
	}
	host := a.workspace().Target().HostKey()
	if host == "" {
		return
	}
	if a.cfg.SSH.Hosts == nil {
		a.cfg.SSH.Hosts = map[string]config.SSHHostConfig{}
	}
	hc := a.cfg.SSH.Hosts[host]
	wantHost := st.Spec.RemoteHost
	if wantHost == "" {
		wantHost = "127.0.0.1"
	}

	filtered := make([]config.SSHForwardedPortConfig, 0, len(hc.ForwardedPorts))
	removed := false
	for _, fp := range hc.ForwardedPorts {
		h := fp.RemoteHost
		if h == "" {
			h = "127.0.0.1"
		}
		if strings.EqualFold(h, wantHost) && fp.RemotePort == st.Spec.RemotePort {
			removed = true
			continue
		}
		filtered = append(filtered, fp)
	}
	var msg string
	if removed {
		hc.ForwardedPorts = filtered
		msg = fmt.Sprintf("Removed saved port %s for %s", formatRemoteTarget(st.Spec), host)
	} else {
		localPort := st.Spec.LocalPort
		if st.Spec.ExplicitLocal && st.ActualLocalPort > 0 {
			localPort = st.ActualLocalPort
		}
		hc.ForwardedPorts = append(filtered, config.SSHForwardedPortConfig{
			LocalPort:  localPort,
			RemoteHost: wantHost,
			RemotePort: st.Spec.RemotePort,
			Label:      st.Spec.Label,
			Protocol:   st.Spec.Protocol,
		})
		msg = fmt.Sprintf("Saved port %s for %s", formatRemoteTarget(st.Spec), host)
	}
	a.cfg.SSH.Hosts[host] = hc
	a.saveSSHConfigNotice(msg)
}

func (a *App) restoreHostSavedPorts() {
	if a.readOnly {
		return
	}
	pm := a.portManager()
	if pm == nil {
		return
	}
	host := a.workspace().Target().HostKey()
	hc, ok := a.cfg.SSH.Hosts[host]
	if !ok || len(hc.ForwardedPorts) == 0 {
		return
	}
	restored := 0
	for _, fp := range hc.ForwardedPorts {
		_, err := pm.ForwardPort(workspace.PortForwardSpec{
			RemoteHost:    fp.RemoteHost,
			RemotePort:    fp.RemotePort,
			LocalPort:     fp.LocalPort,
			ExplicitLocal: fp.LocalPort > 0,
			Label:         fp.Label,
			Protocol:      fp.Protocol,
			Source:        workspace.PortSourceConfig,
		})
		if err == nil {
			restored++
		}
	}
	if restored > 0 {
		a.syncDaemonState(false)
	}
}

func (a *App) effectiveAutoForwardLabel() string {
	mode := a.cfg.EffectiveSSHAutoForwardPorts()
	if a.readOnly {
		return mode + " (paused in Read-Only)"
	}
	return mode
}

func (a *App) toggleRemoteWatcher() {
	next := !a.cfg.EffectiveSSHRemoteWatcher()
	a.cfg.SSH.RemoteWatcher = &next
	if a.isRemote() {
		if next {
			a.initWorkspaceWatcher()
		} else {
			a.closeWorkspaceWatcher()
			a.tightenFallbackPollDeadline()
		}
	}
	state := "off"
	if next {
		state = "on"
	}
	a.saveSSHConfigNotice("Remote-SSH file watcher: " + state)
}

func (a *App) chooseRemoteAutoForwardMode() {
	modes := []struct{ id, label, detail string }{
		{"notify", "Notify (Recommended)", "Detect remote listening ports in trusted workspaces and notify without binding"},
		{"auto", "Auto-Forward", "Automatically forward newly detected user-owned remote ports (trusted workspaces only)"},
		{"off", "Off (Manual Only)", "Only detect remote ports when manually refreshing Ports Manager"},
	}
	cur := a.cfg.EffectiveSSHAutoForwardPorts()
	items := make([]item, 0, len(modes))
	for _, m := range modes {
		m := m
		lbl := m.label
		if cur == m.id {
			lbl += " · current"
		}
		items = append(items, item{
			Label:  lbl,
			Detail: m.detail,
			Action: func() {
				a.cfg.SSH.AutoForwardPorts = m.id
				a.saveSSHConfigNotice("Remote-SSH port auto-detection: " + m.id)
				if m.id != "off" && a.isRemote() && !a.readOnly {
					a.scheduleNextPortDetect(time.Now().Add(200 * time.Millisecond))
				}
			},
		})
	}
	a.setModal(&modal{
		Title:      "Remote-SSH Port Auto-Detection",
		Compact:    true,
		AutoHeight: true,
		Items:      items,
		Hint:       "↑/↓ choose · Enter saves · Esc closes",
	})
}

func (a *App) scheduleNextPortDetect(at time.Time) {
	a.ensureRemote().nextPortDetect = at
}

func (a *App) shouldSchedulePortDetect() bool {
	if !a.isRemote() || a.isDetached() {
		return false
	}
	ws := a.workspace()
	if ws.ConnState() != workspace.StateConnected {
		return false
	}
	pm := a.portManager()
	if pm == nil || !pm.SupportsPortDetection() {
		return false
	}
	if a.sidebar && a.sidebarView == "Remote" {
		return true
	}
	return !a.readOnly && a.cfg.EffectiveSSHAutoForwardPorts() != "off"
}

func (a *App) nextRemotePortDetectWake() time.Time {
	if !a.shouldSchedulePortDetect() {
		return zeroTime
	}
	return a.ensureRemote().nextPortDetect
}

func (a *App) runScheduledPortDetect(now time.Time) {
	if !a.shouldSchedulePortDetect() {
		return
	}
	r := a.ensureRemote()
	if r.nextPortDetect.IsZero() {
		r.nextPortDetect = now.Add(remotePortDetectInterval)
		return
	}
	if now.Before(r.nextPortDetect) {
		return
	}
	r.nextPortDetect = now.Add(remotePortDetectInterval)
	a.refreshDetectedRemotePorts(!a.readOnly && a.cfg.EffectiveSSHAutoForwardPorts() != "off")
}

func (a *App) refreshDetectedRemotePorts(triggerAuto bool) {
	pm := a.portManager()
	if pm == nil || !pm.SupportsPortDetection() {
		return
	}
	ws := a.workspace()
	if ws.ConnState() != workspace.StateConnected {
		return
	}
	r := a.ensureRemote()
	if r.portDetectRunning {
		return
	}
	r.portDetectRunning = true
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, 4*time.Second)
		snap, err := pm.ListRemoteListeningPorts(ctx, false)
		cancel()
		a.postQuiet(func() {
			r := a.ensureRemote()
			r.portDetectRunning = false
			if a.ws != ws {
				return
			}
			if err != nil {
				if !errors.Is(err, workspace.ErrUnsupported) {
					r.detectedErr = err.Error()
				}
				return
			}
			r.detectedErr = ""
			r.detectedSource = snap.Source
			r.detectedLoaded = true
			r.detectedPorts = snap.Ports
			if r.seenDetectedPorts == nil {
				r.seenDetectedPorts = map[string]bool{}
			}

			// Seed initial snapshot silently on first probe to avoid toast flood for
			// services that were already running before connecting.
			if !r.initialDetectSeeded {
				r.initialDetectSeeded = true
				for _, p := range snap.Ports {
					if !p.OwnedBySelf {
						continue
					}
					r.seenDetectedPorts[remoteEndpointKey(remoteDialHostForListeningPort(p), p.Port)] = true
				}
				a.reconcileAutoForwardOwnership(pm, snap.Ports)
				if a.sidebar && a.sidebarView == "Remote" {
					a.invalidate()
				}
				if a.modal != nil && a.modal.Title == "Remote-SSH: Forwarded Ports" {
					a.openPortsManagerModal()
				}
				return
			}

			a.reconcileAutoForwardOwnership(pm, snap.Ports)
			if triggerAuto && !a.readOnly {
				a.handleNewlyDetectedPorts(pm, snap.Ports)
			}
			if a.sidebar && a.sidebarView == "Remote" {
				a.invalidate()
			}
			if a.modal != nil && a.modal.Title == "Remote-SSH: Forwarded Ports" {
				a.openPortsManagerModal()
			}
		})
	}()
}

// remoteDialHostForListeningPort resolves the actual remote dial target host
// for a detected listening socket: concrete bind addresses (including specific
// NICs such as 10.0.0.5 or fd00::5) are preserved verbatim, while wildcard
// addresses map to the matching address family's loopback (0.0.0.0 -> 127.0.0.1,
// :: -> ::1).
func remoteDialHostForListeningPort(p workspace.RemoteListeningPort) string {
	addr := strings.TrimSpace(p.BindAddress)
	addr = strings.TrimPrefix(addr, "[")
	addr = strings.TrimSuffix(addr, "]")
	isIPv6Proto := strings.EqualFold(strings.TrimSpace(p.Protocol), "tcp6")
	switch addr {
	case "":
		if isIPv6Proto {
			return "::1"
		}
		return "127.0.0.1"
	case "*":
		if isIPv6Proto {
			return "::1"
		}
		return "127.0.0.1"
	case "0.0.0.0":
		return "127.0.0.1"
	case "::":
		return "::1"
	default:
		return addr
	}
}

func remoteEndpointKey(host string, port int) string {
	h := strings.TrimSpace(host)
	h = strings.TrimPrefix(h, "[")
	h = strings.TrimSuffix(h, "]")
	if h == "" {
		h = "127.0.0.1"
	}
	return strings.ToLower(h) + ":" + strconv.Itoa(port)
}

func formatDetectedPortLabel(p workspace.RemoteListeningPort) string {
	host := remoteDialHostForListeningPort(p)
	if host == "127.0.0.1" {
		return fmt.Sprintf(":%d", p.Port)
	}
	return net.JoinHostPort(host, strconv.Itoa(p.Port))
}

// reconcileAutoForwardOwnership stops any active auto-forwarded rule whose
// remote endpoint is now owned by another account or an unknown owner.
func (a *App) reconcileAutoForwardOwnership(pm workspace.PortForwardManager, ports []workspace.RemoteListeningPort) {
	if pm == nil {
		return
	}
	r := a.ensureRemote()
	var revoked []string
	for _, f := range pm.ListForwards() {
		if f.Spec.Source != workspace.PortSourceAuto {
			continue
		}
		matched, owned := workspace.EndpointOwnershipStatus(ports, f.Spec.RemoteHost, f.Spec.RemotePort)
		if matched && !owned {
			_ = pm.StopForward(f.Spec.ID)
			key := remoteEndpointKey(f.Spec.RemoteHost, f.Spec.RemotePort)
			delete(r.seenDetectedPorts, key)
			revoked = append(revoked, formatRemoteTarget(f.Spec))
		}
	}
	if len(revoked) > 0 {
		a.syncDaemonState(false)
		a.notify("Stopped auto-forwarded port(s) after owner change: " + strings.Join(revoked, ", "))
	}
}

func (a *App) handleNewlyDetectedPorts(pm workspace.PortForwardManager, ports []workspace.RemoteListeningPort) {
	a.reconcileAutoForwardOwnership(pm, ports)
	r := a.ensureRemote()
	mode := a.cfg.EffectiveSSHAutoForwardPorts()
	if mode == "off" || a.readOnly {
		return
	}
	if r.seenDetectedPorts == nil {
		r.seenDetectedPorts = map[string]bool{}
	}
	forwards := pm.ListForwards()
	already := make(map[string]bool, len(forwards))
	autoCount := 0
	for _, f := range forwards {
		already[remoteEndpointKey(f.Spec.RemoteHost, f.Spec.RemotePort)] = true
		if f.Spec.Source == workspace.PortSourceAuto {
			autoCount++
		}
	}

	canAutoForward := mode == "auto" && pm.SupportsAutoForwardOwnerVerification()
	var newlyNotified []string
	var autoForwarded []string
	for _, p := range ports {
		if !p.OwnedBySelf {
			continue
		}
		remoteHost := remoteDialHostForListeningPort(p)
		if matched, owned := workspace.EndpointOwnershipStatus(ports, remoteHost, p.Port); !matched || !owned {
			continue
		}
		key := remoteEndpointKey(remoteHost, p.Port)
		if r.seenDetectedPorts[key] {
			continue
		}
		r.seenDetectedPorts[key] = true
		if already[key] {
			continue
		}
		notifyFallback := false
		if canAutoForward && autoCount < maxAutoForwardedPorts {
			st, err := pm.ForwardPort(workspace.PortForwardSpec{
				RemoteHost: remoteHost,
				RemotePort: p.Port,
				Label:      p.Process,
				Protocol:   "http",
				Source:     workspace.PortSourceAuto,
			})
			if err == nil {
				autoCount++
				already[key] = true
				autoForwarded = append(autoForwarded, fmt.Sprintf("%s→%s", st.LocalAddr, formatRemoteTarget(st.Spec)))
				continue
			}
			if errors.Is(err, workspace.ErrPortOwnerCheckUnsupported) {
				notifyFallback = true
			} else {
				continue
			}
		}
		if mode == "notify" || notifyFallback || (mode == "auto" && !canAutoForward) {
			desc := formatDetectedPortLabel(p)
			if p.Process != "" {
				desc += " (" + p.Process + ")"
			}
			newlyNotified = append(newlyNotified, desc)
		}
	}
	if len(autoForwarded) > 0 {
		a.syncDaemonState(false)
		a.notify("Auto-forwarded remote port(s): " + strings.Join(autoForwarded, ", "))
	} else if len(newlyNotified) > 0 {
		a.notify("Detected remote port " + strings.Join(newlyNotified, ", ") + " · run Remote-SSH: Manage Forwarded Ports")
	}
}
