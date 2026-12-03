package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/config"
	"sunbook/internal/plugin"
	"sunbook/internal/remote/askpass"
	"sunbook/internal/remote/server"
	"sunbook/internal/remote/sshcfg"
	"sunbook/internal/terminal"
	"sunbook/internal/ui"
)

var (
	version = "0.4.0"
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
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "sunbook:", err)
		os.Exit(1)
	}
}

func run() error {
	path := flag.String("config", config.Path(), "configuration file")
	checkPlugin := flag.String("check-plugin", "", "validate a local plugin handshake and health response")
	doctor := flag.Bool("doctor", false, "check optional external dependencies")
	noSession := flag.Bool("no-session", false, "do not restore or save workspace session")
	showVersion := flag.Bool("version", false, "print version")
	remoteSpec := flag.String("remote", "", "connect to a remote SSH host (ssh://[user@]host[:port][/path] or host[:/path])")

	// Remote headless server flags (invoked automatically by Remote-SSH bootstrap).
	serverMode := flag.Bool("server", false, "run headless remote SunBook server daemon")
	serverAttach := flag.Bool("server-attach", false, "bridge stdin/stdout to a running remote SunBook server socket")
	serverPing := flag.Bool("server-ping", false, "check health of a running remote SunBook server socket")
	serverIDFlag := flag.Bool("server-id", false, "print server protocol compatibility build ID")
	serverSocket := flag.String("socket", "", "Unix socket path for --server / --server-attach / --server-ping")
	serverTokenFile := flag.String("token-file", "", "token file path for --server")
	serverPIDFile := flag.String("pid-file", "", "PID file path for --server")
	serverIdleTimeout := flag.Duration("idle-timeout", 30*time.Minute, "idle shutdown duration for --server")

	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "Usage: sunbook [options] [file|directory|ssh://[user@]host[:port][/path]]")
		flag.PrintDefaults()
	}
	flag.Parse()

	binfo := computeBuildInfo()
	ui.SetBuildInfo(binfo)

	if *showVersion {
		fmt.Println("SunBook", version)
		return nil
	}
	if *serverIDFlag {
		fmt.Println(binfo.ServerBuildID)
		return nil
	}
	if *serverMode {
		return server.Run(server.Options{
			SocketPath:  *serverSocket,
			TokenFile:   *serverTokenFile,
			PIDFile:     *serverPIDFile,
			Version:     binfo.Version,
			BuildID:     binfo.ServerBuildID,
			IdleTimeout: *serverIdleTimeout,
		})
	}
	if *serverAttach {
		return server.Attach(*serverSocket)
	}
	if *serverPing {
		return server.Ping(*serverSocket)
	}

	if flag.NArg() > 1 {
		return fmt.Errorf("expected at most one file, directory, or ssh:// target")
	}
	if *checkPlugin != "" {
		dir, err := filepath.Abs(*checkPlugin)
		if err != nil {
			return err
		}
		if err = plugin.Check(context.Background(), dir); err != nil {
			return err
		}
		fmt.Println("Plugin API v1 handshake and health check passed")
		return nil
	}
	cfg, err := config.Load(*path)
	if err != nil {
		return err
	}
	if *noSession {
		cfg.RestoreSession = false
	}
	if *doctor {
		fmt.Print(config.Doctor(cfg))
		fmt.Println("Config:", *path)
		return nil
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
			return err
		}
		if posArg != "" && t.Path == "" {
			t.Path = posArg
		}
		remoteTarget = &t
	}

	tty, err := tcell.NewDevTty()
	if err != nil {
		return err
	}
	colorTTY := terminal.NewColorTty(tty)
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
		app, err = ui.New(screen, cfg, posArg)
	}
	if err != nil {
		return err
	}
	return app.Run()
}
