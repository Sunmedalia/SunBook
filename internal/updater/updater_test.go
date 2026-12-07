package updater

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
	"runtime"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func fakeMagicForOS(goos string) []byte {
	if goos == "darwin" {
		return []byte{0xcf, 0xfa, 0xed, 0xfe}
	}
	return []byte{0x7f, 'E', 'L', 'F'}
}

type tarEntry struct {
	name     string
	typeflag byte
	mode     int64
	body     []byte
	linkname string
}

func buildTarGz(t *testing.T, entries ...tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		tf := e.typeflag
		if tf == 0 {
			tf = tar.TypeReg
		}
		mode := e.mode
		if mode == 0 {
			mode = 0755
		}
		hdr := &tar.Header{
			Name:     e.name,
			Typeflag: tf,
			Mode:     mode,
			Size:     int64(len(e.body)),
			Linkname: e.linkname,
		}
		if tf != tar.TypeReg {
			hdr.Size = 0
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if tf == tar.TypeReg {
			if _, err := tw.Write(e.body); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func makeResponse(req *http.Request, code int, body []byte, headers http.Header) *http.Response {
	if headers == nil {
		headers = make(http.Header)
	}
	return &http.Response{
		StatusCode:    code,
		Body:          io.NopCloser(bytes.NewReader(body)),
		ContentLength: int64(len(body)),
		Header:        headers,
		Request:       req,
	}
}

func TestCompareSemverAndHasUpdate(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"0.5.5", "0.5.5", 0},
		{"v0.5.6", "0.5.5", 1},
		{"0.5.5", "0.5.6", -1},
		{"0.6.0", "0.5.99", 1},
		{"1.0.0", "0.9.9", 1},
		{"0.5.6-rc.1", "0.5.6", -1},
		{"0.5.6-rc.2", "0.5.6-rc.1", 1},
		{"0.5.6-rc.10", "0.5.6-rc.2", 1},
		{"0.5.6-alpha", "0.5.6-beta", -1},
	}
	for _, tc := range cases {
		if got := CompareSemver(tc.a, tc.b); got != tc.want {
			t.Fatalf("CompareSemver(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
	if !HasUpdate("0.5.5", "0.5.6") {
		t.Fatal("expected 0.5.6 to be an update over 0.5.5")
	}
	if HasUpdate("0.5.5", "0.5.5") {
		t.Fatal("same version must not be an update")
	}
	if HasUpdate("0.6.0", "0.5.5") {
		t.Fatal("older version must not be an update")
	}
	if HasUpdate("", "0.5.6") || HasUpdate("0.5.5", "") {
		t.Fatal("empty version must not report an update")
	}
}

func TestParseSHA256SumsValidation(t *testing.T) {
	validHash := strings.Repeat("a", 64)
	validHash2 := strings.Repeat("b", 64)

	sums := fmt.Sprintf("%s  sunbook_0.5.6_darwin_arm64.tar.gz\n%s *sunbook_0.5.6_linux_amd64.tar.gz\n", validHash, validHash2)
	ver, plats, err := ParseSHA256Sums(sums, DefaultRepoURL)
	if err != nil {
		t.Fatalf("ParseSHA256Sums valid input failed: %v", err)
	}
	if ver != "0.5.6" || len(plats) != 2 {
		t.Fatalf("got version=%q plats=%+v", ver, plats)
	}
	if plats["darwin/arm64"].URL != DefaultRepoURL+"/releases/download/v0.5.6/sunbook_0.5.6_darwin_arm64.tar.gz" {
		t.Fatalf("unexpected asset URL: %+v", plats["darwin/arm64"])
	}

	// Reject inconsistent versions across entries.
	mixed := fmt.Sprintf("%s  sunbook_0.5.6_darwin_arm64.tar.gz\n%s  sunbook_0.5.7_linux_amd64.tar.gz\n", validHash, validHash2)
	if _, _, err := ParseSHA256Sums(mixed, DefaultRepoURL); err == nil {
		t.Fatal("expected inconsistent versions error")
	}

	// Reject duplicate platform entry.
	dup := fmt.Sprintf("%s  sunbook_0.5.6_darwin_arm64.tar.gz\n%s  sunbook_0.5.6_darwin_arm64.tar.gz\n", validHash, validHash2)
	if _, _, err := ParseSHA256Sums(dup, DefaultRepoURL); err == nil {
		t.Fatal("expected duplicate platform error")
	}

	// Reject invalid SHA-256.
	badHash := "not-a-hash  sunbook_0.5.6_darwin_arm64.tar.gz\n"
	if _, _, err := ParseSHA256Sums(badHash, DefaultRepoURL); err == nil {
		t.Fatal("expected invalid SHA-256 error")
	}

	// Reject empty/non-matching sums.
	if _, _, err := ParseSHA256Sums("deadbeef  unrelated.txt\n", DefaultRepoURL); err == nil {
		t.Fatal("expected missing valid archives error")
	}
}

func TestCheckLatestAndApplyDirect(t *testing.T) {
	goos, goarch := "linux", "amd64"
	binPayload := append(fakeMagicForOS(goos), []byte("new-sunbook-0.5.6-payload")...)
	archive := buildTarGz(t, tarEntry{name: "sunbook", body: binPayload})
	archiveHash := sha256Hex(archive)
	archiveName := fmt.Sprintf("sunbook_0.5.6_%s_%s.tar.gz", goos, goarch)
	sumsBody := fmt.Sprintf("%s  %s\n", archiveHash, archiveName)
	notesBody := "### SunBook v0.5.6\n\n- Added online self-update."

	var seenURLs []string
	u := Updater{
		RepoURL:             DefaultRepoURL,
		AutoFallbackGHProxy: true,
		GOOS:                goos,
		GOARCH:              goarch,
		Client: &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				seenURLs = append(seenURLs, r.URL.String())
				switch r.URL.String() {
				case DefaultRepoURL + "/releases/latest/download/SHA256SUMS":
					return makeResponse(r, http.StatusOK, []byte(sumsBody), nil), nil
				case "https://raw.githubusercontent.com/Sunmedalia/SunBook/v0.5.6/docs/releases/v0.5.6.md":
					return makeResponse(r, http.StatusOK, []byte(notesBody), nil), nil
				case DefaultRepoURL + "/releases/download/v0.5.6/" + archiveName:
					return makeResponse(r, http.StatusOK, archive, nil), nil
				default:
					return makeResponse(r, http.StatusNotFound, nil, nil), nil
				}
			}),
		},
	}

	dir := t.TempDir()
	targetBin := filepath.Join(dir, "sunbook")
	if err := os.WriteFile(targetBin, []byte("old-binary-0.5.5"), 0755); err != nil {
		t.Fatal(err)
	}
	u.ExecutablePath = targetBin
	verified := false
	u.VerifyBinary = func(_ context.Context, path, expectedVersion string) error {
		verified = true
		if expectedVersion != "0.5.6" {
			t.Fatalf("verify expectedVersion = %q, want 0.5.6", expectedVersion)
		}
		got, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !bytes.Equal(got, binPayload) {
			return errors.New("staged bytes mismatch")
		}
		return nil
	}

	rel, err := u.CheckLatest(context.Background())
	if err != nil {
		t.Fatalf("CheckLatest failed: %v", err)
	}
	if rel.Version != "0.5.6" || rel.Tag != "v0.5.6" || rel.Route != RouteDirect {
		t.Fatalf("unexpected release: %+v", rel)
	}
	if !strings.Contains(rel.Notes, "Added online self-update") {
		t.Fatalf("missing release notes: %q", rel.Notes)
	}

	var stages []ProgressStage
	res, err := u.Apply(context.Background(), rel, "0.5.5", func(p Progress) {
		if len(stages) == 0 || stages[len(stages)-1] != p.Stage {
			stages = append(stages, p.Stage)
		}
	})
	if err != nil {
		t.Fatalf("Apply failed: %v", err)
	}
	if !verified {
		t.Fatal("VerifyBinary was not invoked before swap")
	}
	if res.FromVersion != "0.5.5" || res.ToVersion != "0.5.6" || res.Route != RouteDirect || res.SHA256 != archiveHash {
		t.Fatalf("unexpected ApplyResult: %+v", res)
	}
	got, err := os.ReadFile(targetBin)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, binPayload) {
		t.Fatalf("target binary not replaced; got %q", string(got))
	}
	if len(stages) < 4 {
		t.Fatalf("expected progress stages, got %v", stages)
	}
	// Ensure no leftover staging files remain in dir.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "sunbook" {
		t.Fatalf("unexpected leftover files in %s: %v", dir, entries)
	}
}

