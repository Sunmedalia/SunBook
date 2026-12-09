package ui

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/config"
	"sunbook/internal/terminal"
	"sunbook/internal/updater"
)

func makeUIReleaseArchive(t *testing.T, goos string, payload []byte) ([]byte, string) {
	t.Helper()
	magic := []byte{0x7f, 'E', 'L', 'F'}
	if goos == "darwin" {
		magic = []byte{0xcf, 0xfa, 0xed, 0xfe}
	}
	full := append(magic, payload...)
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "sunbook", Typeflag: tar.TypeReg, Mode: 0755, Size: int64(len(full))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(full); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(buf.Bytes())
	return buf.Bytes(), hex.EncodeToString(sum[:])
}

func TestAppUpdaterSettingsEntryAndTwoPaneModal(t *testing.T) {
	prevBuild := currentBuildInfo
	SetBuildInfo(BuildInfo{Version: "0.5.5", RawBuildID: "release", ReleaseVersion: "0.5.5"})
	t.Cleanup(func() { SetBuildInfo(prevBuild) })

	root := t.TempDir()
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	a, _ := testAppAt(t, root, cfgPath)

	binPath := filepath.Join(t.TempDir(), "sunbook")
	if err := os.WriteFile(binPath, []byte("old-0.5.5"), 0755); err != nil {
		t.Fatal(err)
	}
	_, hash := makeUIReleaseArchive(t, "linux", []byte("new-0.5.6"))
	sums := fmt.Sprintf("%s  sunbook_0.5.6_linux_amd64.tar.gz\n", hash)
	notes := "### Highlights\n\n- Built-in online self-updater with gh-proxy fallback."

	a.updater.goos = "linux"
	a.updater.goarch = "amd64"
	a.updater.execPath = binPath
	a.updater.httpClient = &http.Client{
		Transport: uiStoreRoundTrip(func(r *http.Request) (*http.Response, error) {
			switch r.URL.String() {
			case updater.DefaultRepoURL + "/releases/latest/download/SHA256SUMS":
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(sums)), Header: make(http.Header), Request: r}, nil
			case "https://raw.githubusercontent.com/Sunmedalia/SunBook/v0.5.6/docs/releases/v0.5.6.md":
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(notes)), Header: make(http.Header), Request: r}, nil
			default:
				return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header), Request: r}, nil
			}
		}),
	}

	// Open Settings tab and verify Check for Updates entry is appended after PR #40's
	// Markdown Preview Sync Scroll while keeping indices 0..5 intact.
	a.settings()
	if !a.settingsTabActive() {
		t.Fatal("failed to open Settings tab")
	}
	if a.settingsTab.AllEntries[0].Label != "Theme…" || a.settingsTab.AllEntries[5].Label != "Word Wrap…" {
		t.Fatalf("Settings 0..5 altered: %+v", a.settingsTab.AllEntries)
	}
	last := a.settingsTab.AllEntries[len(a.settingsTab.AllEntries)-1]
	if last.Label != "Check for Updates…" {
		t.Fatalf("expected Check for Updates… at end of Settings, got %q", last.Label)
	}
	prev := a.settingsTab.AllEntries[len(a.settingsTab.AllEntries)-2]
	if prev.Label != "Markdown Preview Sync Scroll" {
		t.Fatalf("expected Markdown Preview Sync Scroll immediately before Check for Updates…, got %q", prev.Label)
	}
	last.OnOpen()

	if !drainUpdates(a, 2*time.Second, func() bool { return !a.updater.loading && a.updater.releaseFresh && a.updater.release != nil }) {
		t.Fatal("timed out waiting for async update check")
	}
	a.draw()
	if a.modal == nil || a.modal.appUpdate() == nil || a.modal.appUpdate().DetailRect.W == 0 {
		t.Fatalf("expected two-pane SunBook Update modal on 110x32 screen, got %+v", a.modal)
	}
	dump := fullScreenDump(a)
	for _, want := range []string{"SunBook Update", "SunBook Online Update", "v0.5.6", "Update available", "Direct GitHub", "Release Notes (v0.5.6)", "Proxy: Auto", "Refresh"} {
		if !strings.Contains(dump, want) {
			t.Fatalf("update modal missing %q:\n%s", want, dump)
		}
	}
}

