package updater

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

func generateTestKeypair(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return pub, priv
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

	mixed := fmt.Sprintf("%s  sunbook_0.5.6_darwin_arm64.tar.gz\n%s  sunbook_0.5.7_linux_amd64.tar.gz\n", validHash, validHash2)
	if _, _, err := ParseSHA256Sums(mixed, DefaultRepoURL); err == nil {
		t.Fatal("expected inconsistent versions error")
	}

	dup := fmt.Sprintf("%s  sunbook_0.5.6_darwin_arm64.tar.gz\n%s  sunbook_0.5.6_darwin_arm64.tar.gz\n", validHash, validHash2)
	if _, _, err := ParseSHA256Sums(dup, DefaultRepoURL); err == nil {
		t.Fatal("expected duplicate platform error")
	}

	badHash := "not-a-hash  sunbook_0.5.6_darwin_arm64.tar.gz\n"
	if _, _, err := ParseSHA256Sums(badHash, DefaultRepoURL); err == nil {
		t.Fatal("expected invalid SHA-256 error")
	}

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

	u := Updater{
		RepoURL:             DefaultRepoURL,
		AutoFallbackGHProxy: true,
		GOOS:                goos,
		GOARCH:              goarch,
		Client: &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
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
	if rel.Version != "0.5.6" || rel.Tag != "v0.5.6" || rel.Route != RouteDirect || !rel.ChecksumTrusted {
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
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "sunbook" {
		t.Fatalf("unexpected leftover files in %s: %v", dir, entries)
	}
}

func TestUntrustedProxyManifestBlocksApplyBeforeVerifyBinary(t *testing.T) {
	goos, goarch := "darwin", "arm64"
	binPayload := append(fakeMagicForOS(goos), []byte("untrusted-proxy-payload")...)
	archive := buildTarGz(t, tarEntry{name: "sunbook", body: binPayload})
	archiveHash := sha256Hex(archive)
	archiveName := fmt.Sprintf("sunbook_0.5.6_%s_%s.tar.gz", goos, goarch)
	sumsBody := fmt.Sprintf("%s  %s\n", archiveHash, archiveName)

	archiveRequested := false
	verifyCalled := false
	u := Updater{
		RepoURL:             DefaultRepoURL,
		UseGHProxy:          false,
		AutoFallbackGHProxy: true,
		GOOS:                goos,
		GOARCH:              goarch,
		Client: &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				urlStr := r.URL.String()
				if !strings.HasPrefix(urlStr, GHProxyPrefix) {
					return nil, errors.New("dial tcp: i/o timeout")
				}
				inner := strings.TrimPrefix(urlStr, GHProxyPrefix)
				switch inner {
				case DefaultRepoURL + "/releases/latest/download/SHA256SUMS":
					return makeResponse(r, http.StatusOK, []byte(sumsBody), nil), nil
				case DefaultRepoURL + "/releases/download/v0.5.6/" + archiveName:
					archiveRequested = true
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
	u.VerifyBinary = func(context.Context, string, string) error {
		verifyCalled = true
		return nil
	}

	rel, err := u.CheckLatest(context.Background())
	if err != nil {
		t.Fatalf("CheckLatest should still report read-only fallback release: %v", err)
	}
	if rel.Route != RouteGHProxyFallback {
		t.Fatalf("rel.Route = %q, want %q", rel.Route, RouteGHProxyFallback)
	}
	if rel.ChecksumTrusted || rel.SignatureVerified {
		t.Fatalf("expected untrusted manifest when fetched via gh-proxy without signing key: %+v", rel)
	}
	if rel.UntrustedReason == "" {
		t.Fatal("expected UntrustedReason explanation")
	}

	_, err = u.Apply(context.Background(), rel, "0.5.5", nil)
	if !errors.Is(err, ErrUntrustedManifest) {
		t.Fatalf("expected ErrUntrustedManifest, got %v", err)
	}
	if archiveRequested {
		t.Fatal("Apply must refuse untrusted manifest before downloading archive")
	}
	if verifyCalled {
		t.Fatal("Apply must never execute VerifyBinary on an untrusted manifest")
	}
	got, _ := os.ReadFile(targetBin)
	if string(got) != "old-binary" {
		t.Fatal("original binary modified despite untrusted manifest")
	}
}

func TestSignedManifestAllowsProxyFallbackAndRejectsTamperedSignature(t *testing.T) {
	pub, priv := generateTestKeypair(t)
	otherPub, _ := generateTestKeypair(t)

	goos, goarch := "darwin", "arm64"
	binPayload := append(fakeMagicForOS(goos), []byte("signed-proxy-payload")...)
	archive := buildTarGz(t, tarEntry{name: "sunbook", body: binPayload})
	archiveHash := sha256Hex(archive)
	archiveName := fmt.Sprintf("sunbook_0.5.6_%s_%s.tar.gz", goos, goarch)
	sumsBody := []byte(fmt.Sprintf("%s  %s\n", archiveHash, archiveName))
	sigBody, err := SignManifest(priv, sumsBody)
	if err != nil {
		t.Fatal(err)
	}

	var requests []string
	tamperSig := false
	u := Updater{
		RepoURL:             DefaultRepoURL,
		UseGHProxy:          false,
		AutoFallbackGHProxy: true,
		ReleasePublicKey:    pub,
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
					return makeResponse(r, http.StatusOK, sumsBody, nil), nil
				case DefaultRepoURL + "/releases/download/v0.5.6/SHA256SUMS.sig":
					if tamperSig {
						badSig, _ := SignManifest(priv, []byte("different-manifest"))
						return makeResponse(r, http.StatusOK, []byte(badSig), nil), nil
					}
					return makeResponse(r, http.StatusOK, []byte(sigBody), nil), nil
				case "https://raw.githubusercontent.com/Sunmedalia/SunBook/v0.5.6/docs/releases/v0.5.6.md":
					return makeResponse(r, http.StatusOK, []byte("signed fallback notes"), nil), nil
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
	verifyCalls := 0
	u.VerifyBinary = func(context.Context, string, string) error {
		verifyCalls++
		return nil
	}

	// 1. Tampered signature must fail verification before Apply executes VerifyBinary.
	tamperSig = true
	badRel, err := u.CheckLatest(context.Background())
	if err != nil {
		t.Fatalf("CheckLatest with bad sig returned unexpected err: %v", err)
	}
	if badRel.ChecksumTrusted || badRel.SignatureVerified {
		t.Fatalf("tampered signature must not be trusted: %+v", badRel)
	}
	if _, err := u.Apply(context.Background(), badRel, "0.5.5", nil); !errors.Is(err, ErrUntrustedManifest) {
		t.Fatalf("expected ErrUntrustedManifest for tampered sig, got %v", err)
	}
	if verifyCalls != 0 {
		t.Fatal("VerifyBinary executed despite tampered signature")
	}

	// 2. Valid signature succeeds end-to-end via gh-proxy fallback.
	tamperSig = false
	requests = nil
	rel, err := u.CheckLatest(context.Background())
	if err != nil {
		t.Fatalf("CheckLatest with signed fallback failed: %v", err)
	}
	if rel.Route != RouteGHProxyFallback || !rel.ChecksumTrusted || !rel.SignatureVerified {
		t.Fatalf("expected verified signed fallback release, got %+v", rel)
	}
	if rel.Notes != "signed fallback notes" {
		t.Fatalf("expected signed fallback notes, got %q", rel.Notes)
	}

	// 3. Re-verifying against a wrong public key in Apply must reject.
	uWrongKey := u
	uWrongKey.ReleasePublicKey = otherPub
	if _, err := uWrongKey.Apply(context.Background(), rel, "0.5.5", nil); !errors.Is(err, ErrUntrustedManifest) {
		t.Fatalf("expected ErrUntrustedManifest with mismatched pubkey, got %v", err)
	}

	res, err := u.Apply(context.Background(), rel, "0.5.5", nil)
	if err != nil {
		t.Fatalf("Apply with signed fallback failed: %v", err)
	}
	if res.Route != RouteGHProxyFallback {
		t.Fatalf("res.Route = %q, want %q", res.Route, RouteGHProxyFallback)
	}
	if verifyCalls != 1 {
		t.Fatalf("expected VerifyBinary called once, got %d", verifyCalls)
	}
	directArchiveCalls := 0
	for _, reqURL := range requests {
		if reqURL == DefaultRepoURL+"/releases/download/v0.5.6/"+archiveName {
			directArchiveCalls++
		}
	}
	if directArchiveCalls != 0 {
		t.Fatalf("expected Apply to reuse gh-proxy after signed fallback check, saw %d direct archive calls", directArchiveCalls)
	}
}

func TestUseGHProxyWithDirectTrustedChecksumDownloadsArchiveViaProxy(t *testing.T) {
	goos, goarch := "linux", "amd64"
	binPayload := append(fakeMagicForOS(goos), []byte("proxy-archive-payload")...)
	archive := buildTarGz(t, tarEntry{name: "sunbook", body: binPayload})
	archiveHash := sha256Hex(archive)
	archiveName := fmt.Sprintf("sunbook_0.5.6_%s_%s.tar.gz", goos, goarch)
	sumsBody := fmt.Sprintf("%s  %s\n", archiveHash, archiveName)

	var seenArchiveURL string
	u := Updater{
		RepoURL:             DefaultRepoURL,
		UseGHProxy:          true,
		AutoFallbackGHProxy: true,
		GOOS:                goos,
		GOARCH:              goarch,
		Client: &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch r.URL.String() {
				case DefaultRepoURL + "/releases/latest/download/SHA256SUMS":
					return makeResponse(r, http.StatusOK, []byte(sumsBody), nil), nil
				case GHProxyPrefix + DefaultRepoURL + "/releases/download/v0.5.6/" + archiveName:
					seenArchiveURL = r.URL.String()
					return makeResponse(r, http.StatusOK, archive, nil), nil
				default:
					return makeResponse(r, http.StatusNotFound, nil, nil), nil
				}
			}),
		},
	}

	dir := t.TempDir()
	targetBin := filepath.Join(dir, "sunbook")
	if err := os.WriteFile(targetBin, []byte("old"), 0755); err != nil {
		t.Fatal(err)
	}
	u.ExecutablePath = targetBin
	u.VerifyBinary = func(context.Context, string, string) error { return nil }

	rel, err := u.CheckLatest(context.Background())
	if err != nil {
		t.Fatalf("CheckLatest failed: %v", err)
	}
	if !rel.ChecksumTrusted || rel.Route != RouteDirect {
		t.Fatalf("expected direct trusted SHA256SUMS, got %+v", rel)
	}

	res, err := u.Apply(context.Background(), rel, "0.5.5", nil)
	if err != nil {
		t.Fatalf("Apply failed: %v", err)
	}
	if res.Route != RouteGHProxy || !strings.HasPrefix(seenArchiveURL, GHProxyPrefix) {
		t.Fatalf("expected archive downloaded via gh-proxy, route=%q url=%q", res.Route, seenArchiveURL)
	}
}

func TestDownloadFallbackPreservesDirectSHA256(t *testing.T) {
	goos, goarch := "linux", "amd64"
	binPayload := append(fakeMagicForOS(goos), []byte("verified-archive-bytes")...)
	archive := buildTarGz(t, tarEntry{name: "sunbook", body: binPayload})
	archiveHash := sha256Hex(archive)
	archiveName := fmt.Sprintf("sunbook_0.5.6_%s_%s.tar.gz", goos, goarch)
	sumsBody := fmt.Sprintf("%s  %s\n", archiveHash, archiveName)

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
	if rel.Route != RouteDirect || !rel.ChecksumTrusted {
		t.Fatalf("expected trusted direct check, got %+v", rel)
	}

	tampered = true
	if _, err := u.Apply(context.Background(), rel, "0.5.5", nil); err == nil || !strings.Contains(err.Error(), "SHA-256 mismatch") {
		t.Fatalf("expected SHA-256 mismatch on tampered fallback archive, got %v", err)
	}
	got, _ := os.ReadFile(targetBin)
	if string(got) != "original" {
		t.Fatal("original binary was modified on failed SHA-256")
	}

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
	pub, priv := generateTestKeypair(t)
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

	sumsBody := []byte(fmt.Sprintf("%s  sunbook_0.5.6_linux_amd64.tar.gz\n", strings.Repeat("c", 64)))
	sigBody, err := SignManifest(priv, sumsBody)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		t.Run(tc.target, func(t *testing.T) {
			calls := 0
			u := Updater{
				RepoURL:          DefaultRepoURL,
				UseGHProxy:       true,
				ReleasePublicKey: pub,
				Client: &http.Client{
					Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
						calls++
						if !strings.HasPrefix(r.URL.String(), GHProxyPrefix) {
							t.Fatalf("request bypassed gh-proxy: %s", r.URL.String())
						}
						if calls == 1 {
							return makeResponse(r, http.StatusFound, nil, http.Header{"Location": []string{tc.target}}), nil
						}
						if strings.HasSuffix(r.URL.String(), "SHA256SUMS.sig") {
							return makeResponse(r, http.StatusOK, []byte(sigBody), nil), nil
						}
						if strings.HasSuffix(r.URL.String(), "v0.5.6.md") {
							return makeResponse(r, http.StatusNotFound, nil, nil), nil
						}
						return makeResponse(r, http.StatusOK, sumsBody, nil), nil
					}),
				},
			}
			rel, err := u.CheckLatest(context.Background())
			if tc.valid && err != nil {
				t.Fatalf("expected valid redirect %q to succeed, got %v", tc.target, err)
			}
			if tc.valid && (rel.Route != RouteGHProxy || !rel.SignatureVerified || !rel.ChecksumTrusted) {
				t.Fatalf("expected verified RouteGHProxy, got %+v", rel)
			}
			if !tc.valid && err == nil {
				t.Fatalf("expected unsafe redirect %q to fail", tc.target)
			}
		})
	}
}

