package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/config"
	"sunbook/internal/daemon"
	"sunbook/internal/plugin"
	"sunbook/internal/remote/askpass"
	"sunbook/internal/remote/server"
	"sunbook/internal/remote/sshcfg"
	"sunbook/internal/terminal"
	"sunbook/internal/ui"
	"sunbook/internal/updater"
)

var (
	version = "0.6.7"
	buildID = "dev"
)

func computeBuildInfo() ui.BuildInfo {
	if buildID == "release" {
		return ui.BuildInfo{
			Version:        version,
			RawBuildID:     buildID,
			ServerBuildID:  version,
			ReleaseVersion: version,
		}
	}
	id := buildID
	if id == "" || id == "dev" {
		suffix := ""
		if bi, ok := debug.ReadBuildInfo(); ok {
			var rev string
			var dirty bool
			for _, s := range bi.Settings {
				switch s.Key {
				case "vcs.revision":
					if len(s.Value) >= 8 {
						rev = s.Value[:8]
					} else {
						rev = s.Value
					}
				case "vcs.modified":
					dirty = s.Value == "true"
				}
			}
			if rev != "" {
				suffix = rev
				if dirty {
					suffix += "-dirty"
				}
			}
		}
		if suffix == "" || strings.HasSuffix(suffix, "-dirty") {
			// Compute a fast, content-derived fingerprint (size + head/tail chunks)
			// that stays identical after uploading the binary to a remote host.
			if short := fastBinaryFingerprint(); short != "" {
				if suffix == "" {
					suffix = short
				} else {
					suffix = strings.TrimSuffix(suffix, "-dirty") + "-" + short
				}
			}
		}
		if suffix != "" {
			id = "dev-" + suffix
		} else {
			id = "dev"
		}
	}
	return ui.BuildInfo{
		Version:       version,
		RawBuildID:    id,
		ServerBuildID: version + "-" + id,
	}
}

func fastBinaryFingerprint() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	f, err := os.Open(exe)
	if err != nil {
		return ""
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return ""
	}
	h := sha256.New()
	fmt.Fprintf(h, "%s:%d:", version, st.Size())
	buf := make([]byte, 64*1024)
	if n, err := f.ReadAt(buf, 0); n > 0 && (err == nil || err.Error() == "EOF") {
		_, _ = h.Write(buf[:n])
	}
	if st.Size() > int64(len(buf)) {
		if n, err := f.ReadAt(buf, st.Size()-int64(len(buf))); n > 0 && (err == nil || err.Error() == "EOF") {
			_, _ = h.Write(buf[:n])
		}
	}
	return hex.EncodeToString(h.Sum(nil)[:4])
}

