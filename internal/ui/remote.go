package ui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/acp"
	"sunbook/internal/config"
	"sunbook/internal/remote/askpass"
	"sunbook/internal/remote/sshcfg"
	"sunbook/internal/remote/sshclient"
	"sunbook/internal/workspace"
)

// BuildInfo carries version and server compatibility identifiers injected from main.
type BuildInfo struct {
	Version        string
	RawBuildID     string
	ServerBuildID  string
	ReleaseVersion string
}

var currentBuildInfo = BuildInfo{
	Version:       "0.6.0",
	RawBuildID:    "dev",
	ServerBuildID: "0.6.0-dev",
}

// SetBuildInfo configures the version/build identity used when deploying remote servers.
func SetBuildInfo(info BuildInfo) {
	if info.Version != "" {
		currentBuildInfo = info
	}
}

type remoteUIState struct {
	hosts        []sshcfg.HostEntry
	hostsLoaded  bool
	hostsError   string
	filter       string
	filterCursor int
	filterOffset int
	filterRect   rect
	listRect     rect
	selected     int
	top          int
	expanded     map[string]bool

	connecting    bool
	connectHost   string
	connectStage  string
	connectLog    []string
	connectCancel context.CancelFunc
	connectSeq    int

	lastLog     string
	stateDetail string

	detectedPorts       []workspace.RemoteListeningPort
	detectedSource      string
	detectedErr         string
	detectedLoaded      bool
	initialDetectSeeded bool
	seenDetectedPorts   map[string]bool
	portDetectRunning   bool
	nextPortDetect      time.Time

	pendingTarget *sshcfg.Target
}

func (a *App) ensureRemote() *remoteUIState {
	if a.remote == nil {
		a.remote = &remoteUIState{expanded: map[string]bool{}}
	}
	return a.remote
}

// NewRemote constructs an App targeting an SSH destination (e.g. from CLI
// `sunbook --remote ssh://host/path`). Connection begins automatically once
// App.Run() starts so progress and interactive SSH_ASKPASS prompts render in TUI.
func NewRemote(screen tcell.Screen, cfg config.Config, target sshcfg.Target) (*App, error) {
	app, err := New(screen, cfg, "")
	if err != nil {
		return nil, err
	}
	r := app.ensureRemote()
	t := target
	r.pendingTarget = &t
	return app, nil
}

func (a *App) startPendingRemoteConnect() {
	if a.remote == nil || a.remote.pendingTarget == nil {
		return
	}
	target := *a.remote.pendingTarget
	a.remote.pendingTarget = nil
	a.connectRemoteTarget(target, true)
}

func (a *App) reloadSSHHosts() {
	r := a.ensureRemote()
	hosts, err := sshcfg.LoadHosts(a.cfg.SSH.ConfigFile)
	r.hostsLoaded = true
	if err != nil {
		r.hostsError = err.Error()
		r.hosts = nil
		return
	}
	r.hostsError = ""
	r.hosts = hosts
}