func TestCheckAndApplyAutoFallbackToGHProxy(t *testing.T) {
	goos, goarch := "darwin", "arm64"
	binPayload := append(fakeMagicForOS(goos), []byte("proxy-fallback-payload")...)
	archive := buildTarGz(t, tarEntry{name: "sunbook", body: binPayload})
	archiveHash := sha256Hex(archive)
	archiveName := fmt.Sprintf("sunbook_0.5.6_%s_%s.tar.gz", goos, goarch)
	sumsBody := fmt.Sprintf("%s  %s\n", archiveHash, archiveName)

	var requests []string
	u := Updater{
		RepoURL:             DefaultRepoURL,
		UseGHProxy:          false,
		AutoFallbackGHProxy: true,
		GOOS:                goos,
		GOARCH:              goarch,
		Client: &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				urlStr := r.URL.String()
				requests = append(requests, urlStr)
				if !strings.HasPrefix(urlStr, GHProxyPrefix) {
					return nil, errors.New("dial tcp: i/o timeout")
				}
				inner := strings.TrimPrefix(urlStr, GHProxyPrefix)
				switch inner {
				case DefaultRepoURL + "/releases/latest/download/SHA256SUMS":
					return makeResponse(r, http.StatusOK, []byte(sumsBody), nil), nil
				case "https://raw.githubusercontent.com/Sunmedalia/SunBook/v0.5.6/docs/releases/v0.5.6.md":
					return makeResponse(r, http.StatusOK, []byte("fallback notes"), nil), nil
				case DefaultRepoURL + "/releases/download/v0.5.6/" + archiveName:
					return makeResponse(r, http.StatusOK, archive, nil), nil
				default:
					return makeResponse(r, http.StatusNotFound, nil, nil), nil
				}
			}),
		},
	}

	dir := t.TempDir()
	targetBin := filepath.Join(dir, "sunbook")
	if err := os.WriteFile(targetBin, []byte("old-binary"), 0755); err != nil {
		t.Fatal(err)
	}
	u.ExecutablePath = targetBin
	u.VerifyBinary = func(context.Context, string, string) error { return nil }

	rel, err := u.CheckLatest(context.Background())
	if err != nil {
		t.Fatalf("CheckLatest with fallback failed: %v", err)
	}
	if rel.Route != RouteGHProxyFallback {
		t.Fatalf("rel.Route = %q, want %q", rel.Route, RouteGHProxyFallback)
	}
	if !strings.Contains(rel.DirectError, "timeout") {
		t.Fatalf("expected DirectError to preserve direct failure, got %q", rel.DirectError)
	}
	if rel.Notes != "fallback notes" {
		t.Fatalf("expected fallback notes via gh-proxy, got %q", rel.Notes)
	}

	res, err := u.Apply(context.Background(), rel, "0.5.5", nil)
	if err != nil {
		t.Fatalf("Apply after fallback check failed: %v", err)
	}
	if res.Route != RouteGHProxyFallback {
		t.Fatalf("res.Route = %q, want %q", res.Route, RouteGHProxyFallback)
	}
	// Because CheckLatest already needed fallback, Apply should reuse gh-proxy directly
	// without burning another direct timeout on the archive download.
	directArchiveCalls := 0
	for _, reqURL := range requests {
		if reqURL == DefaultRepoURL+"/releases/download/v0.5.6/"+archiveName {
			directArchiveCalls++
		}
	}
	if directArchiveCalls != 0 {
		t.Fatalf("expected Apply to reuse gh-proxy after fallback check, saw %d direct archive calls", directArchiveCalls)
	}
}

