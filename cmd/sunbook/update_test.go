package main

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
	"testing"
	"time"

	"sunbook/internal/config"
	"sunbook/internal/daemon"
	"sunbook/internal/ui"
	"sunbook/internal/updater"
)

type cliRoundTrip func(*http.Request) (*http.Response, error)

func (f cliRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func makeCLIArchive(t *testing.T, goos string, payload []byte) ([]byte, string) {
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

func TestRunCheckUpdateUntrustedAndSignedFallbackOutput(t *testing.T) {
	_, hash := makeCLIArchive(t, "linux", []byte("v0.5.6"))
	sums := fmt.Sprintf("%s  sunbook_0.5.6_linux_amd64.tar.gz\n", hash)

	// 1. Without a pinned signing key, proxy fallback reports UNVERIFIED and blocks --update.
	uUntrusted := updater.Updater{
		RepoURL:             updater.DefaultRepoURL,
		AutoFallbackGHProxy: true,
		GOOS:                "linux",
		GOARCH:              "amd64",
		Client: &http.Client{
			Transport: cliRoundTrip(func(r *http.Request) (*http.Response, error) {
				if !strings.HasPrefix(r.URL.String(), updater.GHProxyPrefix) {
					return nil, errors.New("connection refused")
				}
				if strings.HasSuffix(r.URL.String(), "SHA256SUMS") {
					return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(sums)), Header: make(http.Header), Request: r}, nil
				}
				return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header), Request: r}, nil
			}),
		},
	}

	var out, errOut bytes.Buffer
	binfo := ui.BuildInfo{Version: "0.5.5", RawBuildID: "release", ReleaseVersion: "0.5.5"}
	if err := runCheckUpdate(context.Background(), &out, config.Default(), binfo, false, &uUntrusted); err != nil {
		t.Fatalf("runCheckUpdate failed: %v", err)
	}
	text := out.String()
	for _, want := range []string{"SunBook v0.5.5", "SunBook v0.5.6", "gh-proxy.com (fallback)", "UNVERIFIED", "installation is blocked"} {
		if !strings.Contains(text, want) {
			t.Fatalf("expected %q in output:\n%s", want, text)
		}
	}

	out.Reset()
	err := runSelfUpdate(context.Background(), &out, &errOut, "", config.Default(), binfo, cliUpdateOptions{
		Updater: &uUntrusted,
	})
	if !errors.Is(err, updater.ErrUntrustedManifest) {
		t.Fatalf("expected ErrUntrustedManifest on untrusted proxy --update, got %v", err)
	}

	// 2. With a pinned release public key and valid SHA256SUMS.sig, fallback is verified.
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sig, err := updater.SignManifest(priv, []byte(sums))
	if err != nil {
		t.Fatal(err)
	}
	uSigned := uUntrusted
	uSigned.ReleasePublicKey = pub
	uSigned.Client = &http.Client{
		Transport: cliRoundTrip(func(r *http.Request) (*http.Response, error) {
			if !strings.HasPrefix(r.URL.String(), updater.GHProxyPrefix) {
				return nil, errors.New("connection refused")
			}
			switch {
			case strings.HasSuffix(r.URL.String(), "SHA256SUMS"):
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(sums)), Header: make(http.Header), Request: r}, nil
			case strings.HasSuffix(r.URL.String(), "SHA256SUMS.sig"):
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(sig)), Header: make(http.Header), Request: r}, nil
			default:
				return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header), Request: r}, nil
			}
		}),
	}
	out.Reset()
	if err := runCheckUpdate(context.Background(), &out, config.Default(), binfo, false, &uSigned); err != nil {
		t.Fatalf("signed runCheckUpdate failed: %v", err)
	}
	for _, want := range []string{"Verified via SunBook Ed25519 signature", "Update available"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("expected %q in signed output:\n%s", want, out.String())
		}
	}
}