func (a *App) remoteConnectPrompt() {
	a.reloadSSHHosts()
	r := a.ensureRemote()
	var items []item
	items = append(items, item{
		Label:  "+ Connect to New SSH Host…",
		Detail: "Enter [user@]host[:port][/path] or ssh://…",
		Action: a.promptNewSSHHost,
	})
	seen := map[string]bool{}
	for _, rec := range a.cfg.SSH.RecentTargets {
		rec := rec
		t := sshcfg.Target{Host: rec.Host, User: rec.User, Port: rec.Port, Path: rec.Path}
		key := t.URI()
		if seen[key] {
			continue
		}
		seen[key] = true
		label := t.Display()
		detail := rec.Path
		if detail == "" {
			detail = "recent · home folder"
		} else {
			detail = "recent · " + detail
		}
		items = append(items, item{
			Label:  label,
			Detail: detail,
			Search: label + " " + rec.Path,
			Action: func() { a.connectRemoteTarget(t, false) },
		})
	}
	for _, h := range r.hosts {
		h := h
		t := sshcfg.Target{Host: h.Alias}
		if seen[t.URI()] {
			continue
		}
		seen[t.URI()] = true
		detail := h.Detail()
		if detail == "" {
			detail = "~/.ssh/config"
		}
		items = append(items, item{
			Label:  h.Alias,
			Detail: detail,
			Search: h.Alias + " " + h.HostName + " " + h.User,
			Action: func() { a.connectRemoteTarget(t, false) },
		})
	}
	items = append(items, item{
		Label:  "Open SSH Config File…",
		Detail: a.effectiveSSHConfigPath(),
		Action: a.openSSHConfig,
	})
	a.setModal(&modal{
		Title:        "Remote-SSH: Connect to Host",
		InputEnabled: true,
		Filter:       true,
		AutoHeight:   true,
		Placeholder:  "Select a host or choose + Connect to New SSH Host…",
		Items:        items,
		Hint:         "Type to filter · Enter connects · Esc closes",
	})
}

func (a *App) promptNewSSHHost() {
	a.compactPrompt("SSH Target", "", "user@host[:port][/path] or ssh://host/path", func(raw string) {
		target, err := sshcfg.ParseTarget(raw)
		if err != nil {
			a.showError(err)
			return
		}
		a.connectRemoteTarget(target, false)
	})
}

func (a *App) effectiveSSHConfigPath() string {
	if strings.TrimSpace(a.cfg.SSH.ConfigFile) != "" {
		return a.cfg.SSH.ConfigFile
	}
	return sshcfg.DefaultConfigPath()
}

func (a *App) openSSHConfig() {
	cfgPath := a.effectiveSSHConfigPath()
	if cfgPath == "" {
		a.notify("Could not determine ~/.ssh/config path")
		return
	}
	if a.isRemote() {
		a.notify("Disconnect from remote host first to edit local " + cfgPath)
		return
	}
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0700); err != nil {
		a.showError(err)
		return
	}
	if err := a.open(cfgPath); err != nil {
		a.showError(err)
		return
	}
	a.notify("Opened " + cfgPath)
}

func (a *App) remoteMenu() {
	ws := a.workspace()
	if !ws.Target().IsRemote {
		items := []item{
			{Label: "Connect to Host…", Detail: "Select or enter an SSH target", Action: a.remoteConnectPrompt},
			{Label: "Open Remote Explorer", Detail: "Ctrl+Shift+R", Action: func() { a.showSidebar("Remote") }},
			{Label: "Open SSH Config File…", Detail: a.effectiveSSHConfigPath(), Action: a.openSSHConfig},
			{Label: "Remote-SSH Settings…", Detail: "Server download: " + a.cfg.SSH.ServerDownload, Action: a.remoteSettingsMenu},
		}
		if r := a.ensureRemote(); r.lastLog != "" {
			items = append(items, item{Label: "Show Last Connection Log", Action: a.remoteShowLog})
		}
		a.setModal(&modal{
			Title:      "Remote-SSH",
			Compact:    true,
			AutoHeight: true,
			Items:      items,
			Hint:       "↑/↓ choose · Enter runs · Esc closes",
		})
		return
	}
	t := ws.Target()
	st := ws.ConnState()
	fwdCount := len(a.forwardedPorts())
	portsDetail := "No forwarded ports"
	if fwdCount == 1 {
		portsDetail = "1 forwarded port"
	} else if fwdCount > 1 {
		portsDetail = fmt.Sprintf("%d forwarded ports", fwdCount)
	}
	items := []item{
		{Label: "Open Folder on " + t.Authority() + "…", Detail: a.root, Action: a.openFolder},
		{Label: "Forward a Port…", Detail: "127.0.0.1:<local> → remote loopback/intranet", Action: a.promptForwardPort},
		{Label: "Manage Forwarded Ports…", Detail: portsDetail, Action: a.showPortsManager},
		{Label: "Connect to Another Host…", Detail: "Switch SSH host", Action: a.remoteConnectPrompt},
	}
	if st != workspace.StateConnected {
		items = append(items, item{Label: "Reconnect to " + t.Authority(), Detail: string(st), Action: a.reconnectRemote})
	}
	items = append(items,
		item{Label: "Show Connection Log", Detail: fmt.Sprintf("%s/%s · PID %d", t.OS, t.Arch, t.ServerPID), Action: a.remoteShowLog},
		item{Label: "Remote-SSH Settings…", Detail: "Server download: " + a.cfg.SSH.ServerDownload, Action: a.remoteSettingsMenu},
		item{Label: "Kill Remote Server on " + t.Authority() + "…", Detail: "Stop ~/.sunbook-server daemon", Action: func() { a.confirmKillRemoteServer(sshcfg.Target{Host: t.Host, User: t.User, Port: t.Port}) }},
		item{Label: "Close Remote Connection", Detail: "Return to local workspace (" + filepath.Base(a.localRoot) + ")", Action: a.disconnectRemote},
	)
	a.setModal(&modal{
		Title:      "SSH: " + t.Authority(),
		Subtitle:   fmt.Sprintf("%s · %s/%s · server %s", string(st), t.OS, t.Arch, t.ServerVersion),
		Compact:    true,
		AutoHeight: true,
		Items:      items,
		Hint:       "↑/↓ choose · Enter runs · Esc closes",
	})
}