func main() {
	// Early SSH_ASKPASS helper dispatch: must execute before flag.Parse or TTY init.
	if askpass.IsHelperProcess() {
		os.Exit(askpass.RunHelper(os.Args[1:]))
	}
	if len(os.Args) >= 3 && os.Args[1] == daemon.SpawnHelperArg {
		if err := daemon.RunSpawnHelper(os.Args[2:]); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	if len(os.Args) >= 2 && os.Args[1] == updater.SwapHelperArg {
		if err := updater.RunSwapHelper(os.Args[2:]); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	updater.EnableSwapHelper()
	code, err := run()
	if err != nil {
		fmt.Fprintln(os.Stderr, "sunbook:", err)
		if code == 0 {
			code = 1
		}
		os.Exit(code)
	}
	if code != 0 {
		os.Exit(code)
	}
}

func run() (int, error) {
	path := flag.String("config", config.Path(), "configuration file")
	checkPlugin := flag.String("check-plugin", "", "validate a local plugin handshake and health response")
	doctor := flag.Bool("doctor", false, "check optional external dependencies")
	noSession := flag.Bool("no-session", false, "do not restore or save workspace session (runs standalone without attaching to background daemons)")
	noDaemon := flag.Bool("no-daemon", false, "run directly in the foreground without background daemon mode")
	listDaemons := flag.Bool("list-daemons", false, "list running background project daemons")
	killDaemon := flag.Bool("kill-daemon", false, "stop the background daemon matching the current or given directory")
	killAllDaemons := flag.Bool("kill-all-daemons", false, "stop all running background daemons")
	force := flag.Bool("force", false, "force stop background daemon(s) even when buffers have unsaved changes, or force reinstall with --update")
	checkUpdate := flag.Bool("check-update", false, "check GitHub Releases for a newer SunBook version")
	selfUpdate := flag.Bool("update", false, "download, verify, and install the latest SunBook release from GitHub")
	updateGHProxy := flag.Bool("gh-proxy", false, "use gh-proxy.com to accelerate release archive downloads (SHA256SUMS requires direct GitHub HTTPS unless a release signing public key is embedded)")
	stopDaemons := flag.Bool("stop-daemons", false, "safely stop idle older background daemons after --update (also retries cleanup when already up to date)")
	showVersion := flag.Bool("version", false, "print version")
	adeMode := flag.Bool("ade", false, "start SunBook in ADE (Agentic Development Environment) mode")
	ideMode := flag.Bool("ide", false, "start SunBook in IDE mode (overrides workspaceMode config)")
	remoteSpec := flag.String("remote", "", "connect to a remote SSH host (ssh://[user@]host[:port][/path] or host[:/path])")

	// Built-in Native Agent headless CLI & standard ACP v1 stdio server flags.
	agentRun := flag.String("agent-run", "", "run SunBook's built-in Native Agent headlessly on a single prompt ("+agentRunExitCodeHelp+")")
	agentMode := flag.String("agent-mode", "", "override Native Agent mode for --agent-run (code|plan|ask|review)")
	agentProvider := flag.String("agent-provider", "", "override Native Agent LLM provider ID for --agent-run")
	agentModel := flag.String("agent-model", "", "override Native Agent model ID for --agent-run")
	agentAutoApprove := flag.Bool("agent-auto-approve", false, "auto-approve tool permissions in --agent-run or --acp-serve mode")
	agentTrustWorkspaceMCP := flag.Bool("agent-trust-workspace-mcp", false, "trust and launch workspace .sunbook/mcp.json / .mcp.json servers during --agent-run")
	agentJSON := flag.Bool("agent-json", false, "emit NDJSON harness events to stdout during --agent-run")
	agentMaxSteps := flag.Int("agent-max-steps", -1, "optional per-turn model/tool step cap for --agent-run (-1 = use config, 0 = unlimited)")
	agentMaxCost := flag.Float64("agent-max-cost", -1, "optional estimated USD budget for --agent-run (-1 = use config, 0 = unlimited)")
	agentTimeout := flag.Duration("agent-timeout", 0, "optional wall-clock timeout for --agent-run, e.g. 30m (0 = none)")
	acpServe := flag.Bool("acp-serve", false, "expose SunBook's built-in Native Agent as a standard ACP v1 stdio server")

	// Remote headless server flags (invoked automatically by Remote-SSH bootstrap).
	serverMode := flag.Bool("server", false, "run headless remote SunBook server daemon")
	serverAttach := flag.Bool("server-attach", false, "bridge stdin/stdout to a running remote SunBook server socket")
	serverPing := flag.Bool("server-ping", false, "check health of a running remote SunBook server socket")
	serverIDFlag := flag.Bool("server-id", false, "print server protocol compatibility build ID")
	serverSocket := flag.String("socket", "", "Unix socket path for --server / --server-attach / --server-ping")
	serverTokenFile := flag.String("token-file", "", "token file path for --server")
	serverPIDFile := flag.String("pid-file", "", "PID file path for --server")
	serverIdleTimeout := flag.Duration("idle-timeout", 30*time.Minute, "idle shutdown duration for --server")

	// Internal flags used when launching the detached daemon server process.
	daemonServe := flag.Bool("daemon-serve", false, "")
	daemonID := flag.String("daemon-id", "", "")
	daemonSock := flag.String("daemon-sock", "", "")
	daemonMeta := flag.String("daemon-meta", "", "")
	daemonReadyFD := flag.Int("daemon-ready-fd", -1, "")

	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "Usage: sunbook [options] [file|directory|ssh://[user@]host[:port][/path]]")
		flag.VisitAll(func(f *flag.Flag) {
			if strings.HasPrefix(f.Name, "daemon-") {
				return
			}
			s := fmt.Sprintf("  -%s", f.Name)
			name, usage := flag.UnquoteUsage(f)
			if name != "" {
				s += " " + name
			}
			if len(s) <= 4 {
				s += "\t"
			} else {
				s += "\n    \t"
			}
			s += usage
			if f.DefValue != "" && f.DefValue != "false" && f.DefValue != "0" {
				s += fmt.Sprintf(" (default %q)", f.DefValue)
			}
			fmt.Fprintln(os.Stderr, s)
		})
	}
	flag.Parse()

	binfo := computeBuildInfo()
	ui.SetBuildInfo(binfo)

	if *showVersion {
		fmt.Println("SunBook", version)
		return 0, nil
	}
	if *serverIDFlag {
		fmt.Println(binfo.ServerBuildID)
		return 0, nil
	}
	if *serverMode {
		return 0, server.Run(server.Options{
			SocketPath:  *serverSocket,
			TokenFile:   *serverTokenFile,
			PIDFile:     *serverPIDFile,
			Version:     binfo.Version,
			BuildID:     binfo.ServerBuildID,
			IdleTimeout: *serverIdleTimeout,
		})
	}
	if *serverAttach {
		return 0, server.Attach(*serverSocket)
	}
	if *serverPing {
		return 0, server.Ping(*serverSocket)
	}

	if *adeMode && *ideMode {
		err := errors.New("--ade and --ide cannot be used together")
		if *daemonServe {
			daemon.SignalReady(*daemonReadyFD, err)
		}
		return 1, err
	}
	startupMode := ""
	if *adeMode {
		startupMode = config.WorkspaceModeADE
	} else if *ideMode {
		startupMode = config.WorkspaceModeIDE
	}

	if flag.NArg() > 1 {
		err := fmt.Errorf("expected at most one file, directory, or ssh:// target")
		if *daemonServe {
			daemon.SignalReady(*daemonReadyFD, err)
		}
		return 1, err
	}

	cfgPath, err := filepath.Abs(*path)
	if err != nil {
		cfgPath = *path
	}

	if *daemonServe {
		return 0, runDaemonServer(cfgPath, *noSession, startupMode, *daemonID, *daemonSock, *daemonMeta, *daemonReadyFD, flag.Arg(0))
	}
	if *checkPlugin != "" {
		dir, err := filepath.Abs(*checkPlugin)
		if err != nil {
			return 1, err
		}
		if err = plugin.Check(context.Background(), dir); err != nil {
			return 1, err
		}
		fmt.Println("Plugin API v1 handshake and health check passed")
		return 0, nil
	}
	if *listDaemons {
		return 0, runListDaemons(cfgPath)
	}
	if *killDaemon {
		return 0, runKillDaemon(cfgPath, flag.Arg(0), *force)
	}
	if *killAllDaemons {
		return 0, runKillAllDaemons(cfgPath, *force)
	}

	cfg, err := config.Load(cfgPath)
	if err != nil {
		return 1, err
	}
	if *noSession {
		cfg.RestoreSession = false
	}
	if *acpServe {
		return 0, runACPServerCLI(cfg, *agentAutoApprove)
	}
	if strings.TrimSpace(*agentRun) != "" {
		return runNativeAgentCLI(cfg, agentCLIOptions{
			Prompt:            *agentRun,
			Mode:              *agentMode,
			ProviderID:        *agentProvider,
			Model:             *agentModel,
			AutoApprove:       *agentAutoApprove,
			TrustWorkspaceMCP: *agentTrustWorkspaceMCP,
			JSONOutput:        *agentJSON,
			MaxSteps:          *agentMaxSteps,
			MaxCostUSD:        *agentMaxCost,
			Timeout:           *agentTimeout,
			Workspace:         flag.Arg(0),
		})
	}
	if *doctor {
		cwd, _ := os.Getwd()
		if flag.NArg() == 1 {
			if abs, err := filepath.Abs(flag.Arg(0)); err == nil {
				if st, err := os.Stat(abs); err == nil {
					if st.IsDir() {
						cwd = abs
					} else {
						cwd = filepath.Dir(abs)
					}
				}
			}
		}
		trusted := config.IsLocalFolderTrusted(cfg.TrustedFolders, cwd)
		fmt.Print(config.DoctorWithOptions(cfg, config.DoctorOptions{
			WorkspaceRoot: cwd,
			Trusted:       trusted,
		}))
		fmt.Println("Config:", *path)
		return 0, nil
	}
	if *checkUpdate && *selfUpdate {
		return 1, errors.New("--check-update and --update cannot be used together")
	}
	if *checkUpdate {
		if flag.NArg() > 0 {
			return 1, errors.New("--check-update does not accept positional arguments")
		}
		return 0, runCheckUpdate(context.Background(), os.Stdout, cfg, binfo, *updateGHProxy, nil)
	}
	if *selfUpdate {
		if flag.NArg() > 0 {
			return 1, errors.New("--update does not accept positional arguments")
		}
		return 0, runSelfUpdate(context.Background(), os.Stdout, os.Stderr, cfgPath, cfg, binfo, cliUpdateOptions{
			ForceGHProxy:   *updateGHProxy,
			ForceReinstall: *force,
			StopDaemons:    *stopDaemons,
		})
	}

	rawRemote := strings.TrimSpace(*remoteSpec)
	posArg := flag.Arg(0)
	if rawRemote == "" && strings.HasPrefix(posArg, "ssh://") {
		rawRemote = posArg
		posArg = ""
	}
	var remoteTarget *sshcfg.Target
	if rawRemote != "" {
		t, err := sshcfg.ParseTarget(rawRemote)
		if err != nil {
			return 1, err
		}
		if posArg != "" && t.Path == "" {
			t.Path = posArg
		}
		remoteTarget = &t
	}

	if remoteTarget != nil || *noDaemon || *noSession || !daemon.Supported() {
		return 0, runStandalone(cfg, posArg, remoteTarget, startupMode)
	}
	return runWithDaemon(cfgPath, posArg, startupMode)
}