func TestDownloadFallbackPreservesDirectSHA256(t *testing.T) {
	goos, goarch := "linux", "amd64"
	binPayload := append(fakeMagicForOS(goos), []byte("verified-archive-bytes")...)
	archive := buildTarGz(t, tarEntry{name: "sunbook", body: binPayload})
	archiveHash := sha256Hex(archive)
	archiveName := fmt.Sprintf("sunbook_0.5.6_%s_%s.tar.gz", goos, goarch)
	sumsBody := fmt.Sprintf("%s  %s\n", archiveHash, archiveName)

	// Direct succeeds for SHA256SUMS, fails with 503 for archive; gh-proxy returns the archive.
	tampered := false
	u := Updater{
		RepoURL:             DefaultRepoURL,
		UseGHProxy:          false,
		AutoFallbackGHProxy: true,
		GOOS:                goos,
		GOARCH:              goarch,
		Client: &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				urlStr := r.URL.String()
				switch urlStr {
				case DefaultRepoURL + "/releases/latest/download/SHA256SUMS":
					return makeResponse(r, http.StatusOK, []byte(sumsBody), nil), nil
				case DefaultRepoURL + "/releases/download/v0.5.6/" + archiveName:
					return makeResponse(r, http.StatusServiceUnavailable, nil, nil), nil
				case GHProxyPrefix + DefaultRepoURL + "/releases/download/v0.5.6/" + archiveName:
					if tampered {
						bad := buildTarGz(t, tarEntry{name: "sunbook", body: append(fakeMagicForOS(goos), []byte("evil")...)})
						return makeResponse(r, http.StatusOK, bad, nil), nil
					}
					return makeResponse(r, http.StatusOK, archive, nil), nil
				default:
					return makeResponse(r, http.StatusNotFound, nil, nil), nil
				}
			}),
		},
	}

	dir := t.TempDir()
	targetBin := filepath.Join(dir, "sunbook")
	if err := os.WriteFile(targetBin, []byte("original"), 0755); err != nil {
		t.Fatal(err)
	}
	u.ExecutablePath = targetBin
	u.VerifyBinary = func(context.Context, string, string) error { return nil }

	rel, err := u.CheckLatest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if rel.Route != RouteDirect {
		t.Fatalf("expected direct check, got %q", rel.Route)
	}

	// Tampered gh-proxy payload MUST fail SHA-256 verification against direct SHA256SUMS.
	tampered = true
	if _, err := u.Apply(context.Background(), rel, "0.5.5", nil); err == nil || !strings.Contains(err.Error(), "SHA-256 mismatch") {
		t.Fatalf("expected SHA-256 mismatch on tampered fallback archive, got %v", err)
	}
	got, _ := os.ReadFile(targetBin)
	if string(got) != "original" {
		t.Fatal("original binary was modified on failed SHA-256")
	}

	// Legitimate gh-proxy payload succeeds and reports RouteGHProxyFallback.
	tampered = false
	res, err := u.Apply(context.Background(), rel, "0.5.5", nil)
	if err != nil {
		t.Fatalf("expected valid fallback download to succeed: %v", err)
	}
	if res.Route != RouteGHProxyFallback {
		t.Fatalf("res.Route = %q, want %q", res.Route, RouteGHProxyFallback)
	}
}