func (a *App) remoteSettingsMenu() {
	ghProxy := "Off"
	if a.cfg.EffectiveSSHUseGHProxy() {
		ghProxy = "On"
	}
	ctl := "On"
	if !a.cfg.EffectiveSSHControlMaster() {
		ctl = "Off"
	}
	xbuild := "On"
	if !a.cfg.EffectiveSSHAllowDevCrossBuild() {
		xbuild = "Off"
	}
	rwatch := "On"
	if !a.cfg.EffectiveSSHRemoteWatcher() {
		rwatch = "Off"
	}
	a.setModal(&modal{
		Title:      "Remote-SSH Settings",
		Compact:    true,
		AutoHeight: true,
		Hint:       "↑/↓ choose · Enter toggles/changes · Esc closes",
		Items: []item{
			{Label: "Remote File Watcher", Detail: rwatch, Action: a.toggleRemoteWatcher},
			{Label: "Remote Port Auto-Detection…", Detail: a.effectiveAutoForwardLabel(), Action: a.chooseRemoteAutoForwardMode},
			{Label: "Server Download Strategy…", Detail: a.cfg.SSH.ServerDownload, Action: a.chooseRemoteDownloadStrategy},
			{Label: "Use gh-proxy for Server Downloads", Detail: ghProxy, Action: func() {
				v := !a.cfg.EffectiveSSHUseGHProxy()
				a.cfg.SSH.UseGHProxy = &v
				a.saveSSHConfigNotice("Remote-SSH gh-proxy: " + map[bool]string{true: "on", false: "off"}[v])
			}},
			{Label: "OpenSSH ControlMaster Reuse", Detail: ctl, Action: func() {
				v := !a.cfg.EffectiveSSHControlMaster()
				a.cfg.SSH.UseControlMaster = &v
				a.saveSSHConfigNotice("OpenSSH ControlMaster: " + map[bool]string{true: "on", false: "off"}[v])
			}},
			{Label: "Dev Auto Cross-Compile Fallback", Detail: xbuild, Action: func() {
				v := !a.cfg.EffectiveSSHAllowDevCrossBuild()
				a.cfg.SSH.AllowDevCrossBuild = &v
				a.saveSSHConfigNotice("Dev cross-compile fallback: " + map[bool]string{true: "on", false: "off"}[v])
			}},
			{Label: "Open SSH Config File…", Detail: a.effectiveSSHConfigPath(), Action: a.openSSHConfig},
		},
	})
}