func runStandalone(cfg config.Config, target string, remoteTarget *sshcfg.Target, startupMode string) error {
	tty, err := tcell.NewDevTty()
	if err != nil {
		return err
	}
	inputTTY := terminal.NewInputTty(tty, os.Getenv("TERM"))
	colorTTY := terminal.NewColorTty(inputTTY)
	screen, err := tcell.NewTerminfoScreenFromTty(colorTTY)
	if err != nil {
		_ = tty.Close()
		return err
	}
	if err = screen.Init(); err != nil {
		_ = tty.Close()
		return err
	}
	defer screen.Fini()
	colorTTY.RequestColors()

	var app *ui.App
	if remoteTarget != nil {
		app, err = ui.NewRemote(screen, cfg, *remoteTarget)
	} else {
		app, err = ui.New(screen, cfg, target)
	}
	if err != nil {
		return err
	}
	app.ApplyStartupWorkspaceMode(startupMode)
	if daemon.Supported() && cfg.FilePath != "" {
		cfgPath := cfg.FilePath
		app.SetConfigChangeNotifier(func(ctx context.Context) {
			daemon.NotifyConfigChanged(ctx, cfgPath, "")
		})
		app.SetDaemonController(
			func() ([]ui.DaemonInfo, error) { return listUIDaemons(cfgPath) },
			func(targetID string, force bool) error { return killUIDaemon(cfgPath, targetID, force) },
			func(targetID string) error { return stopIdleUIDaemon(cfgPath, targetID) },
		)
	}
	return app.Run()
}