func TestExplicitGHProxyAndRedirectSecurity(t *testing.T) {
	cases := []struct {
		target string
		valid  bool
	}{
		{"https://release-assets.githubusercontent.com/assets/SHA256SUMS?sig=1", true},
		{"https://objects.githubusercontent.com/github-production-release-asset/SHA256SUMS", true},
		{GHProxyPrefix + "https://github.com/Sunmedalia/SunBook/releases/download/v0.5.6/SHA256SUMS", true},
		{"https://evil.example/SHA256SUMS", false},
		{"https://gh-proxy.com/https://evil.example/SHA256SUMS", false},
		{"http://gh-proxy.com/https://github.com/Sunmedalia/SunBook/releases/download/v0.5.6/SHA256SUMS", false},
		{"https://gh-proxy.com.evil.example/https://github.com/Sunmedalia/SunBook/releases/download/v0.5.6/SHA256SUMS", false},
	}

	sumsBody := fmt.Sprintf("%s  sunbook_0.5.6_linux_amd64.tar.gz\n", strings.Repeat("c", 64))
	for _, tc := range cases {
		t.Run(tc.target, func(t *testing.T) {
			calls := 0
			u := Updater{
				RepoURL:    DefaultRepoURL,
				UseGHProxy: true,
				Client: &http.Client{
					Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
						calls++
						if !strings.HasPrefix(r.URL.String(), GHProxyPrefix) {
							t.Fatalf("request bypassed gh-proxy: %s", r.URL.String())
						}
						if calls == 1 {
							return makeResponse(r, http.StatusFound, nil, http.Header{"Location": []string{tc.target}}), nil
						}
						if strings.HasSuffix(r.URL.String(), "v0.5.6.md") {
							return makeResponse(r, http.StatusNotFound, nil, nil), nil
						}
						return makeResponse(r, http.StatusOK, []byte(sumsBody), nil), nil
					}),
				},
			}
			rel, err := u.CheckLatest(context.Background())
			if tc.valid && err != nil {
				t.Fatalf("expected valid redirect %q to succeed, got %v", tc.target, err)
			}
			if tc.valid && rel.Route != RouteGHProxy {
				t.Fatalf("expected RouteGHProxy, got %q", rel.Route)
			}
			if !tc.valid && err == nil {
				t.Fatalf("expected unsafe redirect %q to fail", tc.target)
			}
		})
	}
}