func TestRunSelfUpdateStopsOnlyIdleOlderDaemons(t *testing.T) {
	archive, hash := makeCLIArchive(t, "linux", []byte("new-0.5.6"))
	sums := fmt.Sprintf("%s  sunbook_0.5.6_linux_amd64.tar.gz\n", hash)

	dir := t.TempDir()
	bin := filepath.Join(dir, "sunbook")
	if err := os.WriteFile(bin, []byte("old-0.5.5"), 0755); err != nil {
		t.Fatal(err)
	}

	u := updater.Updater{
		RepoURL:             updater.DefaultRepoURL,
		AutoFallbackGHProxy: true,
		GOOS:                "linux",
		GOARCH:              "amd64",
		ExecutablePath:      bin,
		VerifyBinary:        func(context.Context, string, string) error { return nil },
		Client: &http.Client{
			Transport: cliRoundTrip(func(r *http.Request) (*http.Response, error) {
				switch r.URL.String() {
				case updater.DefaultRepoURL + "/releases/latest/download/SHA256SUMS":
					return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(sums)), Header: make(http.Header), Request: r}, nil
				case updater.DefaultRepoURL + "/releases/download/v0.5.6/sunbook_0.5.6_linux_amd64.tar.gz":
					return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(archive)), ContentLength: int64(len(archive)), Header: make(http.Header), Request: r}, nil
				default:
					return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header), Request: r}, nil
				}
			}),
		},
	}

	fakeDaemons := []daemon.Info{
		{ID: "old-idle", PID: 101, Root: "/proj/old-idle", Version: "0.5.5", Attached: false, OpenDocs: 2, DirtyDocs: 0, Terminals: 0, SafeShutdown: true, IdleShutdown: true},
		{ID: "old-attached", PID: 102, Root: "/proj/old-attached", Version: "0.5.5", Attached: true, OpenDocs: 1, DirtyDocs: 0, Terminals: 0, SafeShutdown: true, IdleShutdown: true},
		{ID: "old-term", PID: 103, Root: "/proj/old-term", Version: "0.5.5", Attached: false, OpenDocs: 1, DirtyDocs: 0, Terminals: 1, SafeShutdown: true, IdleShutdown: true},
		{ID: "old-dirty", PID: 104, Root: "/proj/old-dirty", Version: "0.5.5", Attached: false, OpenDocs: 1, DirtyDocs: 1, Terminals: 0, SafeShutdown: true, IdleShutdown: true},
		{ID: "old-legacy", PID: 107, Root: "/proj/old-legacy", Version: "0.5.5", Attached: false, OpenDocs: 1, DirtyDocs: 0, Terminals: 0, SafeShutdown: true, IdleShutdown: false},
		{ID: "new-idle", PID: 105, Root: "/proj/new-idle", Version: "0.5.6", Attached: false, OpenDocs: 1, DirtyDocs: 0, Terminals: 0, SafeShutdown: true, IdleShutdown: true},
		{ID: "old-race", PID: 106, Root: "/proj/old-race", Version: "0.5.5", Attached: false, OpenDocs: 1, DirtyDocs: 0, Terminals: 0, SafeShutdown: true, IdleShutdown: true},
	}
	var stopAttempted []string
	var out, errOut bytes.Buffer

	binfo := ui.BuildInfo{Version: "0.5.5", RawBuildID: "release", ReleaseVersion: "0.5.5"}
	err := runSelfUpdate(context.Background(), &out, &errOut, filepath.Join(dir, "config.json"), config.Default(), binfo, cliUpdateOptions{
		StopDaemons:    true,
		ForceReinstall: true,
		Updater:        &u,
		ListDaemons:    func(string) ([]daemon.Info, error) { return fakeDaemons, nil },
		StopIdleDaemon: func(info daemon.Info, _ time.Duration) error {
			stopAttempted = append(stopAttempted, info.ID)
			if info.ID == "old-race" {
				return &daemon.ShutdownRefusedError{Message: "client terminal is currently attached"}
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("runSelfUpdate failed: %v", err)
	}
	// Only old-idle and old-race (initially idle older daemons) may reach the stop callback.
	if len(stopAttempted) != 2 || stopAttempted[0] != "old-idle" || stopAttempted[1] != "old-race" {
		t.Fatalf("unexpected stop callback candidates: %v (want [old-idle old-race])", stopAttempted)
	}
	if !strings.Contains(out.String(), "Updated SunBook v0.5.5 -> v0.5.6") {
		t.Fatalf("missing update summary:\n%s", out.String())
	}
	if !strings.Contains(out.String(), "Stopped 1 idle older daemon(s); kept 5 active, legacy, or unsaved daemon(s).") {
		t.Fatalf("unexpected daemon stop summary:\n%s", out.String())
	}
	// Target-version daemon must never appear in stderr warnings.
	if strings.Contains(errOut.String(), "new-idle") {
		t.Fatalf("target-version daemon should not be flagged as older:\n%s", errOut.String())
	}
	for _, want := range []string{"/proj/old-attached", "/proj/old-term", "/proj/old-dirty", "/proj/old-legacy", "/proj/old-race"} {
		if !strings.Contains(errOut.String(), want) {
			t.Fatalf("expected kept warning for %s:\n%s", want, errOut.String())
		}
	}
	gotBin, _ := os.ReadFile(bin)
	if !bytes.Contains(gotBin, []byte("new-0.5.6")) {
		t.Fatalf("expected binary on disk to be replaced")
	}
}

func TestRunSelfUpdateReportsRegistryErrorAndRetriesCleanupWhenUpToDate(t *testing.T) {
	archive, hash := makeCLIArchive(t, "linux", []byte("new-0.5.6"))
	sums := fmt.Sprintf("%s  sunbook_0.5.6_linux_amd64.tar.gz\n", hash)

	dir := t.TempDir()
	bin := filepath.Join(dir, "sunbook")
	if err := os.WriteFile(bin, []byte("old-0.5.5"), 0755); err != nil {
		t.Fatal(err)
	}

	archiveDownloads := 0
	u := updater.Updater{
		RepoURL:             updater.DefaultRepoURL,
		AutoFallbackGHProxy: true,
		GOOS:                "linux",
		GOARCH:              "amd64",
		ExecutablePath:      bin,
		VerifyBinary:        func(context.Context, string, string) error { return nil },
		Client: &http.Client{
			Transport: cliRoundTrip(func(r *http.Request) (*http.Response, error) {
				switch r.URL.String() {
				case updater.DefaultRepoURL + "/releases/latest/download/SHA256SUMS":
					return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(sums)), Header: make(http.Header), Request: r}, nil
				case updater.DefaultRepoURL + "/releases/download/v0.5.6/sunbook_0.5.6_linux_amd64.tar.gz":
					archiveDownloads++
					return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(archive)), ContentLength: int64(len(archive)), Header: make(http.Header), Request: r}, nil
				default:
					return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header), Request: r}, nil
				}
			}),
		},
	}

	// Run 1: Binary updates, but daemon registry listing fails -> MUST NOT swallow error.
	var out, errOut bytes.Buffer
	binfoOld := ui.BuildInfo{Version: "0.5.5", RawBuildID: "release", ReleaseVersion: "0.5.5"}
	err := runSelfUpdate(context.Background(), &out, &errOut, filepath.Join(dir, "config.json"), config.Default(), binfoOld, cliUpdateOptions{
		StopDaemons: true,
		Updater:     &u,
		ListDaemons: func(string) ([]daemon.Info, error) {
			return nil, errors.New("registry permission denied")
		},
	})
	if err == nil || !strings.Contains(err.Error(), "registry permission denied") {
		t.Fatalf("expected daemon list error to be returned, got %v", err)
	}
	if !strings.Contains(out.String(), "Updated SunBook v0.5.5 -> v0.5.6") {
		t.Fatalf("expected update confirmation before registry error:\n%s", out.String())
	}
	if !strings.Contains(errOut.String(), "registry permission denied") {
		t.Fatalf("expected registry error on stderr:\n%s", errOut.String())
	}
	if archiveDownloads != 1 {
		t.Fatalf("expected 1 archive download on first run, got %d", archiveDownloads)
	}

	// Run 2: Already on v0.5.6; user re-runs `sunbook --update --stop-daemons` after fixing
	// registry / closing terminals -> skips download, still retries idle older daemon cleanup!
	out.Reset()
	errOut.Reset()
	var stopped []string
	binfoNew := ui.BuildInfo{Version: "0.5.6", RawBuildID: "release", ReleaseVersion: "0.5.6"}
	err = runSelfUpdate(context.Background(), &out, &errOut, filepath.Join(dir, "config.json"), config.Default(), binfoNew, cliUpdateOptions{
		StopDaemons: true,
		Updater:     &u,
		ListDaemons: func(string) ([]daemon.Info, error) {
			return []daemon.Info{
				{ID: "old-idle", PID: 201, Root: "/proj/a", Version: "0.5.5", SafeShutdown: true, IdleShutdown: true},
				{ID: "old-busy", PID: 202, Root: "/proj/b", Version: "0.5.5", Terminals: 1, SafeShutdown: true, IdleShutdown: true},
				{ID: "new-cur", PID: 203, Root: "/proj/c", Version: "0.5.6", SafeShutdown: true, IdleShutdown: true},
			}, nil
		},
		StopIdleDaemon: func(info daemon.Info, _ time.Duration) error {
			stopped = append(stopped, info.ID)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("second run --update --stop-daemons failed: %v", err)
	}
	if archiveDownloads != 1 {
		t.Fatalf("second run should not re-download archive when up to date, downloads=%d", archiveDownloads)
	}
	if len(stopped) != 1 || stopped[0] != "old-idle" {
		t.Fatalf("expected retry cleanup to stop only old-idle, got %v", stopped)
	}
	if !strings.Contains(out.String(), "SunBook is already up to date (v0.5.6)") || !strings.Contains(out.String(), "Stopped idle older daemon old-idle") {
		t.Fatalf("unexpected retry output:\n%s", out.String())
	}

	// Run 3: When an untrusted executable script sits at bin and user runs
	// `--update --stop-daemons`, the up-to-date path must NEVER execute bin;
	// when a stamped v0.5.7 binary sits at bin, it statically reads v0.5.7.
	sentinel := filepath.Join(dir, "cli-exec-sentinel")
	if err := os.WriteFile(bin, []byte(fmt.Sprintf("#!/bin/sh\ntouch %q\necho 'SunBook 0.5.7'\n", sentinel)), 0755); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errOut.Reset()
	stopped = nil
	if err := runSelfUpdate(context.Background(), &out, &errOut, filepath.Join(dir, "config.json"), config.Default(), binfoNew, cliUpdateOptions{
		StopDaemons: true,
		Updater:     &u,
		ListDaemons: func(string) ([]daemon.Info, error) {
			return []daemon.Info{
				{ID: "d-056", PID: 204, Root: "/proj/d", Version: "0.5.6", SafeShutdown: true, IdleShutdown: true},
			}, nil
		},
		StopIdleDaemon: func(info daemon.Info, _ time.Duration) error {
			stopped = append(stopped, info.ID)
			return nil
		},
	}); err != nil {
		t.Fatalf("up-to-date --stop-daemons with script on disk failed: %v", err)
	}
	if _, statErr := os.Stat(sentinel); !os.IsNotExist(statErr) {
		t.Fatal("SECURITY BUG: --update --stop-daemons executed the on-disk binary")
	}
	if len(stopped) != 0 {
		t.Fatalf("expected 0 daemons stopped when on-disk file is unstamped, got %v", stopped)
	}

	// Stamped v0.5.7 binary on disk -> statically recognized as 0.5.7, so idle v0.5.6 daemon is stopped.
	stamped57 := append([]byte{0x7f, 'E', 'L', 'F'}, []byte(updater.FormatStaticBinaryMetadata("0.5.7", "release"))...)
	if err := os.WriteFile(bin, stamped57, 0755); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errOut.Reset()
	stopped = nil
	if err := runSelfUpdate(context.Background(), &out, &errOut, filepath.Join(dir, "config.json"), config.Default(), binfoNew, cliUpdateOptions{
		StopDaemons: true,
		Updater:     &u,
		ListDaemons: func(string) ([]daemon.Info, error) {
			return []daemon.Info{
				{ID: "d-056", PID: 204, Root: "/proj/d", Version: "0.5.6", SafeShutdown: true, IdleShutdown: true},
				{ID: "d-057", PID: 205, Root: "/proj/e", Version: "0.5.7", SafeShutdown: true, IdleShutdown: true},
			}, nil
		},
		StopIdleDaemon: func(info daemon.Info, _ time.Duration) error {
			stopped = append(stopped, info.ID)
			return nil
		},
	}); err != nil {
		t.Fatalf("up-to-date --stop-daemons with stamped v0.5.7 failed: %v", err)
	}
	if len(stopped) != 1 || stopped[0] != "d-056" {
		t.Fatalf("expected static v0.5.7 detection to stop only d-056, got %v", stopped)
	}

	// Run 4: Running v0.5.7 process when on-disk binary was explicitly downgraded to
	// stamped v0.5.6 -> --update --stop-daemons skips download, uses the on-disk
	// version (v0.5.6) as the filter target, stops only v0.5.5, and keeps v0.5.6.
	stamped56 := append([]byte{0x7f, 'E', 'L', 'F'}, []byte(updater.FormatStaticBinaryMetadata("0.5.6", "release"))...)
	if err := os.WriteFile(bin, stamped56, 0755); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errOut.Reset()
	stopped = nil
	binfoNewer := ui.BuildInfo{Version: "0.5.7", RawBuildID: "release", ReleaseVersion: "0.5.7"}
	if err := runSelfUpdate(context.Background(), &out, &errOut, filepath.Join(dir, "config.json"), config.Default(), binfoNewer, cliUpdateOptions{
		StopDaemons: true,
		Updater:     &u,
		ListDaemons: func(string) ([]daemon.Info, error) {
			return []daemon.Info{
				{ID: "d-055", PID: 206, Root: "/proj/f", Version: "0.5.5", SafeShutdown: true, IdleShutdown: true},
				{ID: "d-056", PID: 207, Root: "/proj/g", Version: "0.5.6", SafeShutdown: true, IdleShutdown: true},
				{ID: "d-057", PID: 208, Root: "/proj/h", Version: "0.5.7", SafeShutdown: true, IdleShutdown: true},
			}, nil
		},
		StopIdleDaemon: func(info daemon.Info, _ time.Duration) error {
			stopped = append(stopped, info.ID)
			return nil
		},
	}); err != nil {
		t.Fatalf("up-to-date --stop-daemons with downgraded disk v0.5.6 failed: %v", err)
	}
	if archiveDownloads != 1 {
		t.Fatalf("downgraded-disk cleanup must not download archive, downloads=%d", archiveDownloads)
	}
	if len(stopped) != 1 || stopped[0] != "d-055" {
		t.Fatalf("expected on-disk v0.5.6 target to stop only d-055 (keeping matching d-056), got %v", stopped)
	}
}