func TestCheckLatestBothRoutesFailAnd404DoesNotFallback(t *testing.T) {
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
		Version:         "0.5.6",
		Tag:             "v0.5.6",
		RepoURL:         DefaultRepoURL,
		Route:           RouteDirect,
		ChecksumTrusted: true,
		Platforms: map[string]PlatformAsset{
			goos + "/" + goarch: {
				OS:       goos,
				Arch:     goarch,
				Filename: archiveName,
				URL:      DefaultRepoURL + "/releases/download/v0.5.6/" + archiveName,
				SHA256:   archiveHash,
			},
		},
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

func TestApplyRejectsConcurrentTargetReplacement(t *testing.T) {
	goos, goarch := "linux", "amd64"
	bin56 := append(fakeMagicForOS(goos), []byte("sunbook-0.5.6-bytes")...)
	arch56 := buildTarGz(t, tarEntry{name: "sunbook", body: bin56})
	hash56 := sha256Hex(arch56)
	name56 := fmt.Sprintf("sunbook_0.5.6_%s_%s.tar.gz", goos, goarch)

	bin57 := append(fakeMagicForOS(goos), []byte("sunbook-0.5.7-bytes")...)
	arch57 := buildTarGz(t, tarEntry{name: "sunbook", body: bin57})
	hash57 := sha256Hex(arch57)
	name57 := fmt.Sprintf("sunbook_0.5.7_%s_%s.tar.gz", goos, goarch)

	rel56 := Release{
		Version:         "0.5.6",
		Tag:             "v0.5.6",
		RepoURL:         DefaultRepoURL,
		Route:           RouteDirect,
		ChecksumTrusted: true,
		Platforms: map[string]PlatformAsset{
			goos + "/" + goarch: {OS: goos, Arch: goarch, Filename: name56, URL: DefaultRepoURL + "/releases/download/v0.5.6/" + name56, SHA256: hash56},
		},
	}
	rel57 := Release{
		Version:         "0.5.7",
		Tag:             "v0.5.7",
		RepoURL:         DefaultRepoURL,
		Route:           RouteDirect,
		ChecksumTrusted: true,
		Platforms: map[string]PlatformAsset{
			goos + "/" + goarch: {OS: goos, Arch: goarch, Filename: name57, URL: DefaultRepoURL + "/releases/download/v0.5.7/" + name57, SHA256: hash57},
		},
	}

	dir := t.TempDir()
	targetBin := filepath.Join(dir, "sunbook")
	if err := os.WriteFile(targetBin, []byte("sunbook-0.5.5-initial"), 0755); err != nil {
		t.Fatal(err)
	}

	client := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.String() {
			case DefaultRepoURL + "/releases/download/v0.5.6/" + name56:
				return makeResponse(r, http.StatusOK, arch56, nil), nil
			case DefaultRepoURL + "/releases/download/v0.5.7/" + name57:
				return makeResponse(r, http.StatusOK, arch57, nil), nil
			default:
				return makeResponse(r, http.StatusNotFound, nil, nil), nil
			}
		}),
	}

	staged56 := make(chan struct{})
	resume56 := make(chan struct{})

	u56 := Updater{
		RepoURL:        DefaultRepoURL,
		GOOS:           goos,
		GOARCH:         goarch,
		ExecutablePath: targetBin,
		Client:         client,
		VerifyBinary:   func(context.Context, string, string) error { return nil },
		BeforeSwap: func(ctx context.Context) error {
			close(staged56)
			select {
			case <-resume56:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
	}
	u57 := Updater{
		RepoURL:        DefaultRepoURL,
		GOOS:           goos,
		GOARCH:         goarch,
		ExecutablePath: targetBin,
		Client:         client,
		VerifyBinary:   func(context.Context, string, string) error { return nil },
	}

	err56Ch := make(chan error, 1)
	go func() {
		_, err := u56.Apply(context.Background(), rel56, "0.5.5", nil)
		err56Ch <- err
	}()

	<-staged56
	if _, err := u57.Apply(context.Background(), rel57, "0.5.5", nil); err != nil {
		t.Fatalf("concurrent v0.5.7 Apply failed: %v", err)
	}
	close(resume56)

	err56 := <-err56Ch
	if !errors.Is(err56, ErrTargetChanged) {
		t.Fatalf("stale v0.5.6 Apply should fail with ErrTargetChanged, got %v", err56)
	}
	got, err := os.ReadFile(targetBin)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, bin57) {
		t.Fatalf("target binary was downgraded or corrupted; got %q", string(got))
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "sunbook" {
		t.Fatalf("leftover lock or staged files in %s: %v", dir, entries)
	}
}

func TestApplyRejectsReplacementBetweenCheckAndDownload(t *testing.T) {
	goos, goarch := "linux", "amd64"
	bin56 := append(fakeMagicForOS(goos), []byte("sunbook-0.5.6-bytes")...)
	arch56 := buildTarGz(t, tarEntry{name: "sunbook", body: bin56})
	hash56 := sha256Hex(arch56)
	name56 := fmt.Sprintf("sunbook_0.5.6_%s_%s.tar.gz", goos, goarch)
	sums56 := fmt.Sprintf("%s  %s\n", hash56, name56)

	bin57 := append(fakeMagicForOS(goos), []byte("sunbook-0.5.7-bytes")...)
	arch57 := buildTarGz(t, tarEntry{name: "sunbook", body: bin57})
	hash57 := sha256Hex(arch57)
	name57 := fmt.Sprintf("sunbook_0.5.7_%s_%s.tar.gz", goos, goarch)
	sums57 := fmt.Sprintf("%s  %s\n", hash57, name57)

	dir := t.TempDir()
	targetBin := filepath.Join(dir, "sunbook")
	if err := os.WriteFile(targetBin, []byte("sunbook-0.5.5-initial"), 0755); err != nil {
		t.Fatal(err)
	}

	downloaded56 := false
	u56 := Updater{
		RepoURL:        DefaultRepoURL,
		GOOS:           goos,
		GOARCH:         goarch,
		ExecutablePath: targetBin,
		VerifyBinary:   func(context.Context, string, string) error { return nil },
		Client: &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch r.URL.String() {
				case DefaultRepoURL + "/releases/latest/download/SHA256SUMS":
					return makeResponse(r, http.StatusOK, []byte(sums56), nil), nil
				case DefaultRepoURL + "/releases/download/v0.5.6/" + name56:
					downloaded56 = true
					return makeResponse(r, http.StatusOK, arch56, nil), nil
				default:
					return makeResponse(r, http.StatusNotFound, nil, nil), nil
				}
			}),
		},
	}
	u57 := Updater{
		RepoURL:        DefaultRepoURL,
		GOOS:           goos,
		GOARCH:         goarch,
		ExecutablePath: targetBin,
		VerifyBinary:   func(context.Context, string, string) error { return nil },
		Client: &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch r.URL.String() {
				case DefaultRepoURL + "/releases/latest/download/SHA256SUMS":
					return makeResponse(r, http.StatusOK, []byte(sums57), nil), nil
				case DefaultRepoURL + "/releases/download/v0.5.7/" + name57:
					return makeResponse(r, http.StatusOK, arch57, nil), nil
				default:
					return makeResponse(r, http.StatusNotFound, nil, nil), nil
				}
			}),
		},
	}

	// Process A checks and discovers v0.5.6 against initial v0.5.5 on disk.
	rel56, err := u56.CheckLatest(context.Background())
	if err != nil {
		t.Fatalf("CheckLatest(v0.5.6) failed: %v", err)
	}

	// Before Process A starts downloading, Process B checks and installs v0.5.7.
	rel57, err := u57.CheckLatest(context.Background())
	if err != nil {
		t.Fatalf("CheckLatest(v0.5.7) failed: %v", err)
	}
	if _, err := u57.Apply(context.Background(), rel57, "0.5.5", nil); err != nil {
		t.Fatalf("Apply(v0.5.7) failed: %v", err)
	}

	// Now Process A tries to Apply v0.5.6 -> MUST fail before downloading and keep v0.5.7.
	_, err = u56.Apply(context.Background(), rel56, "0.5.5", nil)
	if !errors.Is(err, ErrTargetChanged) {
		t.Fatalf("expected ErrTargetChanged when target replaced between CheckLatest and Apply, got %v", err)
	}
	if downloaded56 {
		t.Fatal("stale Apply should reject before downloading archive")
	}
	got, _ := os.ReadFile(targetBin)
	if !bytes.Equal(got, bin57) {
		t.Fatalf("target binary was downgraded; got %q", string(got))
	}
}