func TestAppUpdaterUntrustedProxyBlocksInstallAndSignedProxySucceeds(t *testing.T) {
	prevBuild := currentBuildInfo
	SetBuildInfo(BuildInfo{Version: "0.5.5", RawBuildID: "release", ReleaseVersion: "0.5.5"})
	t.Cleanup(func() { SetBuildInfo(prevBuild) })

	root := t.TempDir()
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	a, _ := testAppAt(t, root, cfgPath)

	binPath := filepath.Join(t.TempDir(), "sunbook")
	if err := os.WriteFile(binPath, []byte("old-0.5.5"), 0755); err != nil {
		t.Fatal(err)
	}
	archive, hash := makeUIReleaseArchive(t, "linux", []byte("signed-0.5.6"))
	sums := fmt.Sprintf("%s  sunbook_0.5.6_linux_amd64.tar.gz\n", hash)

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sig, err := updater.SignManifest(priv, []byte(sums))
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var seenURLs []string
	a.updater.goos = "linux"
	a.updater.goarch = "amd64"
	a.updater.execPath = binPath
	a.updater.verifyFn = func(context.Context, string, string) error { return nil }
	a.updater.httpClient = &http.Client{
		Transport: uiStoreRoundTrip(func(r *http.Request) (*http.Response, error) {
			u := r.URL.String()
			mu.Lock()
			seenURLs = append(seenURLs, u)
			mu.Unlock()
			if !strings.HasPrefix(u, updater.GHProxyPrefix) {
				return nil, errors.New("dial tcp: timeout")
			}
			switch {
			case strings.HasSuffix(u, "SHA256SUMS"):
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(sums)), Header: make(http.Header), Request: r}, nil
			case strings.HasSuffix(u, "SHA256SUMS.sig"):
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(sig)), Header: make(http.Header), Request: r}, nil
			case strings.HasSuffix(u, "sunbook_0.5.6_linux_amd64.tar.gz"):
				return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(archive)), ContentLength: int64(len(archive)), Header: make(http.Header), Request: r}, nil
			default:
				return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header), Request: r}, nil
			}
		}),
	}

	// 1. Without a pinned release public key, fallback proxy manifest is marked untrusted
	// and all install entry points (list item, Ctrl+D, Apply button) are blocked.
	a.execute("app.checkUpdate")
	if !drainUpdates(a, 2*time.Second, func() bool { return !a.updater.loading && a.updater.releaseFresh && a.updater.release != nil }) {
		t.Fatal("timed out waiting for fallback update check")
	}
	if a.updater.release.Route != updater.RouteGHProxyFallback || a.updater.release.ChecksumTrusted {
		t.Fatalf("expected untrusted fallback release, got %+v", a.updater.release)
	}
	for _, it := range a.modal.Items {
		if strings.HasPrefix(it.Label, "Update to") || strings.HasPrefix(it.Label, "Install official") {
			t.Fatalf("untrusted proxy release must not expose install item: %+v", it)
		}
	}
	a.draw()
	dump := fullScreenDump(a)
	for _, want := range []string{"gh-proxy.com (fallback)", "Unverified"} {
		if !strings.Contains(dump, want) {
			t.Fatalf("expected %q in untrusted modal:\n%s", want, dump)
		}
	}
	a.key(tcell.NewEventKey(tcell.KeyRune, "d", tcell.ModCtrl))
	if a.updater.applying {
		t.Fatal("Ctrl+D must not start apply on untrusted proxy manifest")
	}

	// 2. With a pinned release public key + Ctrl+G explicit gh-proxy, signature
	// verification succeeds, updateUseGHProxy persists, and requests stay on gh-proxy.
	a.updater.pubKey = pub
	mu.Lock()
	seenURLs = nil
	mu.Unlock()
	a.key(tcell.NewEventKey(tcell.KeyRune, "g", tcell.ModCtrl))
	if !drainUpdates(a, 2*time.Second, func() bool {
		return !a.updater.loading && a.updater.releaseFresh && a.updater.release != nil && a.updater.release.Route == updater.RouteGHProxy && a.updater.release.SignatureVerified
	}) {
		t.Fatalf("timed out waiting for signed gh-proxy reload; release=%+v err=%q", a.updater.release, a.updater.errMsg)
	}
	cfgLoaded, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("config.Load failed: %v", err)
	}
	if cfgLoaded.UpdateUseGHProxy == nil || !*cfgLoaded.UpdateUseGHProxy || !cfgLoaded.EffectiveUpdateUseGHProxy() {
		t.Fatalf("updateUseGHProxy not persisted: %+v", cfgLoaded.UpdateUseGHProxy)
	}
	if cfgLoaded.PluginUseGHProxy {
		t.Fatal("toggling update proxy should not mutate pluginUseGHProxy")
	}
	mu.Lock()
	snapshotURLs := append([]string(nil), seenURLs...)
	mu.Unlock()
	for _, u := range snapshotURLs {
		if !strings.HasPrefix(u, updater.GHProxyPrefix) {
			t.Fatalf("signed explicit gh-proxy mode hit direct URL: %s", u)
		}
	}
}

