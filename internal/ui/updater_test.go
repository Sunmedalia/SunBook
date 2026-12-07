package ui

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/config"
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
	archive, hash := makeUIReleaseArchive(t, "linux", []byte("new-0.5.6"))
	_ = archive
	sums := fmt.Sprintf("%s  sunbook_0.5.6_linux_amd64.tar.gz\n", hash)
	notes := "### Highlights\n\n- Built-in online self-updater with gh-proxy fallback."

	a.appUpdateGOOS = "linux"
	a.appUpdateGOARCH = "amd64"
	a.appUpdateExecPath = binPath
	a.appUpdateHTTP = &http.Client{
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

	// Open Settings and verify Check for Updates entry is appended without breaking 0..5.
	a.settings()
	if a.modal == nil || a.modal.Title != "Settings" {
		t.Fatal("failed to open Settings")
	}
	if a.modal.Items[0].Label != "Theme…" || a.modal.Items[5].Label != "Word Wrap…" {
		t.Fatalf("Settings 0..5 altered: %+v", a.modal.Items)
	}
	last := a.modal.Items[len(a.modal.Items)-1]
	if last.Label != "Check for Updates…" {
		t.Fatalf("expected Check for Updates… at end of Settings, got %q", last.Label)
	}
	last.Action()

	if !drainUpdates(a, 2*time.Second, func() bool { return !a.appUpdateLoading && a.appUpdateRelease != nil }) {
		t.Fatal("timed out waiting for async update check")
	}
	a.draw()
	if a.modal == nil || a.modal.Update == nil || a.modal.Update.DetailRect.W == 0 {
		t.Fatalf("expected two-pane SunBook Update modal on 110x32 screen, got %+v", a.modal)
	}
	dump := fullScreenDump(a)
	for _, want := range []string{"SunBook Update", "SunBook Online Update", "v0.5.6", "Update available", "Direct GitHub", "Release Notes (v0.5.6)", "Proxy: Auto", "Refresh"} {
		if !strings.Contains(dump, want) {
			t.Fatalf("update modal missing %q:\n%s", want, dump)
		}
	}
}

func TestAppUpdaterFallbackRouteAndCtrlGProxyPersistence(t *testing.T) {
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

	var seenURLs []string
	a.appUpdateGOOS = "linux"
	a.appUpdateGOARCH = "amd64"
	a.appUpdateExecPath = binPath
	a.appUpdateHTTP = &http.Client{
		Transport: uiStoreRoundTrip(func(r *http.Request) (*http.Response, error) {
			u := r.URL.String()
			seenURLs = append(seenURLs, u)
			if !strings.HasPrefix(u, updater.GHProxyPrefix) {
				return nil, errors.New("dial tcp: timeout")
			}
			if strings.HasSuffix(u, "SHA256SUMS") {
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(sums)), Header: make(http.Header), Request: r}, nil
			}
			return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header), Request: r}, nil
		}),
	}

	a.execute("app.checkUpdate")
	if !drainUpdates(a, 2*time.Second, func() bool { return !a.appUpdateLoading && a.appUpdateRelease != nil }) {
		t.Fatal("timed out waiting for fallback update check")
	}
	if a.appUpdateRelease.Route != updater.RouteGHProxyFallback {
		t.Fatalf("Route = %q, want %q", a.appUpdateRelease.Route, updater.RouteGHProxyFallback)
	}
	a.draw()
	dump := fullScreenDump(a)
	if !strings.Contains(dump, "gh-proxy.com (fallback)") {
		t.Fatalf("expected fallback route label in modal:\n%s", dump)
	}

	// Press Ctrl+G to enable explicit gh-proxy and persist updateUseGHProxy=true.
	seenURLs = nil
	a.key(tcell.NewEventKey(tcell.KeyRune, "g", tcell.ModCtrl))
	if !drainUpdates(a, 2*time.Second, func() bool { return !a.appUpdateLoading && a.appUpdateRelease != nil && a.appUpdateRelease.Route == updater.RouteGHProxy }) {
		t.Fatalf("timed out waiting for explicit gh-proxy reload; seen=%v route=%v", seenURLs, a.appUpdateRelease)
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
	for _, u := range seenURLs {
		if !strings.HasPrefix(u, updater.GHProxyPrefix) {
			t.Fatalf("explicit gh-proxy mode still hit direct URL: %s", u)
		}
	}
}