func TestApplyRejectsDowngradeOfOnDiskNewerBinaryUnlessForced(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell stub test")
	}
	goos, goarch := runtime.GOOS, runtime.GOARCH
	bin56 := append(fakeMagicForOS(goos), []byte("sunbook-0.5.6-bytes")...)
	arch56 := buildTarGz(t, tarEntry{name: "sunbook", body: bin56})
	hash56 := sha256Hex(arch56)
	name56 := fmt.Sprintf("sunbook_0.5.6_%s_%s.tar.gz", goos, goarch)
	sums56 := fmt.Sprintf("%s  %s\n", hash56, name56)

	dir := t.TempDir()
	targetBin := filepath.Join(dir, "sunbook")
	// Simulate macOS case where v0.5.7 is ALREADY installed on disk before an
	// older running v0.5.5 process even calls CheckLatest.
	if err := os.WriteFile(targetBin, []byte("#!/bin/sh\necho 'SunBook 0.5.7'\n"), 0755); err != nil {
		t.Fatal(err)
	}

	u := Updater{
		RepoURL:        DefaultRepoURL,
		GOOS:           goos,
		GOARCH:         goarch,
		ExecutablePath: targetBin,
		VerifyBinary:   func(context.Context, string, string) error { return nil },
		Client: &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch r.URL.String() {
				case DefaultRepoURL + "/releases/latest/download/SHA256SUMS":
					return makeResponse(r, http.StatusOK, []byte(sums56), nil), nil
				case DefaultRepoURL + "/releases/download/v0.5.6/" + name56:
					return makeResponse(r, http.StatusOK, arch56, nil), nil
				default:
					return makeResponse(r, http.StatusNotFound, nil, nil), nil
				}
			}),
		},
	}

	rel56, err := u.CheckLatest(context.Background())
	if err != nil {
		t.Fatalf("CheckLatest failed: %v", err)
	}

	// Default (AllowDowngrade=false) MUST refuse replacing on-disk v0.5.7 with v0.5.6.
	if _, err := u.Apply(context.Background(), rel56, "0.5.5", nil); !errors.Is(err, ErrTargetChanged) {
		t.Fatalf("expected ErrTargetChanged refusing downgrade of on-disk v0.5.7, got %v", err)
	}

	// Explicit --force (AllowDowngrade=true) preserves intentional downgrade/reinstall.
	uForce := u
	uForce.AllowDowngrade = true
	if _, err := uForce.Apply(context.Background(), rel56, "0.5.5", nil); err != nil {
		t.Fatalf("expected AllowDowngrade=true to allow explicit downgrade: %v", err)
	}
	got, _ := os.ReadFile(targetBin)
	if !bytes.Equal(got, bin56) {
		t.Fatalf("expected forced downgrade to install v0.5.6")
	}
}

