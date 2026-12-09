package ui

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/remote/sshcfg"
	"sunbook/internal/text"
	"sunbook/internal/workspace"
)

type remoteRow struct {
	Kind      string // "heading", "active", "port", "detectedPort", "host", "folder", "action"
	Label     string
	Detail    string
	Host      string
	Target    sshcfg.Target
	Port      *workspace.PortForwardStatus
	PortState workspace.PortForwardState
	Heading   bool
	Action    func()
}

func (a *App) remoteRows() []remoteRow {
	r := a.ensureRemote()
	if !r.hostsLoaded {
		a.reloadSSHHosts()
	}
	q := strings.ToLower(strings.TrimSpace(r.filter))
	matches := func(parts ...string) bool {
		if q == "" {
			return true
		}
		for _, p := range parts {
			if strings.Contains(strings.ToLower(p), q) {
				return true
			}
		}
		return false
	}

	var rows []remoteRow
	if ws := a.workspace(); ws.Target().IsRemote {
		t := ws.Target()
		st := ws.ConnState()
		watchTag := "poll"
		if a.watcherActiveHealthy() {
			watchTag = "watch"
		}
		rows = append(rows, remoteRow{Kind: "heading", Label: "ACTIVE CONNECTION", Heading: true})
		rows = append(rows, remoteRow{
			Kind:   "active",
			Label:  t.Authority(),
			Detail: fmt.Sprintf("%s · %s/%s · %s", string(st), t.OS, t.Arch, watchTag),
			Host:   t.Host,
			Action: a.remoteMenu,
		})
		rows = append(rows, remoteRow{
			Kind:   "action",
			Label:  "  Open Remote Folder…",
			Detail: a.pathBase(a.root),
			Action: a.openFolder,
		})
		rows = append(rows, remoteRow{
			Kind:   "action",
			Label:  "  Show Connection Log",
			Action: a.remoteShowLog,
		})
		rows = append(rows, remoteRow{
			Kind:   "action",
			Label:  "  Close Remote Connection",
			Action: a.disconnectRemote,
		})

		forwards := a.forwardedPorts()
		rows = append(rows, remoteRow{Kind: "heading", Label: fmt.Sprintf("FORWARDED PORTS (%d)", len(forwards)), Heading: true})
		rows = append(rows, remoteRow{
			Kind:   "action",
			Label:  "+ Forward a Port…",
			Detail: "f / p to manage",
			Action: a.promptForwardPort,
		})
		forwardedEndpoints := make(map[string]bool, len(forwards))
		for _, f := range forwards {
			fCopy := f
			forwardedEndpoints[remoteEndpointKey(fCopy.Spec.RemoteHost, fCopy.Spec.RemotePort)] = true
			localLbl := fmt.Sprintf(":%d", fCopy.ActualLocalPort)
			if fCopy.ActualLocalPort == 0 {
				localLbl = "unbound"
			}
			label := fmt.Sprintf("%s → %s", localLbl, formatRemoteTarget(fCopy.Spec))
			var detParts []string
			if fCopy.Spec.Label != "" {
				detParts = append(detParts, fCopy.Spec.Label)
			}
			switch fCopy.State {
			case workspace.PortStatePaused:
				detParts = append(detParts, "paused")
			case workspace.PortStateError:
				detParts = append(detParts, "error")
			default:
				if fCopy.ActiveConns > 0 {
					detParts = append(detParts, fmt.Sprintf("%d conn", fCopy.ActiveConns))
				}
			}
			detail := strings.Join(detParts, " · ")
			if !matches(label, detail, fCopy.LocalAddr, fCopy.Spec.RemoteHost) {
				continue
			}
			rows = append(rows, remoteRow{
				Kind:      "port",
				Label:     label,
				Detail:    detail,
				Host:      t.Host,
				Port:      &fCopy,
				PortState: fCopy.State,
				Action:    func() { a.showPortActionsModal(fCopy) },
			})
		}

		// Show detected unforwarded remote listening ports when available.
		var detectedRows []remoteRow
		for _, dp := range r.detectedPorts {
			dp := dp
			remoteHost := remoteDialHostForListeningPort(dp)
			if forwardedEndpoints[remoteEndpointKey(remoteHost, dp.Port)] {
				continue
			}
			proc := dp.Process
			if proc == "" {
				proc = dp.BindAddress
			}
			label := formatDetectedPortLabel(dp)
			detail := proc
			if dp.BindAddress != "" && dp.BindAddress != "127.0.0.1" && dp.BindAddress != "0.0.0.0" && dp.Process != "" {
				detail += " · " + dp.BindAddress
			}
			detail += " · Enter to forward"
			if !matches(label, proc, dp.BindAddress, remoteHost) {
				continue
			}
			detectedRows = append(detectedRows, remoteRow{
				Kind:   "detectedPort",
				Label:  label,
				Detail: detail,
				Host:   t.Host,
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
		if len(detectedRows) > 0 {
			rows = append(rows, remoteRow{Kind: "heading", Label: fmt.Sprintf("DETECTED PORTS (%d)", len(detectedRows)), Heading: true})
			rows = append(rows, detectedRows...)
		}
	}

	// Group recent folders by host alias/name.
	recentByHost := map[string][]sshcfg.Target{}
	var extraHosts []sshcfg.HostEntry
	knownHost := map[string]bool{}
	for _, h := range r.hosts {
		knownHost[h.Alias] = true
	}
	for _, rec := range a.cfg.SSH.RecentTargets {
		t := sshcfg.Target{Host: rec.Host, User: rec.User, Port: rec.Port, Path: rec.Path}
		if rec.Path != "" {
			recentByHost[rec.Host] = append(recentByHost[rec.Host], t)
		}
		if !knownHost[rec.Host] {
			knownHost[rec.Host] = true
			extraHosts = append(extraHosts, sshcfg.HostEntry{
				Alias: rec.Host,
				User:  rec.User,
				Port:  rec.Port,
			})
		}
	}

	allHosts := make([]sshcfg.HostEntry, 0, len(r.hosts)+len(extraHosts))
	allHosts = append(allHosts, r.hosts...)
	allHosts = append(allHosts, extraHosts...)

	var hostRows []remoteRow
	for _, h := range allHosts {
		h := h
		folders := recentByHost[h.Alias]
		folderMatched := false
		for _, f := range folders {
			if matches(f.Path) {
				folderMatched = true
				break
			}
		}
		if !matches(h.Alias, h.HostName, h.User, h.ProxyJump) && !folderMatched {
			continue
		}
		target := sshcfg.Target{Host: h.Alias, User: h.User, Port: h.Port}
		if h.SourceFile != "" {
			// Let OpenSSH resolve User/Port from ~/.ssh/config for declared aliases.
			target = sshcfg.Target{Host: h.Alias}
		}
		hostRows = append(hostRows, remoteRow{
			Kind:   "host",
			Label:  h.Alias,
			Detail: h.Detail(),
			Host:   h.Alias,
			Target: target,
			Action: func() { a.connectRemoteTarget(target, false) },
		})
		if len(folders) > 0 && (r.expanded[h.Alias] || q != "") {
			for _, f := range folders {
				f := f
				if q != "" && !matches(h.Alias, f.Path) {
					continue
				}
				hostRows = append(hostRows, remoteRow{
					Kind:   "folder",
					Label:  "  " + filepath.Base(f.Path),
					Detail: f.Path,
					Host:   h.Alias,
					Target: f,
					Action: func() { a.connectRemoteTarget(f, false) },
				})
			}
		}
	}

	rows = append(rows, remoteRow{Kind: "heading", Label: fmt.Sprintf("SSH TARGETS (%d)", len(allHosts)), Heading: true})
	if len(hostRows) == 0 {
		rows = append(rows, remoteRow{
			Kind:   "action",
			Label:  "+ Connect to New SSH Host…",
			Detail: "No matching ~/.ssh/config hosts",
			Action: a.promptNewSSHHost,
		})
	} else {
		rows = append(rows, hostRows...)
	}
	return rows
}

func (a *App) drawRemoteSidebar() {
	r := a.sideRect
	rs := a.ensureRemote()
	if r.W < 6 || r.H < 3 {
		return
	}
	a.drawSidebarHeader("REMOTE", 12)
	btnX := r.X + r.W - 1
	for _, b := range []struct {
		id, label, hint string
	}{
		{"remote.openConfig", "Config", "Open ~/.ssh/config"},
		{"remote.refresh", "Refresh", "Reload SSH hosts"},
		{"remote.connect", "New", "Connect to SSH host"},
	} {
		lbl := a.actionLabel(b.id, b.label, true)
		bw := text.Width(lbl, 4) + 2
		btnX -= bw
		if btnX > r.X+7 {
			a.drawButton(btnX, r.Y, lbl, b.id, b.hint, false)
			btnX--
		}
	}

	rs.filterRect = rect{r.X + 1, r.Y + 2, max(1, r.W-2), 1}
	rs.filterOffset = a.drawSidebarInput(rs.filterRect, rs.filter, rs.filterCursor, "Filter SSH hosts…", "remoteFilter")

	listY := r.Y + 4
	listH := max(0, r.Y+r.H-listY)
	rs.listRect = rect{r.X, listY, r.W, listH}
	if listH <= 0 {
		return
	}

	rows := a.remoteRows()
	if rs.selected < 0 {
		rs.selected = 0
	}
	if rs.selected >= len(rows) {
		rs.selected = max(0, len(rows)-1)
	}
	// Ensure selection lands on a selectable row when possible.
	if rs.selected < len(rows) && rows[rs.selected].Heading {
		for i := rs.selected + 1; i < len(rows); i++ {
			if !rows[i].Heading {
				rs.selected = i
				break
			}
		}
	}
	if rs.selected < rs.top {
		rs.top = rs.selected
	}
	if rs.selected >= rs.top+listH {
		rs.top = rs.selected - listH + 1
	}
	rs.top = max(0, min(rs.top, max(0, len(rows)-listH)))

	a.sideHits = a.sideHits[:0]
	for i := 0; i < listH && rs.top+i < len(rows); i++ {
		idx := rs.top + i
		row := rows[idx]
		y := listY + i
		if row.Heading {
			st := a.sidebarBand(y).Foreground(a.colors.muted).Bold(true)
			a.put(r.X+1, y, max(0, r.W-2), fitLabel(row.Label, max(0, r.W-2)), st)
			continue
		}
		st := a.chrome
		if idx == rs.selected {
			st = a.selected
			if a.focus == "remote" {
				st = st.Bold(true)
			}
		}
		a.fill(rect{r.X, y, r.W, 1}, st)
		prefix := "  "
		prefixStyle := st.Foreground(a.colors.muted)
		switch row.Kind {
		case "active":
			prefix = "● "
			if a.workspace().ConnState() == workspace.StateConnected {
				prefixStyle = st.Foreground(a.colors.success).Bold(true)
			} else {
				prefixStyle = st.Foreground(a.colors.warning).Bold(true)
			}
		case "port":
			switch row.PortState {
			case workspace.PortStatePaused:
				prefix = "◐ "
				prefixStyle = st.Foreground(a.colors.warning).Bold(true)
			case workspace.PortStateError:
				prefix = "✕ "
				prefixStyle = st.Foreground(a.colors.danger).Bold(true)
			default:
				prefix = "● "
				prefixStyle = st.Foreground(a.colors.success).Bold(true)
			}
		case "detectedPort":
			prefix = "○ "
			prefixStyle = st.Foreground(a.accent.GetForeground())
		case "host":
			prefix = "▸ "
			if rs.expanded[row.Host] {
				prefix = "▾ "
			}
			if a.isRemote() && a.workspace().Target().Host == row.Host {
				prefixStyle = st.Foreground(a.colors.success)
			}
		case "folder":
			prefix = "  "
		}
		a.put(r.X+1, y, 2, prefix, prefixStyle)
		avail := max(0, r.W-4)
		line := row.Label
		if row.Detail != "" && text.Width(line, 4)+4 < avail {
			a.put(r.X+3, y, avail, fitLabel(line, avail), st)
			lw := text.Width(line, 4)
			rem := avail - lw - 2
			if rem > 2 {
				a.put(r.X+3+lw+2, y, rem, fitLabel(row.Detail, rem), st.Foreground(a.colors.muted))
			}
		} else {
			a.put(r.X+3, y, avail, fitLabel(line, avail), st)
		}
		a.registerSidebarRow(sideHit{rect: rect{r.X, y, r.W, 1}, Index: idx})
	}
	a.sidebarScroll(rs.listRect, rs.top, len(rows))
}

func (a *App) focusRemoteFilter() {
	a.showSidebar("Remote")
	rs := a.ensureRemote()
	a.focus = "remoteFilter"
	rs.filterCursor = len(rs.filter)
}

func (a *App) setRemoteFilter(s string) {
	rs := a.ensureRemote()
	rs.filter = strings.NewReplacer("\r", " ", "\n", " ", "\t", " ").Replace(s)
	rs.filterCursor = len(rs.filter)
	rs.selected = 0
	rs.top = 0
}

func (a *App) insertRemoteFilter(s string) {
	rs := a.ensureRemote()
	p := rs.filterCursor
	tail := len(rs.filter) - p
	a.setRemoteFilter(rs.filter[:p] + s + rs.filter[p:])
	rs.filterCursor = text.Snap(rs.filter, len(rs.filter)-tail)
}

func (a *App) remoteFilterKey(e *tcell.EventKey, name string) {
	rs := a.ensureRemote()
	switch name {
	case "escape":
		if rs.filter != "" {
			a.setRemoteFilter("")
		} else {
			a.focus = "remote"
		}
	case "enter", "down", "tab":
		a.focus = "remote"
	case "ctrl+u":
		a.setRemoteFilter("")
	case "left":
		rs.filterCursor = text.Prev(rs.filter, rs.filterCursor)
	case "right":
		rs.filterCursor = text.Next(rs.filter, rs.filterCursor)
	case "home":
		rs.filterCursor = 0
	case "end", "ctrl+e":
		rs.filterCursor = len(rs.filter)
	case "backspace", "backspace2":
		if rs.filterCursor > 0 {
			prev := text.Prev(rs.filter, rs.filterCursor)
			rs.filter = rs.filter[:prev] + rs.filter[rs.filterCursor:]
			rs.filterCursor = prev
			rs.selected = 0
			rs.top = 0
		}
	case "delete":
		if rs.filterCursor < len(rs.filter) {
			next := text.Next(rs.filter, rs.filterCursor)
			rs.filter = rs.filter[:rs.filterCursor] + rs.filter[next:]
			rs.selected = 0
			rs.top = 0
		}
	default:
		if e.Str() != "" && e.Modifiers()&(tcell.ModCtrl|tcell.ModAlt|tcell.ModMeta) == 0 {
			a.insertRemoteFilter(e.Str())
		}
	}
}

func (a *App) moveRemoteSelection(dir int) {
	rs := a.ensureRemote()
	rows := a.remoteRows()
	if len(rows) == 0 {
		return
	}
	idx := rs.selected + dir
	for idx >= 0 && idx < len(rows) && rows[idx].Heading {
		if dir >= 0 {
			idx++
		} else {
			idx--
		}
	}
	if idx >= 0 && idx < len(rows) && !rows[idx].Heading {
		rs.selected = idx
	}
}

func (a *App) remoteKey(e *tcell.EventKey, name string) {
	rs := a.ensureRemote()
	rows := a.remoteRows()
	switch name {
	case "up":
		a.moveRemoteSelection(-1)
	case "down":
		a.moveRemoteSelection(1)
	case "right":
		if rs.selected >= 0 && rs.selected < len(rows) && rows[rs.selected].Kind == "host" {
			rs.expanded[rows[rs.selected].Host] = true
		}
	case "left":
		if rs.selected >= 0 && rs.selected < len(rows) && rows[rs.selected].Kind == "host" {
			rs.expanded[rows[rs.selected].Host] = false
		}
	case "enter":
		if rs.selected >= 0 && rs.selected < len(rows) && rows[rs.selected].Action != nil {
			rows[rs.selected].Action()
		}
	case "space", " ":
		if rs.selected >= 0 && rs.selected < len(rows) && rows[rs.selected].Kind == "host" {
			h := rows[rs.selected].Host
			rs.expanded[h] = !rs.expanded[h]
		}
	case "n", "+":
		a.promptNewSSHHost()
	case "f":
		if a.isRemote() {
			a.promptForwardPort()
		}
	case "p":
		if a.isRemote() {
			a.showPortsManager()
		}
	case "c":
		if rs.selected >= 0 && rs.selected < len(rows) && rows[rs.selected].Kind == "port" && rows[rs.selected].Port != nil {
			if u := formatForwardedPortURL(*rows[rs.selected].Port); u != "" {
				a.writeClipboard(u, false)
				a.notify("Copied " + u)
			}
		}
	case "o":
		if rs.selected >= 0 && rs.selected < len(rows) && rows[rs.selected].Kind == "port" && rows[rs.selected].Port != nil {
			a.openForwardedPortInBrowser(*rows[rs.selected].Port)
		}
	case "x", "delete", "backspace", "backspace2":
		if rs.selected >= 0 && rs.selected < len(rows) && rows[rs.selected].Kind == "port" && rows[rs.selected].Port != nil {
			if pm := a.portManager(); pm != nil {
				st := *rows[rs.selected].Port
				_ = pm.StopForward(st.Spec.ID)
				a.syncDaemonState(false)
				a.notify("Stopped forwarding " + formatRemoteTarget(st.Spec))
			}
		}
	case "r":
		a.reloadSSHHosts()
		if a.isRemote() {
			a.refreshDetectedRemotePorts(false)
			a.notify("Reloaded SSH hosts and remote ports")
		} else {
			a.notify("Reloaded SSH hosts")
		}
	case "e":
		a.openSSHConfig()
	case "k":
		if rs.selected >= 0 && rs.selected < len(rows) && rows[rs.selected].Host != "" {
			a.confirmKillRemoteServer(sshcfg.Target{Host: rows[rs.selected].Host})
		}
	case "l":
		a.remoteShowLog()
	case "d":
		if a.isRemote() {
			a.disconnectRemote()
		}
	case "/", "ctrl+f":
		a.focusRemoteFilter()
	case "escape":
		if rs.filter != "" {
			a.setRemoteFilter("")
		} else {
			a.focus = a.activeEditorPaneFocus()
		}
	default:
		if e.Str() != "" && e.Modifiers()&(tcell.ModCtrl|tcell.ModAlt|tcell.ModMeta) == 0 {
			a.focusRemoteFilter()
			a.insertRemoteFilter(e.Str())
		}
	}
}

func (a *App) remoteMouse(x, y, wheel int, fresh bool) {
	rs := a.ensureRemote()
	if fresh && rs.filterRect.contains(x, y) {
		a.focus = "remoteFilter"
		offset := text.Snap(rs.filter, min(rs.filterOffset, len(rs.filter)))
		rs.filterOffset = offset
		rs.filterCursor = offset + text.Offset(rs.filter[offset:], max(0, x-rs.filterRect.X), a.cfg.TabSize)
		return
	}
	rows := a.remoteRows()
	if wheel != 0 && rs.listRect.contains(x, y) {
		rs.top = max(0, min(rs.top+wheel, max(0, len(rows)-max(1, rs.listRect.H))))
	}
	if fresh {
		a.focus = "remote"
	}
	if hit, ok := a.hitboxes.HitTop(x, y, func(h Hitbox) bool { return h.Kind == hitSidebarRow }); ok && hit.Index < len(rows) {
		row := rows[hit.Index]
		a.hoverHint = row.Label
		if row.Detail != "" {
			a.hoverHint += " · " + row.Detail
		}
		if !fresh {
			return
		}
		wasSelected := rs.selected == hit.Index
		rs.selected = hit.Index
		if row.Kind == "host" && !wasSelected {
			rs.expanded[row.Host] = !rs.expanded[row.Host]
			return
		}
		if row.Action != nil {
			row.Action()
		}
		return
	}
}