func TestCheckLatestBothRoutesFailAnd404DoesNotFallback(t *testing.T) {
	// 1. Both direct and gh-proxy fail -> combined error.
	u := Updater{
		RepoURL:             DefaultRepoURL,
		AutoFallbackGHProxy: true,
		Client: &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if strings.HasPrefix(r.URL.String(), GHProxyPrefix) {
					return nil, errors.New("proxy unreachable")
				}
				return nil, errors.New("direct reset")
			}),
		},
	}
	if _, err := u.CheckLatest(context.Background()); err == nil || !strings.Contains(err.Error(), "direct reset") || !strings.Contains(err.Error(), "proxy unreachable") {
		t.Fatalf("expected combined direct + proxy error, got %v", err)
	}

	// 2. HTTP 404 directly from GitHub must not trigger spurious gh-proxy retry.
	proxyCalls := 0
	u404 := Updater{
		RepoURL:             DefaultRepoURL,
		AutoFallbackGHProxy: true,
		Client: &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if strings.HasPrefix(r.URL.String(), GHProxyPrefix) {
					proxyCalls++
				}
				return makeResponse(r, http.StatusNotFound, nil, nil), nil
			}),
		},
	}
	if _, err := u404.CheckLatest(context.Background()); err == nil {
		t.Fatal("expected 404 error")
	}
	if proxyCalls != 0 {
		t.Fatalf("404 should not trigger gh-proxy fallback, saw %d proxy calls", proxyCalls)
	}
}