func TestAppUpdaterRefreshAndErrorDisableStaleInstall(t *testing.T) {
	prevBuild := currentBuildInfo
	SetBuildInfo(BuildInfo{Version: "0.5.5", RawBuildID: "release", ReleaseVersion: "0.5.5"})
	t.Cleanup(func() { SetBuildInfo(prevBuild) })

	root := t.TempDir()
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	a, _ := testAppAt(t, root, cfgPath)

	binPath := filepath.Join(t.TempDir(), "sunbook")
	if err := os.WriteFile(binPath, []byte("old-0.5.5"), 0755); err != nil {
		t.Fatal(err)
	}
	_, hash := makeUIReleaseArchive(t, "linux", []byte("new-0.5.6"))
	sums := fmt.Sprintf("%s  sunbook_0.5.6_linux_amd64.tar.gz\n", hash)

	var mu sync.Mutex
	mode := "ok" // "ok" -> "block" -> "404"
	blockStarted := make(chan struct{})
	releaseBlock := make(chan struct{})
	archiveRequested := false

	a.updater.goos = "linux"
	a.updater.goarch = "amd64"
	a.updater.execPath = binPath
	a.updater.httpClient = &http.Client{
		Transport: uiStoreRoundTrip(func(r *http.Request) (*http.Response, error) {
			if strings.HasSuffix(r.URL.String(), ".tar.gz") {
				mu.Lock()
				archiveRequested = true
				mu.Unlock()
				return &http.Response{StatusCode: 500, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header), Request: r}, nil
			}
			if !strings.HasSuffix(r.URL.String(), "SHA256SUMS") {
				return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header), Request: r}, nil
			}
			mu.Lock()
			curMode := mode
			mu.Unlock()
			switch curMode {
			case "ok":
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(sums)), Header: make(http.Header), Request: r}, nil
			case "block":
				close(blockStarted)
				select {
				case <-releaseBlock:
				case <-r.Context().Done():
					return nil, r.Context().Err()
				}
				return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header), Request: r}, nil
			default:
				return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header), Request: r}, nil
			}
		}),
	}

	// 1. Initial successful check enables install.
	a.openAppUpdater()
	if !drainUpdates(a, 2*time.Second, func() bool { return !a.updater.loading && a.updater.releaseFresh }) {
		t.Fatal("initial update check did not settle")
	}
	if !a.canInstallCurrentRelease() {
		t.Fatal("expected initial trusted release to be installable")
	}

	// 2. Start refresh that blocks in-flight; stale install option must be removed and blocked.
	mu.Lock()
	mode = "block"
	mu.Unlock()
	a.key(tcell.NewEventKey(tcell.KeyRune, "r", tcell.ModCtrl))
	<-blockStarted

	if a.canInstallCurrentRelease() {
		t.Fatal("canInstallCurrentRelease must be false during refresh")
	}
	for _, it := range a.modal.Items {
		if strings.HasPrefix(it.Label, "Update to") || strings.HasPrefix(it.Label, "Install official") {
			t.Fatalf("refreshing modal must not expose stale install item: %+v", it)
		}
	}
	a.key(tcell.NewEventKey(tcell.KeyRune, "d", tcell.ModCtrl))
	a.applyAppUpdate(false)
	if a.updater.applying {
		t.Fatal("must not start apply while refresh is in progress")
	}

	// 3. Let refresh fail with 404; stale install option must stay disabled.
	close(releaseBlock)
	if !drainUpdates(a, 2*time.Second, func() bool { return !a.updater.loading && a.updater.errMsg != "" }) {
		t.Fatal("expected failed refresh to settle")
	}
	if a.canInstallCurrentRelease() {
		t.Fatal("canInstallCurrentRelease must remain false after failed refresh")
	}
	for _, it := range a.modal.Items {
		if strings.HasPrefix(it.Label, "Update to") || strings.HasPrefix(it.Label, "Install official") {
			t.Fatalf("failed refresh modal must not expose stale install item: %+v", it)
		}
	}
	a.key(tcell.NewEventKey(tcell.KeyRune, "d", tcell.ModCtrl))
	a.applyAppUpdate(false)
	mu.Lock()
	gotArchiveReq := archiveRequested
	mu.Unlock()
	if a.updater.applying || gotArchiveReq {
		t.Fatal("must not download or apply stale release after failed refresh")
	}
}