func runWithDaemon(cfgPath string, targetArg string, startupMode string) (int, error) {
	// Validate TTY availability before spawning a background daemon.
	devTty, err := tcell.NewDevTty()
	if err != nil {
		return 1, err
	}
	targetDir, targetFile, err := daemon.ResolveTarget(targetArg)
	if err != nil {
		_ = devTty.Close()
		return 1, err
	}
	runtimeDir, err := daemon.RuntimeDir(cfgPath)
	if err != nil {
		_ = devTty.Close()
		return 1, err
	}

	var notice daemon.DetachPayload
	var attachErr error
	for attempt := range 2 {
		var sockPath string
		var matchedExisting bool
		err = daemon.WithRegistryLock(runtimeDir, func() error {
			list, listErr := daemon.ListInDir(runtimeDir)
			if listErr != nil {
				return listErr
			}
			if match, ok := daemon.FindBestMatch(list, targetDir); ok {
				sockPath = match.SocketPath
				matchedExisting = true
				return nil
			}
			id, idErr := daemon.GenerateID()
			if idErr != nil {
				return idErr
			}
			sockPath = filepath.Join(runtimeDir, id+".sock")
			metaPath := filepath.Join(runtimeDir, id+".json")
			exe, exeErr := os.Executable()
			if exeErr != nil {
				return exeErr
			}
			spawnArgs := []string{
				"--daemon-serve",
				"--daemon-id", id,
				"--daemon-sock", sockPath,
				"--daemon-meta", metaPath,
				"--config", cfgPath,
			}
			if startupMode == config.WorkspaceModeADE {
				spawnArgs = append(spawnArgs, "--ade")
			} else if startupMode == config.WorkspaceModeIDE {
				spawnArgs = append(spawnArgs, "--ide")
			}
			if targetFile != "" {
				spawnArgs = append(spawnArgs, targetFile)
			} else {
				spawnArgs = append(spawnArgs, targetDir)
			}
			return daemon.SpawnAndWait(exe, spawnArgs, 8*time.Second)
		})
		if err != nil {
			_ = devTty.Close()
			return 1, err
		}

		notice, attachErr = daemon.AttachWithOptions(sockPath, targetDir, targetFile, devTty, daemon.AttachOptions{
			WorkspaceMode: startupMode,
		})
		if attachErr == nil {
			break
		}
		// Retry once if an existing daemon exited or started shutting down between lock release and dial.
		if attempt == 0 && matchedExisting && (errors.Is(attachErr, syscall.ECONNREFUSED) || errors.Is(attachErr, syscall.ECONNRESET) || os.IsNotExist(attachErr) || strings.Contains(attachErr.Error(), "shutting down")) {
			continue
		}
		break
	}

	if notice.Message != "" {
		fmt.Fprintln(os.Stderr, notice.Message)
	}
	if attachErr != nil {
		return 1, attachErr
	}
	return notice.ExitCode, nil
}

