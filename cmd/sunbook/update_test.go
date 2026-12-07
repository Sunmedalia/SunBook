package main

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

func TestRunCheckUpdateFallbackOutput(t *testing.T) {
	archive, hash := makeCLIArchive(t, "linux", []byte("v0.5.6"))
	_ = archive
	sums := fmt.Sprintf("%s  sunbook_0.5.6_linux_amd64.tar.gz\n", hash)

	u := updater.Updater{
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

	var out bytes.Buffer
	binfo := ui.BuildInfo{Version: "0.5.5", RawBuildID: "release", ReleaseVersion: "0.5.5"}
	if err := runCheckUpdate(context.Background(), &out, config.Default(), binfo, false, &u); err != nil {
		t.Fatalf("runCheckUpdate failed: %v", err)
	}
	text := out.String()
	for _, want := range []string{"SunBook v0.5.5", "SunBook v0.5.6", "gh-proxy.com (fallback)", "Update available"} {
		if !strings.Contains(text, want) {
			t.Fatalf("expected %q in output:\n%s", want, text)
		}
	}
}

func TestRunSelfUpdateReplacesBinaryAndHandlesDaemonsSafely(t *testing.T) {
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
		{ID: "d1", PID: 101, Root: "/proj/clean", Version: "0.5.5", OpenDocs: 2, DirtyDocs: 0, Terminals: 1},
		{ID: "d2", PID: 102, Root: "/proj/dirty", Version: "0.5.5", OpenDocs: 1, DirtyDocs: 1, Terminals: 0},
	}
	var stoppedIDs []string
	var sawForce bool
	var out, errOut bytes.Buffer

	binfo := ui.BuildInfo{Version: "0.5.5", RawBuildID: "release", ReleaseVersion: "0.5.5"}
	err := runSelfUpdate(context.Background(), &out, &errOut, filepath.Join(dir, "config.json"), config.Default(), binfo, cliUpdateOptions{
		StopDaemons:    true,
		ForceReinstall: true, // Even with --force, daemon stop MUST stay force=false.
		Updater:        &u,
		ListDaemons:    func(string) ([]daemon.Info, error) { return fakeDaemons, nil },
		StopDaemon: func(info daemon.Info, force bool, _ time.Duration) error {
			if force {
				sawForce = true
			}
			if info.DirtyDocs > 0 {
				return &daemon.UnsavedChangesError{Root: info.Root, DirtyDocs: info.DirtyDocs}
			}
			stoppedIDs = append(stoppedIDs, info.ID)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("runSelfUpdate failed: %v", err)
	}
	if sawForce {
		t.Fatal("--update --stop-daemons must never pass force=true when stopping daemons")
	}
	if len(stoppedIDs) != 1 || stoppedIDs[0] != "d1" {
		t.Fatalf("expected only clean daemon d1 stopped, got %v", stoppedIDs)
	}
	if !strings.Contains(out.String(), "Updated SunBook v0.5.5 -> v0.5.6") {
		t.Fatalf("missing update summary:\n%s", out.String())
	}
	if !strings.Contains(errOut.String(), "/proj/dirty") {
		t.Fatalf("expected unsaved daemon warning on stderr:\n%s", errOut.String())
	}
	gotBin, _ := os.ReadFile(bin)
	if !bytes.Contains(gotBin, []byte("new-0.5.6")) {
		t.Fatalf("expected binary on disk to be replaced")
	}
}