func TestAppUpdaterApplyReplacesBinaryAndStopsOnlyIdleOlderDaemons(t *testing.T) {
	prevBuild := currentBuildInfo
	SetBuildInfo(BuildInfo{Version: "0.5.5", RawBuildID: "release", ReleaseVersion: "0.5.5"})
	t.Cleanup(func() { SetBuildInfo(prevBuild) })

	root := t.TempDir()
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	a, _ := testAppAt(t, root, cfgPath)

	binPath := filepath.Join(t.TempDir(), "sunbook")
	if err := os.WriteFile(binPath, []byte("old-0.5.5"), 0755); err != nil {
		t.Fatal(err)
	}
	archive, hash := makeUIReleaseArchive(t, "linux", []byte("updated-0.5.6-bytes"))
	sums := fmt.Sprintf("%s  sunbook_0.5.6_linux_amd64.tar.gz\n", hash)

	a.updater.goos = "linux"
	a.updater.goarch = "amd64"
	a.updater.execPath = binPath
	a.updater.verifyFn = func(context.Context, string, string) error { return nil }
	a.updater.httpClient = &http.Client{
		Transport: uiStoreRoundTrip(func(r *http.Request) (*http.Response, error) {
			switch r.URL.String() {
			case updater.DefaultRepoURL + "/releases/latest/download/SHA256SUMS":
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(sums)), Header: make(http.Header), Request: r}, nil
			case updater.DefaultRepoURL + "/releases/download/v0.5.6/sunbook_0.5.6_linux_amd64.tar.gz":
				return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(archive)), ContentLength: int64(len(archive)), Header: make(http.Header), Request: r}, nil
			default:
				return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header), Request: r}, nil
			}
		}),
	}

	remaining := []DaemonInfo{
		{ID: "self", PID: 100, Root: root, Version: "0.5.5", Attached: true, SafeShutdown: true, IdleShutdown: true},
		{ID: "old-idle", PID: 101, Root: "/proj/old-idle", Version: "0.5.5", Attached: false, OpenDocs: 1, DirtyDocs: 0, Terminals: 0, SafeShutdown: true, IdleShutdown: true},
		{ID: "old-attached", PID: 102, Root: "/proj/old-attached", Version: "0.5.5", Attached: true, OpenDocs: 1, DirtyDocs: 0, Terminals: 0, SafeShutdown: true, IdleShutdown: true},
		{ID: "old-term", PID: 103, Root: "/proj/old-term", Version: "0.5.5", Attached: false, OpenDocs: 1, DirtyDocs: 0, Terminals: 1, SafeShutdown: true, IdleShutdown: true},
		{ID: "old-dirty", PID: 104, Root: "/proj/old-dirty", Version: "0.5.5", Attached: false, OpenDocs: 1, DirtyDocs: 1, Terminals: 0, SafeShutdown: true, IdleShutdown: true},
		{ID: "old-legacy", PID: 106, Root: "/proj/old-legacy", Version: "0.5.5", Attached: false, OpenDocs: 1, DirtyDocs: 0, Terminals: 0, SafeShutdown: true, IdleShutdown: false},
		{ID: "new-idle", PID: 105, Root: "/proj/new-idle", Version: "0.5.6", Attached: false, OpenDocs: 1, DirtyDocs: 0, Terminals: 0, SafeShutdown: true, IdleShutdown: true},
	}
	var stopped []string
	a.daemon = &DaemonHost{
		SelfID: "self",
		ListDaemons: func() ([]DaemonInfo, error) {
			return append([]DaemonInfo(nil), remaining...), nil
		},
		StopIdleDaemon: func(id string) error {
			for i, d := range remaining {
				if d.ID == id {
					stopped = append(stopped, id)
					remaining = append(remaining[:i], remaining[i+1:]...)
					return nil
				}
			}
			return errors.New("not found")
		},
	}

	a.openAppUpdater()
	if !drainUpdates(a, 2*time.Second, func() bool { return !a.updater.loading && a.updater.releaseFresh }) {
		t.Fatal("timed out waiting for check")
	}

	// Trigger update via Ctrl+D.
	a.key(tcell.NewEventKey(tcell.KeyRune, "d", tcell.ModCtrl))
	if !drainUpdates(a, 3*time.Second, func() bool { return !a.updater.applying && a.updater.applied != nil }) {
		t.Fatalf("timed out waiting for update apply; err=%q", a.updater.errMsg)
	}
	gotBin, err := os.ReadFile(binPath)
	if err != nil || !bytes.Contains(gotBin, []byte("updated-0.5.6-bytes")) {
		t.Fatalf("binary not updated on disk: err=%v len=%d", err, len(gotBin))
	}
	if summary := a.appUpdateSummary(); !strings.Contains(summary, "Updated to v0.5.6") {
		t.Fatalf("unexpected Settings summary after update: %q", summary)
	}

	// Only 1 of the 5 other older daemons is truly idle with IdleShutdown; new-idle (0.5.6) is ignored.
	if got := len(a.otherOlderDaemons()); got != 5 {
		t.Fatalf("otherOlderDaemons = %d, want 5", got)
	}
	if got := len(a.otherIdleOlderDaemons()); got != 1 {
		t.Fatalf("otherIdleOlderDaemons = %d, want 1", got)
	}

	a.draw()
	dump := fullScreenDump(a)
	for _, want := range []string{"Updated to v0.5.6", "Quit completely now", "Stop idle daemons (1)", "Manage Daemons…", "Quit Now", "Stop Idle Daemons"} {
		if !strings.Contains(dump, want) {
			t.Fatalf("post-update modal missing %q:\n%s", want, dump)
		}
	}

	var stopItem *item
	for i := range a.modal.Items {
		if strings.HasPrefix(a.modal.Items[i].Label, "Stop idle daemons") {
			stopItem = &a.modal.Items[i]
			break
		}
	}
	if stopItem == nil || stopItem.Action == nil {
		t.Fatal("missing Stop idle daemons action")
	}
	stopItem.Action()
	if !drainUpdates(a, 2*time.Second, func() bool { return len(a.otherIdleOlderDaemons()) == 0 }) {
		t.Fatalf("timed out waiting for safe idle daemon stop; remaining=%+v", a.otherIdleOlderDaemons())
	}
	if len(stopped) != 1 || stopped[0] != "old-idle" {
		t.Fatalf("stopped = %v, want [old-idle]", stopped)
	}
	if len(a.otherOlderDaemons()) != 4 {
		t.Fatalf("expected 4 active/legacy/dirty older daemons to remain, got %+v", a.otherOlderDaemons())
	}
}