func TestAppUpdaterApplyReplacesBinaryAndHandlesDaemonsSafely(t *testing.T) {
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

	a.appUpdateGOOS = "linux"
	a.appUpdateGOARCH = "amd64"
	a.appUpdateExecPath = binPath
	a.appUpdateVerifyFn = func(context.Context, string, string) error { return nil }
	a.appUpdateHTTP = &http.Client{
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
		{ID: "self", PID: 100, Root: root, Version: "0.5.5", Attached: true},
		{ID: "clean-1", PID: 101, Root: "/proj/clean", Version: "0.5.5", OpenDocs: 1, DirtyDocs: 0},
		{ID: "dirty-2", PID: 102, Root: "/proj/dirty", Version: "0.5.5", OpenDocs: 1, DirtyDocs: 1},
	}
	var stopped []string
	var usedForce bool
	a.daemon = &DaemonHost{
		SelfID: "self",
		ListDaemons: func() ([]DaemonInfo, error) {
			return append([]DaemonInfo(nil), remaining...), nil
		},
		KillDaemon: func(id string, force bool) error {
			if force {
				usedForce = true
			}
			for i, d := range remaining {
				if d.ID == id {
					if d.DirtyDocs > 0 {
						return &DaemonUnsavedError{Root: d.Root, DirtyDocs: d.DirtyDocs}
					}
					stopped = append(stopped, id)
					remaining = append(remaining[:i], remaining[i+1:]...)
					return nil
				}
			}
			return errors.New("not found")
		},
	}

	a.openAppUpdater()
	if !drainUpdates(a, 2*time.Second, func() bool { return !a.appUpdateLoading && a.appUpdateRelease != nil }) {
		t.Fatal("timed out waiting for check")
	}

	// Trigger update via Ctrl+D.
	a.key(tcell.NewEventKey(tcell.KeyRune, "d", tcell.ModCtrl))
	if !drainUpdates(a, 3*time.Second, func() bool { return !a.appUpdateApplying && a.appUpdateApplied != nil }) {
		t.Fatalf("timed out waiting for update apply; err=%q", a.appUpdateError)
	}
	gotBin, err := os.ReadFile(binPath)
	if err != nil || !bytes.Contains(gotBin, []byte("updated-0.5.6-bytes")) {
		t.Fatalf("binary not updated on disk: err=%v len=%d", err, len(gotBin))
	}
	if summary := a.appUpdateSummary(); !strings.Contains(summary, "Updated to v0.5.6") {
		t.Fatalf("unexpected Settings summary after update: %q", summary)
	}

	// Post-update modal should expose Quit completely + Stop idle daemons (2).
	a.draw()
	dump := fullScreenDump(a)
	for _, want := range []string{"Updated to v0.5.6", "Quit completely now", "Stop idle daemons (2)", "Manage Daemons…", "Quit Now", "Stop Idle Daemons"} {
		if !strings.Contains(dump, want) {
			t.Fatalf("post-update modal missing %q:\n%s", want, dump)
		}
	}

	// Trigger Stop idle daemons: stops clean-1 safely and keeps dirty-2 untouched.
	var stopItem *item
	for i := range a.modal.Items {
		if strings.HasPrefix(a.modal.Items[i].Label, "Stop idle daemons") {
			stopItem = &a.modal.Items[i]
			break
		}
	}
	if stopItem == nil || stopItem.Action == nil {
		t.Fatal("missing Stop other idle daemons action")
	}
	stopItem.Action()
	if !drainUpdates(a, 2*time.Second, func() bool { return len(a.otherRunningDaemons()) == 1 }) {
		t.Fatalf("timed out waiting for safe daemon stop; remaining=%+v", a.otherRunningDaemons())
	}
	if usedForce {
		t.Fatal("Stop other idle daemons must never force-kill dirty daemons")
	}
	if len(stopped) != 1 || stopped[0] != "clean-1" {
		t.Fatalf("stopped = %v, want [clean-1]", stopped)
	}
	if !strings.Contains(a.message, "Stopped 1 idle daemon(s); kept 1 with unsaved changes") {
		t.Fatalf("unexpected status message: %q", a.message)
	}
}

func TestAppUpdaterNarrowModalAndReleaseNotesViewer(t *testing.T) {
	prevBuild := currentBuildInfo
	SetBuildInfo(BuildInfo{Version: "0.5.5", RawBuildID: "release", ReleaseVersion: "0.5.5"})
	t.Cleanup(func() { SetBuildInfo(prevBuild) })

	a, _ := testApp(t)
	a.appUpdateGOOS = "linux"
	a.appUpdateGOARCH = "amd64"
	a.appUpdateRelease = &updater.Release{
		Version: "0.5.6",
		Tag:     "v0.5.6",
		RepoURL: updater.DefaultRepoURL,
		Notes:   "Line 1: Online update\nLine 2: gh-proxy fallback",
		Route:   updater.RouteDirect,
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