func TestResolveTargetBinaryGuards(t *testing.T) {
	uDel := Updater{ExecutablePath: "/usr/local/bin/sunbook (deleted)"}
	if _, err := uDel.ResolveTargetBinary(); !errors.Is(err, ErrExecutableReplaced) {
		t.Fatalf("expected ErrExecutableReplaced, got %v", err)
	}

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

func TestEmbeddedReleasePublicKeyVerifiesSignedProxyUpdate(t *testing.T) {
	pub, priv := generateTestKeypair(t)
	prevHex := defaultReleasePublicKeyHex
	defaultReleasePublicKeyHex = hex.EncodeToString(pub)
	t.Cleanup(func() { defaultReleasePublicKeyHex = prevHex })

	goos, goarch := "linux", "amd64"
	binPayload := append(fakeMagicForOS(goos), []byte("embedded-key-0.5.6")...)
	archive := buildTarGz(t, tarEntry{name: "sunbook", body: binPayload})
	archiveHash := sha256Hex(archive)
	archiveName := fmt.Sprintf("sunbook_0.5.6_%s_%s.tar.gz", goos, goarch)
	sumsBody := []byte(fmt.Sprintf("%s  %s\n", archiveHash, archiveName))
	sigBody, err := SignManifest(priv, sumsBody)
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	targetBin := filepath.Join(dir, "sunbook")
	if err := os.WriteFile(targetBin, []byte("old-0.5.5"), 0755); err != nil {
		t.Fatal(err)
	}

	// Note ReleasePublicKey is nil: updater relies solely on defaultReleasePublicKeyHex
	// injected by package_release.py -ldflags.
	u := Updater{
		RepoURL:             DefaultRepoURL,
		UseGHProxy:          true,
		AutoFallbackGHProxy: true,
		GOOS:                goos,
		GOARCH:              goarch,
		ExecutablePath:      targetBin,
		VerifyBinary:        func(context.Context, string, string) error { return nil },
		Client: &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if !strings.HasPrefix(r.URL.String(), GHProxyPrefix) {
					return nil, errors.New("direct GitHub blocked")
				}
				inner := strings.TrimPrefix(r.URL.String(), GHProxyPrefix)
				switch inner {
				case DefaultRepoURL + "/releases/latest/download/SHA256SUMS":
					return makeResponse(r, http.StatusOK, sumsBody, nil), nil
				case DefaultRepoURL + "/releases/download/v0.5.6/SHA256SUMS.sig":
					return makeResponse(r, http.StatusOK, []byte(sigBody), nil), nil
				case DefaultRepoURL + "/releases/download/v0.5.6/" + archiveName:
					return makeResponse(r, http.StatusOK, archive, nil), nil
				default:
					return makeResponse(r, http.StatusNotFound, nil, nil), nil
				}
			}),
		},
	}

	rel, err := u.CheckLatest(context.Background())
	if err != nil {
		t.Fatalf("CheckLatest with embedded pubkey failed: %v", err)
	}
	if !rel.SignatureVerified || !rel.ChecksumTrusted || rel.Route != RouteGHProxy {
		t.Fatalf("expected verified gh-proxy release via embedded pubkey, got %+v", rel)
	}
	res, err := u.Apply(context.Background(), rel, "0.5.5", nil)
	if err != nil {
		t.Fatalf("Apply with embedded pubkey failed: %v", err)
	}
	if res.Route != RouteGHProxy {
		t.Fatalf("res.Route = %q, want %q", res.Route, RouteGHProxy)
	}
}