func TestRequestDaemonShutdownWithOptionsIdleOnly(t *testing.T) {
	a, _ := testApp(t)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case fn := <-a.updates:
				fn()
			case <-a.ctx.Done():
				return
			}
		}
	}()
	runOnLoop := func(fn func()) {
		ch := make(chan struct{})
		a.updates <- func() {
			fn()
			close(ch)
		}
		<-ch
	}
	stopLoop := func() {
		a.cancel()
		<-done
	}
	stopped := false
	t.Cleanup(func() {
		if !stopped {
			stopLoop()
		}
	})

	// 1. Refuse when attached (even with 0 dirty docs and 0 terminals).
	runOnLoop(func() { a.attached = true })
	err := a.RequestDaemonShutdownWithOptions(false, true, time.Second)
	var busy *DaemonBusyError
	if !errors.As(err, &busy) || !busy.Attached {
		t.Fatalf("expected DaemonBusyError(Attached=true), got %v", err)
	}
	var quit bool
	runOnLoop(func() { quit = a.quit })
	if quit {
		t.Fatal("daemon quit despite being attached")
	}

	// 2. Refuse when detached but running a live terminal.
	runOnLoop(func() {
		a.attached = false
		a.terminals = []*terminalTab{{session: &terminal.Session{}, closed: false, exited: false}}
	})
	err = a.RequestDaemonShutdownWithOptions(false, true, time.Second)
	busy = nil
	if !errors.As(err, &busy) || busy.Terminals != 1 {
		t.Fatalf("expected DaemonBusyError(Terminals=1), got %v", err)
	}
	runOnLoop(func() { quit = a.quit })
	if quit {
		t.Fatal("daemon quit despite running terminal")
	}

	// 3. Succeed once detached, no running terminals, and no dirty docs.
	runOnLoop(func() {
		a.terminals = []*terminalTab{{closed: true, exited: true}}
	})
	if err := a.RequestDaemonShutdownWithOptions(false, true, time.Second); err != nil {
		t.Fatalf("expected idle shutdown to succeed, got %v", err)
	}
	runOnLoop(func() { quit = a.quit })
	stopLoop()
	stopped = true
	if !quit {
		t.Fatal("expected daemon to commit quit when completely idle")
	}
}