func (a *App) chooseRemoteDownloadStrategy() {
	modes := []struct{ id, label, detail string }{
		{"auto", "Auto (Recommended)", "Remote download → fallback to local download / binary upload"},
		{"local", "Local Upload Only", "Always prepare server binary locally and upload over SSH"},
		{"remote", "Remote Download Only", "Download from GitHub Releases directly on remote host"},
		{"off", "Off (Pre-installed Only)", "Require ~/.sunbook-server binary to already exist on remote"},
	}
	items := make([]item, 0, len(modes))
	for _, m := range modes {
		m := m
		lbl := m.label
		if a.cfg.SSH.ServerDownload == m.id {
			lbl += " · current"
		}
		items = append(items, item{
			Label:  lbl,
			Detail: m.detail,
			Action: func() {
				a.cfg.SSH.ServerDownload = m.id
				a.saveSSHConfigNotice("Remote-SSH server download: " + m.id)
			},
		})
	}
	a.setModal(&modal{
		Title:      "Remote-SSH Server Download",
		Compact:    true,
		AutoHeight: true,
		Items:      items,
		Hint:       "↑/↓ choose · Enter saves · Esc closes",
	})
}

func (a *App) saveSSHConfigNotice(msg string) {
	if a.cfg.FilePath != "" {
		if err := config.SaveSSHConfig(a.cfg.FilePath, a.cfg.SSH); err != nil {
			a.notify(msg + " (could not save: " + err.Error() + ")")
			return
		}
		a.notifyConfigChanged()
	}
	a.notify(msg)
}

func (a *App) connectRemoteTarget(target sshcfg.Target, trustExplicit bool) {
	if err := target.Validate(); err != nil {
		a.showError(err)
		return
	}
	// Confirm unsaved changes in current workspace before switching hosts.
	var next func(int)
	next = func(i int) {
		if i < len(a.docs) {
			a.confirmDocument(a.docs[i], func() { next(i + 1) })
			return
		}
		a.beginRemoteConnect(target, trustExplicit)
	}
	next(0)
}

func (a *App) beginRemoteConnect(target sshcfg.Target, trustExplicit bool) {
	r := a.ensureRemote()
	if r.connectCancel != nil {
		r.connectCancel()
	}
	r.connectSeq++
	seq := r.connectSeq
	ctx, cancel := context.WithCancel(a.ctx)
	r.connecting = true
	r.connectHost = target.Display()
	r.connectStage = "Starting SSH connection…"
	r.connectLog = []string{"Target: " + target.URI()}
	r.connectCancel = cancel

	a.showRemoteProgressModal(seq)

	opts := sshclient.ConnectOptions{
		Target:         target,
		Config:         a.cfg,
		ToolResolver:   a.localToolResolver(),
		Version:        currentBuildInfo.Version,
		RawBuildID:     currentBuildInfo.RawBuildID,
		ServerBuildID:  currentBuildInfo.ServerBuildID,
		ReleaseVersion: currentBuildInfo.ReleaseVersion,
		AskpassHandler: func(pctx context.Context, prompt askpass.Prompt) (string, bool) {
			return a.handleSSHAskpass(pctx, seq, target.Display(), prompt)
		},
		OnProgress: func(stage string) {
			a.post(func() {
				if r.connectSeq != seq {
					return
				}
				r.connectStage = stage
				r.connectLog = append(r.connectLog, stage)
				if len(r.connectLog) > 12 {
					r.connectLog = r.connectLog[len(r.connectLog)-12:]
				}
				if modalKindOf(a.modal) == modalKindRemoteConnect {
					a.modal.Body = append([]string(nil), r.connectLog...)
				}
			})
		},
		OnLog: func(line string) {
			a.postQuiet(func() {
				if r.connectSeq != seq {
					return
				}
				if r.lastLog == "" {
					r.lastLog = line
				} else {
					r.lastLog += "\n" + line
				}
			})
		},
	}

	go func() {
		rb, err := sshclient.Connect(ctx, opts)
		a.post(func() {
			if r.connectSeq != seq {
				if rb != nil {
					_ = rb.Close()
				}
				return
			}
			r.connecting = false
			r.connectCancel = nil
			if err != nil {
				if ctx.Err() != nil {
					a.notify("SSH connection cancelled")
					return
				}
				a.setModal(&modal{
					Title:      "SSH Connection Failed",
					AutoHeight: true,
					Body:       []string{target.Display(), "", err.Error()},
					Items: []item{
						{Label: "Retry", Action: func() { a.beginRemoteConnect(target, trustExplicit) }},
						{Label: "Show Connection Log", Action: a.remoteShowLog},
						{Label: "Close"},
					},
					Hint: "↑/↓ choose · Enter accepts · Esc closes",
				})
				return
			}
			r.lastLog = rb.Logs()
			a.activateRemoteBackend(rb, target, trustExplicit)
		})
	}()
}