func runDaemonServer(cfgPath string, noSession bool, startupMode string, id, sockPath, metaPath string, readyFD int, targetArg string) error {
	daemon.IgnoreSIGHUP()
	if id == "" || sockPath == "" || metaPath == "" {
		err := errors.New("missing internal daemon arguments")
		daemon.SignalReady(readyFD, err)
		return err
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		daemon.SignalReady(readyFD, err)
		return err
	}
	if noSession {
		cfg.RestoreSession = false
	}

	uiAttachCh := make(chan ui.AttachEvent, 4)
	uiReloadConfigCh := make(chan struct{}, 1)
	uiShutdownCh := make(chan struct{})
	var srvMu sync.RWMutex
	var srv *daemon.Server

	host := &ui.DaemonHost{
		SelfID:         id,
		AttachCh:       uiAttachCh,
		ReloadConfigCh: uiReloadConfigCh,
		ShutdownCh:     uiShutdownCh,
		NotifyConfigChanged: func(ctx context.Context) {
			daemon.NotifyConfigChanged(ctx, cfgPath, id)
		},
		OnStateChange: func(snap ui.DaemonSnapshot) {
			srvMu.RLock()
			s := srv
			srvMu.RUnlock()
			if s == nil {
				return
			}
			s.UpdateState(daemon.StateSnapshot{
				Root:               snap.Root,
				Attached:           snap.Attached,
				OpenDocs:           snap.OpenDocs,
				DirtyDocs:          snap.DirtyDocs,
				Terminals:          snap.Terminals,
				ForwardedPorts:     snap.ForwardedPorts,
				ActiveAgents:       snap.ActiveAgents,
				PendingPermissions: snap.PendingPermissions,
				PendingReviews:     snap.PendingReviews,
				WorkspaceMode:      snap.WorkspaceMode,
				ActiveLanes:        snap.ActiveLanes,
				RunningLanes:       snap.RunningLanes,
			})
		},
		OnShutdownBegin: func() {
			srvMu.RLock()
			s := srv
			srvMu.RUnlock()
			if s != nil {
				s.BeginShutdown()
			}
		},
		ListDaemons: func() ([]ui.DaemonInfo, error) {
			return listUIDaemons(cfgPath)
		},
		KillDaemon: func(targetID string, force bool) error {
			return killUIDaemon(cfgPath, targetID, force)
		},
		StopIdleDaemon: func(targetID string) error {
			return stopIdleUIDaemon(cfgPath, targetID)
		},
	}

	app, err := ui.NewDaemon(cfg, targetArg, host)
	if err != nil {
		daemon.SignalReady(readyFD, err)
		return err
	}

	server, err := daemon.NewServer(id, sockPath, metaPath, cfgPath, version, app.Root())
	if err != nil {
		app.Close()
		daemon.SignalReady(readyFD, err)
		return err
	}
	defer server.Close()

	srvMu.Lock()
	srv = server
	srvMu.Unlock()

	app.ApplyStartupWorkspaceMode(startupMode)

	server.SetShutdownHandlerWithOptions(func(force, idleOnly bool, timeout time.Duration) error {
		err := app.RequestDaemonShutdownWithOptions(force, idleOnly, timeout)
		if err == nil {
			return nil
		}
		var ue *ui.DaemonUnsavedError
		if errors.As(err, &ue) {
			return &daemon.UnsavedChangesError{
				Root:      ue.Root,
				DirtyDocs: ue.DirtyDocs,
				Message:   ue.Error(),
			}
		}
		var busy *ui.DaemonBusyError
		if errors.As(err, &busy) {
			return &daemon.ShutdownRefusedError{Message: busy.Error()}
		}
		var inProg *ui.DaemonShutdownInProgressError
		if errors.As(err, &inProg) {
			return &daemon.ShutdownInProgressError{Message: inProg.Error()}
		}
		var timedOut *ui.DaemonShutdownTimeoutError
		if errors.As(err, &timedOut) {
			return &daemon.ShutdownTimeoutError{Message: timedOut.Error()}
		}
		return err
	})

	server.Start(10 * time.Second)
	bridgeDone := make(chan struct{})
	go func() {
		defer close(bridgeDone)
		defer close(uiShutdownCh)
		for {
			select {
			case <-server.ShutdownCh():
				return
			case <-server.ReloadCh():
				select {
				case uiReloadConfigCh <- struct{}{}:
				default:
				}
			case ac := <-server.AttachCh():
				ev := ui.AttachEvent{
					Screen:        ac.Screen,
					RequestColors: ac.ColorTTY.RequestColors,
					Handle:        ac.RemoteTTY,
					TargetDir:     ac.TargetDir,
					TargetFile:    ac.TargetFile,
					WorkspaceMode: ac.WorkspaceMode,
					ToolEnv:       ac.ToolEnv,
					Multiplexer:   ac.Multiplexer,
				}
				select {
				case uiAttachCh <- ev:
				case <-server.ShutdownCh():
					ac.RemoteTTY.SetDetachNotice(daemon.DetachShutdown, "SunBook daemon stopped", 0)
					_ = ac.RemoteTTY.SetWriteDeadline(time.Now().Add(200 * time.Millisecond))
					ac.Screen.Fini()
					return
				}
			}
		}
	}()

	daemon.SignalReady(readyFD, nil)
	runErr := app.Run()
	server.Close()
	<-bridgeDone
	for {
		select {
		case ev := <-uiAttachCh:
			if ev.Handle != nil {
				ev.Handle.SetDetachNotice(daemon.DetachShutdown, "SunBook daemon stopped", 0)
				_ = ev.Handle.SetWriteDeadline(time.Now().Add(200 * time.Millisecond))
			}
			if ev.Screen != nil {
				ev.Screen.Fini()
			}
		default:
			return runErr
		}
	}
}