func TestAppUpdaterNarrowModalAndReleaseNotesViewer(t *testing.T) {
	prevBuild := currentBuildInfo
	SetBuildInfo(BuildInfo{Version: "0.5.5", RawBuildID: "release", ReleaseVersion: "0.5.5"})
	t.Cleanup(func() { SetBuildInfo(prevBuild) })

	a, _ := testApp(t)
	a.updater.goos = "linux"
	a.updater.goarch = "amd64"
	a.updater.releaseFresh = true
	a.updater.release = &updater.Release{
		Version:         "0.5.6",
		Tag:             "v0.5.6",
		RepoURL:         updater.DefaultRepoURL,
		Notes:           "Line 1: Online update\nLine 2: gh-proxy fallback",
		Route:           updater.RouteDirect,
		ChecksumTrusted: true,
		Platforms: map[string]updater.PlatformAsset{
			"linux/amd64": {OS: "linux", Arch: "amd64", Filename: "sunbook_0.5.6_linux_amd64.tar.gz", SHA256: strings.Repeat("a", 64)},
		},
	}

	a.showAppUpdateModal()
	if a.appUpdateSplitActive(a.modal, 72) {
		t.Fatal("narrow width 72 should disable split update preview")
	}
	var notesAction func()
	for _, it := range a.modal.Items {
		if it.Label == "View release notes" {
			notesAction = it.Action
			break
		}
	}
	if notesAction == nil {
		t.Fatal("missing View release notes item")
	}
	notesAction()
	if a.modal == nil || a.modal.Title != "Release Notes · v0.5.6" {
		t.Fatalf("expected release notes modal, got %+v", a.modal)
	}
	if a.modal.Cancel == nil {
		t.Fatal("expected Esc Cancel callback to return to SunBook Update modal")
	}
	a.modal.Cancel()
	if a.modal == nil || a.modal.Title != "SunBook Update" {
		t.Fatalf("expected Esc to return to SunBook Update modal, got %+v", a.modal)
	}
}