func (a *App) showRemoteProgressModal(seq int) {
	r := a.ensureRemote()
	a.setModal(&modal{
		Kind:       modalKindRemoteConnect,
		Title:      "Connecting to " + r.connectHost + "…",
		AutoHeight: true,
		Body:       append([]string(nil), r.connectLog...),
		Items:      []item{{Label: "Cancel", Action: func() { a.cancelRemoteConnect(seq) }}},
		Hint:       "Esc cancels connection",
		Cancel:     func() { a.cancelRemoteConnect(seq) },
	})
}

func (a *App) cancelRemoteConnect(seq int) {
	r := a.ensureRemote()
	if r.connectSeq == seq && r.connectCancel != nil {
		r.connectCancel()
		r.connectCancel = nil
		r.connecting = false
	}
}

func (a *App) handleSSHAskpass(ctx context.Context, seq int, host string, prompt askpass.Prompt) (string, bool) {
	type reply struct {
		answer   string
		accepted bool
	}
	ch := make(chan reply, 1)
	send := func(ans string, ok bool) {
		select {
		case ch <- reply{ans, ok}:
		default:
		}
	}

	a.post(func() {
		r := a.ensureRemote()
		if r.connectSeq != seq && !a.isRemote() {
			send("", false)
			return
		}
		if prompt.Kind == askpass.KindHostKeyConfirm {
			lines := strings.Split(strings.TrimSpace(prompt.Text), "\n")
			a.setModal(&modal{
				Title:      "SSH Host Key Verification (" + host + ")",
				AutoHeight: true,
				Body:       lines,
				Items: []item{
					{Label: "Trust & Continue (yes)", Action: func() {
						send("yes", true)
						if r.connecting {
							a.showRemoteProgressModal(seq)
						}
					}},
					{Label: "Reject (no)", Action: func() { send("no", false) }},
				},
				Hint:   "Verify fingerprint before trusting · Esc cancels",
				Cancel: func() { send("", false) },
			})
			return
		}
		title := "SSH Authentication (" + host + ")"
		placeholder := "Enter response…"
		if prompt.Kind == askpass.KindPassphrase {
			title = "SSH Key Passphrase (" + host + ")"
			placeholder = "Enter key passphrase…"
		} else if prompt.Kind == askpass.KindPassword {
			title = "SSH Password (" + host + ")"
			placeholder = "Enter password…"
		}
		m := &modal{
			Title:        title,
			Subtitle:     strings.TrimSpace(prompt.Text),
			Placeholder:  placeholder,
			InputEnabled: true,
			Secret:       prompt.Secret,
			Compact:      true,
			Hint:         "Enter submits · Ctrl+U clears · Esc cancels",
			Cancel:       func() { send("", false) },
		}
		m.Submit = func(val string, _ int) {
			m.Cancel = nil
			send(val, true)
			if r.connecting {
				a.showRemoteProgressModal(seq)
			}
		}
		a.setModal(m)
	})

	select {
	case <-ctx.Done():
		return "", false
	case <-a.ctx.Done():
		return "", false
	case res := <-ch:
		return res.answer, res.accepted
	}
}