func runListDaemons(cfgPath string) error {
	list, err := daemon.List(cfgPath)
	if err != nil {
		return err
	}
	if len(list) == 0 {
		fmt.Println("No background SunBook daemons running.")
		return nil
	}
	tw := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tPID\tMODE\tSTATE\tDOCS\tTERMS\tPORTS\tLANES\tAGENTS\tROOT")
	for _, info := range list {
		mode := "IDE"
		if info.WorkspaceMode == config.WorkspaceModeADE {
			mode = "ADE"
		}
		state := "background"
		if info.Attached {
			state = "attached"
		}
		docs := fmt.Sprintf("%d", info.OpenDocs)
		if info.DirtyDocs > 0 {
			docs = fmt.Sprintf("%d (%d unsaved)", info.OpenDocs, info.DirtyDocs)
		}
		lanes := fmt.Sprintf("%d", info.ActiveLanes)
		if info.RunningLanes > 0 {
			lanes = fmt.Sprintf("%d (%d running)", info.ActiveLanes, info.RunningLanes)
		}
		agents := fmt.Sprintf("%d", info.ActiveAgents)
		var extra []string
		if info.PendingPermissions > 0 {
			extra = append(extra, fmt.Sprintf("%d perm", info.PendingPermissions))
		}
		if info.PendingReviews > 0 {
			extra = append(extra, fmt.Sprintf("%d review", info.PendingReviews))
		}
		if len(extra) > 0 {
			agents += " (" + strings.Join(extra, ", ") + ")"
		}
		fmt.Fprintf(tw, "%s\t%d\t%s\t%s\t%s\t%d\t%d\t%s\t%s\t%s\n", info.ID, info.PID, mode, state, docs, info.Terminals, info.ForwardedPorts, lanes, agents, info.Root)
	}
	return tw.Flush()
}