func TestAppUpdaterInstallOfficialSameVersionRefusesDowngradingNewerDiskBinary(t *testing.T) {
	prevBuild := currentBuildInfo
	SetBuildInfo(BuildInfo{Version: "0.5.6", RawBuildID: "dev", ReleaseVersion: ""})
	t.Cleanup(func() { SetBuildInfo(prevBuild) })

	root := t.TempDir()
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	a, _ := testAppAt(t, root, cfgPath)

	binPath := filepath.Join(t.TempDir(), "sunbook")
	newerDisk := append([]byte{0x7f, 'E', 'L', 'F'}, []byte("disk-0.5.7"+updater.FormatStaticBinaryMetadata("0.5.7", "release"))...)
	if err := os.WriteFile(binPath, newerDisk, 0755); err != nil {
		t.Fatal(err)
	}

	archive56, hash56 := makeUIReleaseArchive(t, "linux", []byte("official-0.5.6"+updater.FormatStaticBinaryMetadata("0.5.6", "release")))
	sums56 := fmt.Sprintf("%s  sunbook_0.5.6_linux_amd64.tar.gz\n", hash56)

	a.updater.goos = "linux"
	a.updater.goarch = "amd64"
	a.updater.execPath = binPath
	a.updater.verifyFn = func(context.Context, string, string) error { return nil }
	a.updater.httpClient = &http.Client{
		Transport: uiStoreRoundTrip(func(r *http.Request) (*http.Response, error) {
			switch r.URL.String() {
			case updater.DefaultRepoURL + "/releases/latest/download/SHA256SUMS":
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(sums56)), Header: make(http.Header), Request: r}, nil
			case updater.DefaultRepoURL + "/releases/download/v0.5.6/sunbook_0.5.6_linux_amd64.tar.gz":
				return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(archive56)), ContentLength: int64(len(archive56)), Header: make(http.Header), Request: r}, nil
			default:
				return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header), Request: r}, nil
			}
		}),
	}

	// 1. Open updater as dev v0.5.6 when disk already holds stamped release v0.5.7.
	a.openAppUpdater()
	if !drainUpdates(a, 2*time.Second, func() bool { return !a.updater.loading && a.updater.releaseFresh }) {
		t.Fatal("timed out waiting for update check")
	}
	foundInstallOfficial := false
	for _, it := range a.modal.Items {
		if it.Label == "Install official v0.5.6" {
			foundInstallOfficial = true
			break
		}
	}
	if !foundInstallOfficial {
		t.Fatalf("expected 'Install official v0.5.6' action for dev build, got %+v", a.modal.Items)
	}

	// Triggering Install official v0.5.6 sets AllowSameVersion=true, AllowDowngrade=false
	// so it MUST refuse downgrading the on-disk v0.5.7 binary.
	a.key(tcell.NewEventKey(tcell.KeyRune, "d", tcell.ModCtrl))
	if !drainUpdates(a, 2*time.Second, func() bool { return !a.updater.applying && a.updater.errMsg != "" }) {
		t.Fatalf("expected downgrade refusal error, applied=%+v err=%q", a.updater.applied, a.updater.errMsg)
	}
	if a.updater.applied != nil {
		t.Fatalf("expected apply to fail on newer disk binary, got %+v", a.updater.applied)
	}
	if !strings.Contains(a.updater.errMsg, "0.5.7") {
		t.Fatalf("expected error mentioning disk version 0.5.7, got %q", a.updater.errMsg)
	}
	gotDisk, _ := os.ReadFile(binPath)
	if !bytes.Equal(gotDisk, newerDisk) {
		t.Fatal("on-disk v0.5.7 binary was overwritten by TUI Install official v0.5.6")
	}

	// 2. When disk holds same-version v0.5.6 (or unstamped dev binary), refreshing
	// and triggering Install official v0.5.6 succeeds cleanly.
	sameDisk := append([]byte{0x7f, 'E', 'L', 'F'}, []byte("disk-0.5.6"+updater.FormatStaticBinaryMetadata("0.5.6", "release"))...)
	if err := os.WriteFile(binPath, sameDisk, 0755); err != nil {
		t.Fatal(err)
	}
	a.key(tcell.NewEventKey(tcell.KeyRune, "r", tcell.ModCtrl))
	if !drainUpdates(a, 2*time.Second, func() bool { return !a.updater.loading && a.updater.releaseFresh }) {
		t.Fatal("timed out waiting for refresh")
	}
	a.key(tcell.NewEventKey(tcell.KeyRune, "d", tcell.ModCtrl))
	if !drainUpdates(a, 3*time.Second, func() bool { return !a.updater.applying && a.updater.applied != nil }) {
		t.Fatalf("expected same-version official install to succeed, err=%q", a.updater.errMsg)
	}
	gotDisk, _ = os.ReadFile(binPath)
	if !bytes.Contains(gotDisk, []byte("official-0.5.6")) {
		t.Fatal("expected official v0.5.6 binary on disk after AllowSameVersion install")
	}
}