func (a *App) activateRemoteBackend(rb *sshclient.RemoteBackend, target sshcfg.Target, trustExplicit bool) {
	a.closeModal(true)
	// Save the outgoing workspace session once with its original backend before
	// swapping a.ws to the new SSH backend.
	_ = a.saveSession()
	oldWS := a.ws
	if !a.isRemote() && a.root != "" {
		a.localRoot = a.root
	}
	rb.SetStateListener(func(st workspace.ConnState, detail string) {
		a.post(func() {
			if a.ws != rb {
				return
			}
			r := a.ensureRemote()
			r.stateDetail = detail
			r.lastLog = rb.Logs()
			switch st {
			case workspace.StateReconnecting:
				a.tightenFallbackPollDeadline()
				a.notify("SSH (" + rb.Target().Authority() + "): " + detail)
			case workspace.StateDisconnected:
				a.tightenFallbackPollDeadline()
				a.notify("SSH (" + rb.Target().Authority() + "): " + detail)
			case workspace.StateConnected:
				if detail == "" {
					a.notify("Reconnected to SSH: " + rb.Target().Authority())
					a.bumpWorkspaceGeneration()
					if a.acp != nil && a.acp.state == acp.StateError && a.acp.lastSessionID != "" {
						a.appendACPSystemBlock("SSH reconnected · resuming session via ACP: Restart / Reconnect Agent")
						if a.acp.open && !a.readOnly {
							a.startACPSession(true)
						}
					}
				}
				if a.watcher == nil && a.cfg.EffectiveSSHRemoteWatcher() {
					a.initWorkspaceWatcher()
				}
				a.scanTree()
				a.refreshGit()
			}
		})
	})

	r := a.ensureRemote()
	r.detectedPorts = nil
	r.detectedSource = ""
	r.detectedErr = ""
	r.detectedLoaded = false
	r.initialDetectSeeded = false
	r.seenDetectedPorts = map[string]bool{}
	r.portDetectRunning = false
	r.nextPortDetect = zeroTime

	rb.SetPortsChangeListener(func() {
		a.postQuiet(func() {
			if a.ws != rb {
				return
			}
			a.syncDaemonState(false)
			if !a.isDetached() {
				a.invalidate()
			}
		})
	})

	a.ws = rb
	a.configureWorkspaceTools()
	a.closeWorkspaceWatcher()
	if oldWS != nil && oldWS != rb {
		_ = oldWS.Close()
	}

	remotePath := strings.TrimSpace(target.Path)
	if remotePath == "" || remotePath == "~" {
		remotePath = rb.Target().Home
		if remotePath == "" {
			remotePath = "/"
		}
	} else if strings.HasPrefix(remotePath, "~/") {
		remotePath = a.pathJoin(rb.Target().Home, strings.TrimPrefix(remotePath, "~/"))
	}

	var openFile string
	if st, err := rb.Stat(a.ctx, remotePath); err == nil {
		if !st.IsDir {
			openFile = remotePath
			remotePath = a.pathDir(remotePath)
		}
	} else {
		// Fallback to remote home if requested path doesn't exist yet.
		a.notify("Remote path unavailable (" + err.Error() + "); opening home folder")
		remotePath = rb.Target().Home
		if remotePath == "" {
			remotePath = "/"
		}
	}
	remotePath = a.canonicalFolderPath(remotePath)

	readOnly := false
	if trustExplicit || a.isFolderTrusted(remotePath) {
		if !a.isFolderTrusted(remotePath) {
			a.sessionTrusted, _ = appendTrustedPath(a.sessionTrusted, a.trustKey(remotePath))
		}
		a.applySwitchWorkspaceNoSave(remotePath, false, nil)
	} else {
		// Connect into Read-Only safely first and immediately offer Trust & Edit prompt.
		readOnly = true
		a.applySwitchWorkspaceNoSave(remotePath, true, nil)
		a.promptTrustFolder(remotePath, true)
	}

	if openFile != "" {
		a.showError(a.open(openFile))
	}
	a.initWorkspaceWatcher()
	if !readOnly {
		a.restoreHostSavedPorts()
		a.scheduleNextPortDetect(time.Now().Add(500 * time.Millisecond))
		a.notify(fmt.Sprintf("Connected to SSH: %s (%s/%s)", rb.Target().Authority(), rb.Target().OS, rb.Target().Arch))
	} else {
		a.scheduleNextPortDetect(time.Now().Add(remotePortDetectInterval))
	}
	a.recordRecentRemote(rb.Target(), remotePath)
}