func TestExtractVerifiedBinaryRejectsInvalidArchives(t *testing.T) {
	validELF := append([]byte{0x7f, 'E', 'L', 'F'}, []byte("ok")...)
	cases := []struct {
		name    string
		archive []byte
		goos    string
	}{
		{"bad gzip", []byte("not-gzip"), "linux"},
		{"empty tar", buildTarGz(t), "linux"},
		{"wrong name", buildTarGz(t, tarEntry{name: "other", body: validELF}), "linux"},
		{"path traversal", buildTarGz(t, tarEntry{name: "../sunbook", body: validELF}), "linux"},
		{"symlink entry", buildTarGz(t, tarEntry{name: "sunbook", typeflag: tar.TypeSymlink, linkname: "/bin/sh"}), "linux"},
		{"extra entry", buildTarGz(t, tarEntry{name: "sunbook", body: validELF}, tarEntry{name: "README.md", body: []byte("hi")}), "linux"},
		{"wrong OS magic", buildTarGz(t, tarEntry{name: "sunbook", body: validELF}), "darwin"},
		{"truncated binary", buildTarGz(t, tarEntry{name: "sunbook", body: []byte{0x7f, 'E'}}), "linux"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := extractVerifiedBinary(tc.archive, tc.goos); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}
}

func TestApplyPreservesSymlinkAndProtectsOnFailure(t *testing.T) {
	goos, goarch := "linux", "amd64"
	binPayload := append(fakeMagicForOS(goos), []byte("new-version-bytes")...)
	archive := buildTarGz(t, tarEntry{name: "sunbook", body: binPayload})
	archiveHash := sha256Hex(archive)
	archiveName := fmt.Sprintf("sunbook_0.5.6_%s_%s.tar.gz", goos, goarch)

	rel := Release{
		Version: "0.5.6",
		Tag:     "v0.5.6",
		RepoURL: DefaultRepoURL,
		Platforms: map[string]PlatformAsset{
			goos + "/" + goarch: {
				OS:       goos,
				Arch:     goarch,
				Filename: archiveName,
				URL:      DefaultRepoURL + "/releases/download/v0.5.6/" + archiveName,
				SHA256:   archiveHash,
			},
		},
		Route: RouteDirect,
	}

	root := t.TempDir()
	realDir := filepath.Join(root, "opt")
	linkDir := filepath.Join(root, "bin")
	if err := os.MkdirAll(realDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(linkDir, 0755); err != nil {
		t.Fatal(err)
	}
	realBin := filepath.Join(realDir, "sunbook")
	if err := os.WriteFile(realBin, []byte("old-binary"), 0750); err != nil {
		t.Fatal(err)
	}
	linkBin := filepath.Join(linkDir, "sunbook")
	if err := os.Symlink(realBin, linkBin); err != nil {
		t.Fatal(err)
	}

	u := Updater{
		RepoURL:        DefaultRepoURL,
		GOOS:           goos,
		GOARCH:         goarch,
		ExecutablePath: linkBin,
		Client: &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return makeResponse(r, http.StatusOK, archive, nil), nil
			}),
		},
	}

	// 1. VerifyBinary failure must leave realBin untouched.
	u.VerifyBinary = func(context.Context, string, string) error {
		return errors.New("version mismatch")
	}
	if _, err := u.Apply(context.Background(), rel, "0.5.5", nil); err == nil || !strings.Contains(err.Error(), "version mismatch") {
		t.Fatalf("expected verify failure, got %v", err)
	}
	got, _ := os.ReadFile(realBin)
	if string(got) != "old-binary" {
		t.Fatal("realBin modified despite VerifyBinary failure")
	}

	// 2. Rename failure must leave realBin untouched and remove staged file.
	u.VerifyBinary = func(context.Context, string, string) error { return nil }
	prevRename := renameBinary
	renameBinary = func(string, string) error { return errors.New("injected rename failure") }
	_, renameErr := u.Apply(context.Background(), rel, "0.5.5", nil)
	renameBinary = prevRename
	if renameErr == nil || !strings.Contains(renameErr.Error(), "injected rename failure") {
		t.Fatalf("expected rename failure, got %v", renameErr)
	}
	got, _ = os.ReadFile(realBin)
	if string(got) != "old-binary" {
		t.Fatal("realBin modified despite rename failure")
	}
	if entries, _ := os.ReadDir(realDir); len(entries) != 1 {
		t.Fatalf("staged file leaked after rename failure: %v", entries)
	}

	// 3. Successful update replaces realBin while keeping linkBin a symlink.
	res, err := u.Apply(context.Background(), rel, "0.5.5", nil)
	if err != nil {
		t.Fatalf("Apply failed: %v", err)
	}
	evalReal, _ := filepath.EvalSymlinks(realBin)
	if res.TargetPath != evalReal {
		t.Fatalf("TargetPath = %q, want %q", res.TargetPath, evalReal)
	}
	st, err := os.Lstat(linkBin)
	if err != nil || st.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("expected symlink %s to remain a symlink", linkBin)
	}
	got, _ = os.ReadFile(realBin)
	if !bytes.Equal(got, binPayload) {
		t.Fatalf("realBin not updated")
	}
	if realStat, err := os.Stat(realBin); err != nil || realStat.Mode().Perm() != 0750 {
		t.Fatalf("unexpected permissions after update: %v (err=%v)", realStat.Mode().Perm(), err)
	}
}