func runKillDaemon(cfgPath, targetArg string, force bool) error {
	targetDir, _, err := daemon.ResolveTarget(targetArg)
	if err != nil {
		return err
	}
	list, err := daemon.List(cfgPath)
	if err != nil {
		return err
	}
	match, ok := daemon.FindBestMatch(list, targetDir)
	if !ok {
		return fmt.Errorf("no background daemon running for %s", targetDir)
	}
	if err := daemon.StopDaemon(match, force, 4*time.Second); err != nil {
		return err
	}
	fmt.Printf("Stopped SunBook daemon %s (pid %d) for %s\n", match.ID, match.PID, match.Root)
	return nil
}

func runKillAllDaemons(cfgPath string, force bool) error {
	list, err := daemon.List(cfgPath)
	if err != nil {
		return err
	}
	if len(list) == 0 {
		fmt.Println("No background SunBook daemons running.")
		return nil
	}
	var firstErr error
	for _, info := range list {
		if err := daemon.StopDaemon(info, force, 4*time.Second); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			fmt.Fprintf(os.Stderr, "sunbook: failed to stop %s (%s): %v\n", info.ID, info.Root, err)
			continue
		}
		fmt.Printf("Stopped SunBook daemon %s (pid %d) for %s\n", info.ID, info.PID, info.Root)
	}
	return firstErr
}