func (a *App) disconnectRemote() {
	if !a.isRemote() {
		a.notify("Already using a local workspace")
		return
	}
	var next func(int)
	next = func(i int) {
		if i < len(a.docs) {
			a.confirmDocument(a.docs[i], func() { next(i + 1) })
			return
		}
		_ = a.saveSession()
		oldWS := a.ws
		if rb, ok := oldWS.(*sshclient.RemoteBackend); ok {
			a.ensureRemote().lastLog = rb.Logs()
		}
		r := a.ensureRemote()
		r.detectedPorts = nil
		r.detectedSource = ""
		r.detectedErr = ""
		r.detectedLoaded = false
		r.initialDetectSeeded = false
		r.seenDetectedPorts = nil
		r.portDetectRunning = false
		r.nextPortDetect = zeroTime
		a.ws = workspace.NewLocalBackendWithResolver(a.localToolResolver())
		a.configureWorkspaceTools()
		a.closeWorkspaceWatcher()
		if oldWS != nil {
			_ = oldWS.Close()
		}
		targetRoot := a.localRoot
		if targetRoot == "" {
			targetRoot, _ = os.Getwd()
		}
		a.applySwitchWorkspaceNoSave(targetRoot, false, nil)
		a.initWorkspaceWatcher()
		a.notify("Disconnected from SSH · returned to local workspace")
	}
	next(0)
}

func (a *App) reconnectRemote() {
	rb, ok := a.ws.(*sshclient.RemoteBackend)
	if !ok {
		a.notify("Not connected to a remote SSH host")
		return
	}
	a.notify("Reconnecting to " + rb.Target().Authority() + "…")
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, 30*time.Second)
		defer cancel()
		err := rb.Reconnect(ctx)
		a.post(func() {
			a.ensureRemote().lastLog = rb.Logs()
			if err != nil {
				a.showError(err)
				return
			}
			a.notify("Reconnected to " + rb.Target().Authority())
			if a.acp != nil && a.acp.state == acp.StateError && a.acp.lastSessionID != "" {
				a.appendACPSystemBlock("SSH reconnected · resuming session via ACP: Restart / Reconnect Agent")
				if a.acp.open && !a.readOnly {
					a.startACPSession(true)
				}
			}
			a.scanTree()
			a.refreshGit()
		})
	}()
}

func (a *App) remoteShowLog() {
	text := a.ensureRemote().lastLog
	if rb, ok := a.ws.(*sshclient.RemoteBackend); ok {
		text = rb.Logs()
		a.ensureRemote().lastLog = text
	}
	if strings.TrimSpace(text) == "" {
		a.notify("No SSH connection log recorded yet")
		return
	}
	a.showText("Remote-SSH Connection Log", text)
}