func TestResolveTargetBinaryGuards(t *testing.T) {
	// 1. (deleted) Linux executable marker.
	uDel := Updater{ExecutablePath: "/usr/local/bin/sunbook (deleted)"}
	if _, err := uDel.ResolveTargetBinary(); !errors.Is(err, ErrExecutableReplaced) {
		t.Fatalf("expected ErrExecutableReplaced, got %v", err)
	}

	// 2. Temporary `go run` path.
	goBuildDir := filepath.Join(os.TempDir(), "go-build99999", "b001", "exe")
	if err := os.MkdirAll(goBuildDir, 0755); err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(filepath.Join(os.TempDir(), "go-build99999"))
	goRunBin := filepath.Join(goBuildDir, "sunbook")
	if err := os.WriteFile(goRunBin, []byte("tmp"), 0755); err != nil {
		t.Fatal(err)
	}
	uGoRun := Updater{ExecutablePath: goRunBin}
	if _, err := uGoRun.ResolveTargetBinary(); !errors.Is(err, ErrTemporaryGoRunBinary) {
		t.Fatalf("expected ErrTemporaryGoRunBinary, got %v", err)
	}

	// 3. Read-only directory (skip when running as root).
	if os.Geteuid() != 0 && runtime.GOOS != "windows" {
		roDir := filepath.Join(t.TempDir(), "ro")
		if err := os.MkdirAll(roDir, 0755); err != nil {
			t.Fatal(err)
		}
		roBin := filepath.Join(roDir, "sunbook")
		if err := os.WriteFile(roBin, []byte("old"), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(roDir, 0555); err != nil {
			t.Fatal(err)
		}
		defer os.Chmod(roDir, 0755)
		uRO := Updater{ExecutablePath: roBin}
		if _, err := uRO.ResolveTargetBinary(); err == nil || !strings.Contains(err.Error(), "not writable") {
			t.Fatalf("expected non-writable directory error, got %v", err)
		}
	}
}

func TestDefaultVerifyBinaryExecutesStub(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell stub test")
	}
	dir := t.TempDir()
	goodStub := filepath.Join(dir, "sunbook-good")
	if err := os.WriteFile(goodStub, []byte("#!/bin/sh\necho 'SunBook 0.5.6'\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := defaultVerifyBinary(context.Background(), goodStub, "0.5.6"); err != nil {
		t.Fatalf("expected good stub to pass verification: %v", err)
	}
	if err := defaultVerifyBinary(context.Background(), goodStub, "0.5.7"); err == nil {
		t.Fatal("expected mismatched version to fail verification")
	}
}