func (a *App) remoteKillServerPrompt() {
	if t := a.workspace().Target(); t.IsRemote {
		a.confirmKillRemoteServer(sshcfg.Target{Host: t.Host, User: t.User, Port: t.Port})
		return
	}
	a.reloadSSHHosts()
	var items []item
	for _, h := range a.ensureRemote().hosts {
		h := h
		items = append(items, item{
			Label:  h.Alias,
			Detail: h.Detail(),
			Action: func() { a.confirmKillRemoteServer(sshcfg.Target{Host: h.Alias}) },
		})
	}
	if len(items) == 0 {
		a.prompt("Kill Remote Server on Host", "", func(raw string) {
			t, err := sshcfg.ParseTarget(raw)
			if err != nil {
				a.showError(err)
				return
			}
			a.confirmKillRemoteServer(t)
		})
		return
	}
	a.setModal(&modal{
		Title:        "Kill Remote SunBook Server",
		InputEnabled: true,
		Filter:       true,
		AutoHeight:   true,
		Items:        items,
		Hint:         "Choose a host to stop its remote sunbook-server daemon",
	})
}

func (a *App) confirmKillRemoteServer(target sshcfg.Target) {
	a.choose("Kill SunBook server on "+target.Display()+"?", []item{
		{Label: "Kill Remote Server", Detail: "Stops daemon and active remote terminals on host", Action: func() {
			a.notify("Stopping remote SunBook server on " + target.Display() + "…")
			opts := sshclient.ConnectOptions{
				Target:        target,
				Config:        a.cfg,
				ToolResolver:  a.localToolResolver(),
				Version:       currentBuildInfo.Version,
				ServerBuildID: currentBuildInfo.ServerBuildID,
			}
			go func() {
				ctx, cancel := context.WithTimeout(a.ctx, 15*time.Second)
				defer cancel()
				err := sshclient.KillRemoteServer(ctx, opts)
				a.post(func() {
					if err != nil {
						a.showError(err)
						return
					}
					a.notify("Stopped remote SunBook server on " + target.Display())
				})
			}()
		}},
		{Label: "Cancel"},
	})
}

func (a *App) recordRecentRemote(t workspace.Target, remotePath string) {
	if !t.IsRemote || t.Host == "" {
		return
	}
	entry := config.SSHRecentTarget{
		Host:     t.Host,
		User:     t.User,
		Port:     t.Port,
		Path:     remotePath,
		LastUsed: time.Now().UTC().Format(time.RFC3339),
	}
	updated := []config.SSHRecentTarget{entry}
	for _, old := range a.cfg.SSH.RecentTargets {
		if old.Host == entry.Host && old.User == entry.User && old.Port == entry.Port && old.Path == entry.Path {
			continue
		}
		updated = append(updated, old)
		if len(updated) >= 20 {
			break
		}
	}
	a.cfg.SSH.RecentTargets = updated
	if a.cfg.FilePath != "" {
		_ = config.SaveSSHConfig(a.cfg.FilePath, a.cfg.SSH)
	}
}

func (a *App) showDoctor() {
	ws := a.workspace()
	opts := config.DoctorOptions{
		WorkspaceRoot: a.root,
		Trusted:       !a.readOnly && a.isFolderTrusted(a.root),
		HostAlias:     ws.Target().HostKey(),
	}
	if !ws.Target().IsRemote {
		opts.Resolver = ws.ToolResolver()
		a.showText("Dependencies", config.DoctorWithOptions(a.cfg, opts))
		return
	}
	a.notify("Checking remote dependencies…")
	go func() {
		ctx, cancel := context.WithTimeout(a.ctx, 10*time.Second)
		defer cancel()
		out, err := ws.DoctorWithOptions(ctx, a.cfg, opts)
		a.post(func() {
			if err != nil {
				a.showError(err)
				return
			}
			a.message = ""
			a.showText("Remote Dependencies", out)
		})
	}()
}
