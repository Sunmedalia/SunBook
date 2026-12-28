// Package updater synchronizes SunBook with GitHub Releases, supporting
// direct HTTPS downloads with automatic gh-proxy.com fallback, mandatory
// SHA-256 verification, strict archive & binary validation, and atomic
// executable replacement.
package updater

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultRepoURL is the canonical GitHub repository hosting SunBook releases.
	DefaultRepoURL = "https://github.com/Sunmedalia/SunBook"
	// GHProxyPrefix is the optional GitHub mirror prefix used when gh-proxy is enabled.
	GHProxyPrefix = "https://gh-proxy.com/"

	maxChecksumBytes       = 1 << 20   // 1 MiB
	maxSignatureBytes      = 4 << 10   // 4 KiB
	maxNotesBytes          = 256 << 10 // 256 KiB
	maxReleaseArchiveBytes = 128 << 20 // 128 MiB

	metadataTimeout = 20 * time.Second
	notesTimeout    = 5 * time.Second
	downloadTimeout = 3 * time.Minute
	verifyTimeout   = 5 * time.Second
)

var (
	// ErrExecutableReplaced indicates the currently running binary was already
	// unlinked/replaced on disk (common on Linux after an earlier update).
	ErrExecutableReplaced = errors.New("current executable has already been replaced on disk; restart SunBook first")
	// ErrTemporaryGoRunBinary indicates the process is running from a temporary
	// `go run` build directory that should not be self-updated in place.
	ErrTemporaryGoRunBinary = errors.New("cannot self-update a temporary 'go run' binary; install sunbook first")
	// ErrTargetChanged indicates the target executable was modified or replaced
	// on disk by another process while an update was in progress.
	ErrTargetChanged = errors.New("target executable changed on disk during update; re-check for updates before retrying")

	errUnsafeRedirect = errors.New("unsafe update redirect")
	errSizeLimit      = errors.New("update download exceeds size limit")

	archiveNamePattern = regexp.MustCompile(`^sunbook_([0-9]+\.[0-9]+\.[0-9]+)_([a-z0-9]+)_([a-z0-9]+)\.(tar\.gz|zip)$`)
	repoSegmentPattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

	renameBinary = defaultRenameBinary

	defaultUpdateTransport = &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   8 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		TLSHandshakeTimeout:   8 * time.Second,
		ResponseHeaderTimeout: 12 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          4,
		IdleConnTimeout:       30 * time.Second,
	}
)

// Route describes the network path used to fetch GitHub Release artifacts.
type Route string

const (
	RouteDirect          Route = "direct"
	RouteGHProxy         Route = "gh-proxy"
	RouteGHProxyFallback Route = "gh-proxy-fallback"
)

// Label returns a concise human-readable description of the network route.
func (r Route) Label() string {
	switch r {
	case RouteGHProxy:
		return "gh-proxy.com"
	case RouteGHProxyFallback:
		return "gh-proxy.com (fallback)"
	default:
		return "Direct GitHub"
	}
}

// ProgressStage identifies the active phase of an online update.
type ProgressStage string

const (
	StageChecking    ProgressStage = "checking"
	StageDownloading ProgressStage = "downloading"
	StageVerifying   ProgressStage = "verifying"
	StageValidating  ProgressStage = "validating"
	StageReplacing   ProgressStage = "replacing"
)

// Progress reports incremental update progress for UI or CLI feedback.
type Progress struct {
	Stage      ProgressStage
	Downloaded int64
	Total      int64 // -1 when Content-Length is unknown
	Route      Route
}

// PlatformAsset describes one prebuilt SunBook release archive and its SHA-256 digest.
type PlatformAsset struct {
	OS       string
	Arch     string
	Filename string
	URL      string
	SHA256   string
}

// Release captures the latest SunBook release discovered from GitHub.
type Release struct {
	Version           string
	Tag               string
	RepoURL           string
	ReleaseURL        string
	Notes             string
	Platforms         map[string]PlatformAsset
	Route             Route
	DirectError       string
	ChecksumTrusted   bool
	SignatureVerified bool
	UntrustedReason   string
	manifestBytes     []byte
	signatureBytes    []byte
	checkedTargetPath string
	checkedTargetID   *BinaryIdentity
}

// AssetFor returns the downloadable archive matching goos/goarch.
func (r Release) AssetFor(goos, goarch string) (PlatformAsset, bool) {
	if len(r.Platforms) == 0 {
		return PlatformAsset{}, false
	}
	art, ok := r.Platforms[goos+"/"+goarch]
	return art, ok
}

// CurrentAsset returns the downloadable archive for the running host platform.
func (r Release) CurrentAsset() (PlatformAsset, bool) {
	return r.AssetFor(runtime.GOOS, runtime.GOARCH)
}

// SupportedPlatforms returns sorted "os/arch" keys available in this release.
func (r Release) SupportedPlatforms() []string {
	if len(r.Platforms) == 0 {
		return nil
	}
	out := make([]string, 0, len(r.Platforms))
	for k := range r.Platforms {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// HasUpdateFrom reports whether this release is strictly newer than currentVersion.
func (r Release) HasUpdateFrom(currentVersion string) bool {
	return HasUpdate(currentVersion, r.Version)
}

// ApplyResult summarizes a completed binary replacement on disk.
type ApplyResult struct {
	FromVersion string
	ToVersion   string
	TargetPath  string
	SHA256      string
	Route       Route
	DirectError string
}

// Updater checks GitHub Releases and performs verified, atomic binary updates.
type Updater struct {
	RepoURL                     string
	Client                      *http.Client
	UseGHProxy                  bool
	AutoFallbackGHProxy         bool
	GOOS                        string
	GOARCH                      string
	ExecutablePath              string
	ReleasePublicKey            ed25519.PublicKey
	AdditionalReleasePublicKeys []ed25519.PublicKey
	AllowSameVersion            bool
	AllowDowngrade              bool
	RunningBinaryID             *BinaryIdentity
	VerifyBinary                func(ctx context.Context, path, expectedVersion string) error
	ReadBinaryVersion           func(ctx context.Context, path string) (string, error)
	BeforeSwap                  func(ctx context.Context) error
}

// New returns an Updater configured with direct-first + automatic gh-proxy.com fallback.
func New(useGHProxy bool) Updater {
	return Updater{
		RepoURL:             DefaultRepoURL,
		UseGHProxy:          useGHProxy,
		AutoFallbackGHProxy: true,
	}
}

type httpStatusError struct {
	Code int
}

func (e *httpStatusError) Error() string {
	return fmt.Sprintf("GitHub download: HTTP %d", e.Code)
}

// ParseSemver parses a semantic version string (with optional "v" prefix and prerelease).
func ParseSemver(v string) (major, minor, patch int, pre string, ok bool) {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	core, pre, _ := strings.Cut(v, "-")
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return 0, 0, 0, "", false
	}
	var err error
	if major, err = strconv.Atoi(parts[0]); err != nil || major < 0 {
		return 0, 0, 0, "", false
	}
	if minor, err = strconv.Atoi(parts[1]); err != nil || minor < 0 {
		return 0, 0, 0, "", false
	}
	if patch, err = strconv.Atoi(parts[2]); err != nil || patch < 0 {
		return 0, 0, 0, "", false
	}
	return major, minor, patch, pre, true
}

// CompareSemver compares two semantic version strings following SemVer 2.0.0 rules.
func CompareSemver(a, b string) int {
	amaj, amin, apat, apre, aok := ParseSemver(a)
	bmaj, bmin, bpat, bpre, bok := ParseSemver(b)
	if !aok || !bok {
		return strings.Compare(strings.TrimSpace(a), strings.TrimSpace(b))
	}
	if amaj != bmaj {
		return cmp.Compare(amaj, bmaj)
	}
	if amin != bmin {
		return cmp.Compare(amin, bmin)
	}
	if apat != bpat {
		return cmp.Compare(apat, bpat)
	}
	if apre == bpre {
		return 0
	}
	if apre == "" {
		return 1
	}
	if bpre == "" {
		return -1
	}
	ap, bp := strings.Split(apre, "."), strings.Split(bpre, ".")
	for i := 0; i < len(ap) && i < len(bp); i++ {
		if ap[i] == bp[i] {
			continue
		}
		an, aerr := strconv.Atoi(ap[i])
		bn, berr := strconv.Atoi(bp[i])
		switch {
		case aerr == nil && berr == nil:
			return cmp.Compare(an, bn)
		case aerr == nil:
			return -1
		case berr == nil:
			return 1
		default:
			return strings.Compare(ap[i], bp[i])
		}
	}
	return cmp.Compare(len(ap), len(bp))
}

// HasUpdate reports whether latest is strictly newer than current.
func HasUpdate(current, latest string) bool {
	if strings.TrimSpace(current) == "" || strings.TrimSpace(latest) == "" {
		return false
	}
	return CompareSemver(latest, current) > 0
}

func (u Updater) targetOS() string {
	if u.GOOS != "" {
		return u.GOOS
	}
	return runtime.GOOS
}

func (u Updater) targetArch() string {
	if u.GOARCH != "" {
		return u.GOARCH
	}
	return runtime.GOARCH
}

func (u Updater) repoInfo() (canonicalURL, owner, repo string, err error) {
	raw := strings.TrimSpace(u.RepoURL)
	if raw == "" {
		raw = DefaultRepoURL
	}
	return parseGitHubRepo(raw)
}

func parseGitHubRepo(raw string) (canonicalURL, owner, repo string, err error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host != "github.com" || u.User != nil || u.Port() != "" || u.RawQuery != "" || u.Fragment != "" {
		return "", "", "", errors.New("update repository must be an HTTPS github.com/<owner>/<repo> URL")
	}
	trimmed := strings.Trim(u.Path, "/")
	parts := strings.Split(trimmed, "/")
	if len(parts) != 2 {
		return "", "", "", errors.New("update repository must be an HTTPS github.com/<owner>/<repo> URL")
	}
	owner, repo = parts[0], strings.TrimSuffix(parts[1], ".git")
	if !validRepoSegment(owner) || !validRepoSegment(repo) {
		return "", "", "", errors.New("update repository contains invalid owner or repo name")
	}
	return fmt.Sprintf("https://github.com/%s/%s", owner, repo), owner, repo, nil
}

func validRepoSegment(seg string) bool {
	return seg != "" && seg != "." && seg != ".." && repoSegmentPattern.MatchString(seg)
}

func allowedGitHubURL(raw string, allowAPI bool) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || u.Fragment != "" {
		return false
	}
	switch u.Host {
	case "github.com", "raw.githubusercontent.com", "objects.githubusercontent.com", "release-assets.githubusercontent.com":
		return true
	case "api.github.com":
		return allowAPI
	}
	return false
}

func validSHA256Hex(raw string) bool {
	if len(raw) != 64 {
		return false
	}
	_, err := hex.DecodeString(raw)
	return err == nil
}

// ParseSHA256Sums parses a GitHub Release SHA256SUMS file and returns the
// verified release version alongside its platform asset map.
func ParseSHA256Sums(contents, repoURL string) (string, map[string]PlatformAsset, error) {
	canonicalRepo, _, _, err := parseGitHubRepo(repoURL)
	if err != nil {
		return "", nil, err
	}
	var releaseVersion string
	platforms := make(map[string]PlatformAsset)
	for _, rawLine := range strings.Split(contents, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		digest := strings.ToLower(strings.TrimSpace(fields[0]))
		name := strings.TrimPrefix(strings.TrimPrefix(fields[1], "*"), "./")
		matches := archiveNamePattern.FindStringSubmatch(name)
		if matches == nil {
			continue
		}
		if !validSHA256Hex(digest) {
			return "", nil, fmt.Errorf("invalid SHA-256 digest for %s", name)
		}
		ver, goos, goarch, ext := matches[1], matches[2], matches[3], matches[4]
		if (goos == "windows" && ext != "zip") || (goos != "windows" && ext != "tar.gz") {
			continue
		}
		if releaseVersion == "" {
			releaseVersion = ver
		} else if releaseVersion != ver {
			return "", nil, fmt.Errorf("SHA256SUMS contains inconsistent release versions (%s and %s)", releaseVersion, ver)
		}
		key := goos + "/" + goarch
		if _, dup := platforms[key]; dup {
			return "", nil, fmt.Errorf("SHA256SUMS contains duplicate entry for %s", key)
		}
		platforms[key] = PlatformAsset{
			OS:       goos,
			Arch:     goarch,
			Filename: name,
			URL:      fmt.Sprintf("%s/releases/download/v%s/%s", canonicalRepo, ver, name),
			SHA256:   digest,
		}
	}
	if releaseVersion == "" || len(platforms) == 0 {
		return "", nil, errors.New("SHA256SUMS did not contain any valid SunBook release archives")
	}
	return releaseVersion, platforms, nil
}

func shouldFallbackToGHProxy(ctx context.Context, err error) bool {
	if err == nil || ctx.Err() != nil {
		return false
	}
	if errors.Is(err, errUnsafeRedirect) || errors.Is(err, errSizeLimit) {
		return false
	}
	var statusErr *httpStatusError
	if errors.As(err, &statusErr) {
		switch statusErr.Code {
		case http.StatusForbidden, http.StatusRequestTimeout, http.StatusTooManyRequests:
			return true
		default:
			return statusErr.Code >= 500
		}
	}
	return true
}

func (u Updater) doDownload(ctx context.Context, rawURL string, limit int64, timeout time.Duration, useGHProxy, allowAPI bool, extraHeaders map[string]string, onChunk func(downloaded, total int64)) ([]byte, error) {
	if !allowedGitHubURL(rawURL, allowAPI && !useGHProxy) {
		return nil, errors.New("update sources must use HTTPS GitHub URLs")
	}
	target := rawURL
	if useGHProxy {
		target = GHProxyPrefix + rawURL
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "SunBook-Updater/1")
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}

	var client http.Client
	if u.Client != nil {
		client = *u.Client
	} else {
		client = http.Client{
			Transport: defaultUpdateTransport,
		}
	}
	client.Timeout = timeout
	client.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("too many update redirects")
		}
		next := r.URL.String()
		if useGHProxy {
			if allowedGitHubURL(next, false) {
				parsed, parseErr := url.Parse(GHProxyPrefix + next)
				if parseErr != nil {
					return errUnsafeRedirect
				}
				r.URL = parsed
				r.Host = ""
				return nil
			}
			if strings.HasPrefix(next, GHProxyPrefix) && allowedGitHubURL(strings.TrimPrefix(next, GHProxyPrefix), false) {
				return nil
			}
		} else if allowedGitHubURL(next, allowAPI) {
			return nil
		}
		return errUnsafeRedirect
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, &httpStatusError{Code: resp.StatusCode}
	}
	total := resp.ContentLength
	if total > limit {
		return nil, errSizeLimit
	}
	var out bytes.Buffer
	if total > 0 && total <= 32<<20 {
		out.Grow(int(total))
	}
	buf := make([]byte, 32*1024)
	var downloaded int64
	lastReport := time.Time{}
	if onChunk != nil {
		onChunk(0, total)
		lastReport = time.Now()
	}
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			downloaded += int64(n)
			if downloaded > limit {
				return nil, errSizeLimit
			}
			out.Write(buf[:n])
			if onChunk != nil && (readErr == io.EOF || time.Since(lastReport) >= 80*time.Millisecond) {
				onChunk(downloaded, total)
				lastReport = time.Now()
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return nil, readErr
		}
	}
	if onChunk != nil {
		onChunk(downloaded, total)
	}
	return out.Bytes(), nil
}

func (u Updater) fetchWithFallback(ctx context.Context, rawURL string, limit int64, timeout time.Duration, preferProxy bool, onChunk func(route Route, downloaded, total int64)) ([]byte, Route, string, error) {
	if u.UseGHProxy {
		data, err := u.doDownload(ctx, rawURL, limit, timeout, true, false, nil, func(dl, tot int64) {
			if onChunk != nil {
				onChunk(RouteGHProxy, dl, tot)
			}
		})
		return data, RouteGHProxy, "", err
	}
	if preferProxy && u.AutoFallbackGHProxy {
		data, err := u.doDownload(ctx, rawURL, limit, timeout, true, false, nil, func(dl, tot int64) {
			if onChunk != nil {
				onChunk(RouteGHProxyFallback, dl, tot)
			}
		})
		return data, RouteGHProxyFallback, "", err
	}
	data, directErr := u.doDownload(ctx, rawURL, limit, timeout, false, false, nil, func(dl, tot int64) {
		if onChunk != nil {
			onChunk(RouteDirect, dl, tot)
		}
	})
	if directErr == nil {
		return data, RouteDirect, "", nil
	}
	if !u.AutoFallbackGHProxy || !shouldFallbackToGHProxy(ctx, directErr) {
		return nil, RouteDirect, "", directErr
	}
	proxyData, proxyErr := u.doDownload(ctx, rawURL, limit, timeout, true, false, nil, func(dl, tot int64) {
		if onChunk != nil {
			onChunk(RouteGHProxyFallback, dl, tot)
		}
	})
	if proxyErr != nil {
		return nil, RouteGHProxyFallback, directErr.Error(), fmt.Errorf("direct GitHub failed (%v); gh-proxy fallback failed: %w", directErr, proxyErr)
	}
	return proxyData, RouteGHProxyFallback, directErr.Error(), nil
}

// CheckLatest fetches the latest SunBook GitHub Release manifest (SHA256SUMS)
// and best-effort release notes. When a release signing public key is
// configured, SHA256SUMS.sig is verified with Ed25519 before marking the
// manifest trusted. Until signing is configured, SHA256SUMS is always attempted
// directly from GitHub HTTPS first so gh-proxy downloads still verify against
// a GitHub-authenticated digest; if only an unverified proxy manifest is
// reachable, CheckLatest reports ChecksumTrusted=false and Apply refuses to
// install.
func (u Updater) CheckLatest(ctx context.Context) (Release, error) {
	canonicalRepo, owner, repo, err := u.repoInfo()
	if err != nil {
		return Release{}, err
	}
	pubKeys, err := u.effectiveReleasePublicKeys()
	if err != nil {
		return Release{}, err
	}
	sumsURL := canonicalRepo + "/releases/latest/download/SHA256SUMS"

	var (
		sumsBytes         []byte
		sigBytes          []byte
		route             Route
		directErrStr      string
		checksumTrusted   bool
		signatureVerified bool
		untrustedReason   string
	)

	if len(pubKeys) > 0 {
		sumsBytes, route, directErrStr, err = u.fetchWithFallback(ctx, sumsURL, maxChecksumBytes, metadataTimeout, false, nil)
		if err != nil {
			return Release{}, err
		}
	} else {
		// Without a pinned release signing key, only a direct HTTPS fetch from
		// github.com authenticates SHA256SUMS. Try direct first even when
		// UseGHProxy is enabled so large archive downloads can still use
		// gh-proxy safely against a direct GitHub checksum.
		var directErr error
		sumsBytes, directErr = u.doDownload(ctx, sumsURL, maxChecksumBytes, metadataTimeout, false, false, nil, nil)
		if directErr == nil {
			route = RouteDirect
			checksumTrusted = true
		} else if (u.UseGHProxy || u.AutoFallbackGHProxy) && shouldFallbackToGHProxy(ctx, directErr) {
			proxyBytes, proxyErr := u.doDownload(ctx, sumsURL, maxChecksumBytes, metadataTimeout, true, false, nil, nil)
			if proxyErr != nil {
				return Release{}, fmt.Errorf("direct GitHub failed (%v); gh-proxy fallback failed: %w", directErr, proxyErr)
			}
			sumsBytes = proxyBytes
			directErrStr = directErr.Error()
			if u.UseGHProxy {
				route = RouteGHProxy
			} else {
				route = RouteGHProxyFallback
			}
			checksumTrusted = false
			untrustedReason = fmt.Sprintf("SHA256SUMS was fetched via gh-proxy.com without a verified SunBook release signature (direct GitHub error: %s)", directErrStr)
		} else {
			return Release{}, directErr
		}
	}

	ver, platforms, err := ParseSHA256Sums(string(sumsBytes), canonicalRepo)
	if err != nil {
		return Release{}, err
	}

	if len(pubKeys) > 0 {
		sigURL := fmt.Sprintf("%s/releases/download/v%s/SHA256SUMS.sig", canonicalRepo, ver)
		preferProxy := route != RouteDirect
		fetchedSig, _, _, sigErr := u.fetchWithFallback(ctx, sigURL, maxSignatureBytes, metadataTimeout, preferProxy, nil)
		if sigErr != nil {
			checksumTrusted = false
			signatureVerified = false
			untrustedReason = fmt.Sprintf("release signature SHA256SUMS.sig could not be fetched (%v)", sigErr)
		} else if verifyErr := VerifyManifestSignatureAny(pubKeys, sumsBytes, fetchedSig); verifyErr != nil {
			checksumTrusted = false
			signatureVerified = false
			untrustedReason = fmt.Sprintf("release signature verification failed: %v", verifyErr)
		} else {
			sigBytes = fetchedSig
			signatureVerified = true
			checksumTrusted = true
		}
	}

	rel := Release{
		Version:           ver,
		Tag:               "v" + ver,
		RepoURL:           canonicalRepo,
		ReleaseURL:        fmt.Sprintf("%s/releases/tag/v%s", canonicalRepo, ver),
		Platforms:         platforms,
		Route:             route,
		DirectError:       directErrStr,
		ChecksumTrusted:   checksumTrusted,
		SignatureVerified: signatureVerified,
		UntrustedReason:   untrustedReason,
		manifestBytes:     append([]byte(nil), sumsBytes...),
		signatureBytes:    append([]byte(nil), sigBytes...),
	}
	if _, resolved, rerr := u.resolveExecutablePaths(); rerr == nil {
		if id, idErr := captureTargetIdentity(resolved); idErr == nil {
			rel.checkedTargetPath = resolved
			rel.checkedTargetID = &id
		}
	}
	rel.Notes = u.fetchReleaseNotes(ctx, owner, repo, ver, u.UseGHProxy || route != RouteDirect)
	return rel, nil
}

func (u Updater) fetchReleaseNotes(ctx context.Context, owner, repo, ver string, useProxy bool) string {
	notesURL := fmt.Sprintf("https://raw.githubusercontent.com/%s/%s/v%s/docs/releases/v%s.md", owner, repo, ver, ver)
	data, err := u.doDownload(ctx, notesURL, maxNotesBytes, notesTimeout, useProxy, false, nil, nil)
	if err == nil {
		return strings.TrimSpace(strings.ReplaceAll(string(data), "\r\n", "\n"))
	}
	var statusErr *httpStatusError
	if !useProxy && errors.As(err, &statusErr) && statusErr.Code == http.StatusNotFound {
		apiURL := fmt.Sprintf("https://api.github.com/repos/%s/%s/releases/tags/v%s", owner, repo, ver)
		apiData, apiErr := u.doDownload(ctx, apiURL, maxNotesBytes, notesTimeout, false, true, map[string]string{
			"Accept": "application/vnd.github+json",
		}, nil)
		if apiErr == nil {
			var payload struct {
				TagName string `json:"tag_name"`
				Body    string `json:"body"`
			}
			if json.Unmarshal(apiData, &payload) == nil && strings.TrimPrefix(payload.TagName, "v") == ver {
				return strings.TrimSpace(strings.ReplaceAll(payload.Body, "\r\n", "\n"))
			}
		}
	}
	return ""
}

func (u Updater) resolveExecutablePaths() (rawExe, resolved string, err error) {
	exe := strings.TrimSpace(u.ExecutablePath)
	if exe == "" {
		exe, err = os.Executable()
		if err != nil {
			return "", "", fmt.Errorf("locate current sunbook binary: %w", err)
		}
	}
	if strings.HasSuffix(exe, " (deleted)") {
		return "", "", ErrExecutableReplaced
	}
	if abs, absErr := filepath.Abs(exe); absErr == nil {
		exe = abs
	}
	if _, statErr := os.Stat(exe); os.IsNotExist(statErr) {
		_ = recoverPendingSwap(context.Background(), exe)
	}
	resolved, err = evalSymlinksClean(exe)
	if err != nil {
		return "", "", fmt.Errorf("resolve executable path %s: %w", exe, err)
	}
	if isGoRunPath(resolved) {
		return "", "", ErrTemporaryGoRunBinary
	}
	st, err := os.Stat(resolved)
	if err != nil {
		return "", "", fmt.Errorf("inspect executable %s: %w", resolved, err)
	}
	if !st.Mode().IsRegular() {
		return "", "", fmt.Errorf("executable path %s is not a regular file", resolved)
	}
	if err := probeWritableDir(filepath.Dir(resolved)); err != nil {
		return "", "", fmt.Errorf("cannot update %s (directory %s is not writable): %w", resolved, filepath.Dir(resolved), err)
	}
	return exe, resolved, nil
}

// ResolveTargetBinary resolves the real executable path on disk (following
// symlinks), rejects replaced or temporary `go run` binaries, and checks
// write permission in the target directory.
func (u Updater) ResolveTargetBinary() (string, error) {
	_, resolved, err := u.resolveExecutablePaths()
	return resolved, err
}

func evalSymlinksClean(p string) (string, error) {
	resolved, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", err
	}
	return filepath.Clean(resolved), nil
}

func captureTargetStatIdentity(path string) (BinaryIdentity, error) {
	st, err := os.Stat(path)
	if err != nil {
		return BinaryIdentity{}, err
	}
	if !st.Mode().IsRegular() {
		return BinaryIdentity{}, fmt.Errorf("executable path %s is not a regular file", path)
	}
	return BinaryIdentity{info: st, size: st.Size()}, nil
}

func captureTargetIdentity(path string) (BinaryIdentity, error) {
	id, err := captureTargetStatIdentity(path)
	if err != nil {
		return BinaryIdentity{}, err
	}
	sum, err := sha256FileHex(path)
	if err != nil {
		return BinaryIdentity{}, err
	}
	id.sha256 = sum
	return id, nil
}

func (a BinaryIdentity) matches(b BinaryIdentity) bool {
	if a.info == nil || b.info == nil {
		return false
	}
	if !os.SameFile(a.info, b.info) || a.size != b.size {
		return false
	}
	if a.sha256 != "" && b.sha256 != "" {
		return a.sha256 == b.sha256
	}
	return a.info.ModTime().Equal(b.info.ModTime())
}

func sha256FileHex(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// ReadInstalledVersion statically inspects the resolved executable currently on
// disk and returns its stamped SunBook release SemVer version without executing
// the binary.
func (u Updater) ReadInstalledVersion(ctx context.Context) (string, error) {
	exe := strings.TrimSpace(u.ExecutablePath)
	if exe == "" {
		var err error
		exe, err = os.Executable()
		if err != nil {
			return "", err
		}
	}
	if strings.HasSuffix(exe, " (deleted)") {
		return "", ErrExecutableReplaced
	}
	resolved, err := evalSymlinksClean(exe)
	if err != nil {
		return "", err
	}
	if u.ReadBinaryVersion != nil {
		return u.ReadBinaryVersion(ctx, resolved)
	}
	ver, ok, err := ReadStaticBinaryVersion(resolved)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", errors.New("binary does not contain static SunBook release metadata")
	}
	return ver, nil
}

func (u Updater) checkOnDiskVersion(ctx context.Context, targetPath string, currentID BinaryIdentity, targetReleaseVersion string) error {
	if u.AllowDowngrade {
		return nil
	}

	var (
		diskVer    string
		hasDiskVer bool
	)
	if u.ReadBinaryVersion != nil {
		if ver, err := u.ReadBinaryVersion(ctx, targetPath); err == nil {
			if _, _, _, _, ok := ParseSemver(ver); ok {
				diskVer = strings.TrimPrefix(strings.TrimSpace(ver), "v")
				hasDiskVer = true
			}
		}
	} else {
		if ver, ok, err := ReadStaticBinaryVersion(targetPath); err == nil && ok {
			if _, _, _, _, semOK := ParseSemver(ver); semOK {
				diskVer = strings.TrimPrefix(strings.TrimSpace(ver), "v")
				hasDiskVer = true
			}
		}
	}

	if hasDiskVer {
		cmp := CompareSemver(targetReleaseVersion, diskVer)
		if cmp < 0 {
			return fmt.Errorf("%w: %s on disk is already newer (v%s; cannot downgrade to v%s without --force)", ErrTargetChanged, targetPath, diskVer, targetReleaseVersion)
		}
		if cmp == 0 && !u.AllowSameVersion {
			return fmt.Errorf("%w: %s on disk is already v%s (cannot replace with v%s without --force)", ErrTargetChanged, targetPath, diskVer, targetReleaseVersion)
		}
		return nil
	}

	// Without static release metadata on disk, conservatively refuse to
	// overwrite a binary that no longer matches the running process image
	// (preventing silent downgrade when an unstamped/older binary was replaced
	// before CheckLatest, without ever executing the on-disk file).
	if u.RunningBinaryID != nil {
		if !u.RunningBinaryID.matches(currentID) {
			return fmt.Errorf("%w: %s differs from the running process image and lacks static version metadata; restart SunBook or pass --force", ErrTargetChanged, targetPath)
		}
	} else if strings.TrimSpace(u.ExecutablePath) == "" && startupExecutableID != nil {
		if startupExecutablePath != targetPath || !startupExecutableID.matches(currentID) {
			return fmt.Errorf("%w: %s differs from the running process image and lacks static version metadata; restart SunBook or pass --force", ErrTargetChanged, targetPath)
		}
		if embVer, ok := EmbeddedReleaseVersion(); ok {
			cmp := CompareSemver(targetReleaseVersion, embVer)
			if cmp < 0 {
				return fmt.Errorf("%w: %s is already newer (v%s; cannot downgrade to v%s without --force)", ErrTargetChanged, targetPath, embVer, targetReleaseVersion)
			}
			if cmp == 0 && !u.AllowSameVersion {
				return fmt.Errorf("%w: %s is already v%s (cannot replace with v%s without --force)", ErrTargetChanged, targetPath, embVer, targetReleaseVersion)
			}
		}
	}
	return nil
}

func (u Updater) validateReleaseTrust(rel Release, asset PlatformAsset) error {
	pubKeys, err := u.effectiveReleasePublicKeys()
	if err != nil {
		return err
	}
	if len(pubKeys) > 0 {
		if !rel.SignatureVerified || len(rel.manifestBytes) == 0 || len(rel.signatureBytes) == 0 {
			reason := rel.UntrustedReason
			if reason == "" {
				reason = "release manifest lacks a verified Ed25519 signature"
			}
			return fmt.Errorf("%w: %s", ErrUntrustedManifest, reason)
		}
		if err := VerifyManifestSignatureAny(pubKeys, rel.manifestBytes, rel.signatureBytes); err != nil {
			return fmt.Errorf("%w: %v", ErrUntrustedManifest, err)
		}
		repo := rel.RepoURL
		if repo == "" {
			repo = DefaultRepoURL
		}
		parsedVer, parsedPlats, err := ParseSHA256Sums(string(rel.manifestBytes), repo)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrUntrustedManifest, err)
		}
		parsedAsset, ok := parsedPlats[asset.OS+"/"+asset.Arch]
		if !ok || parsedVer != rel.Version || !strings.EqualFold(parsedAsset.SHA256, asset.SHA256) || parsedAsset.Filename != asset.Filename {
			return fmt.Errorf("%w: asset metadata does not match signed SHA256SUMS", ErrUntrustedManifest)
		}
		return nil
	}
	if !rel.ChecksumTrusted || rel.Route != RouteDirect {
		reason := rel.UntrustedReason
		if reason == "" {
			reason = "SHA256SUMS must be fetched directly from GitHub HTTPS or verified with a SunBook release signature before installing"
		}
		return fmt.Errorf("%w: %s", ErrUntrustedManifest, reason)
	}
	return nil
}

// InspectExecutablePath returns the resolved display path and any preflight
// error (such as read-only directory or go run binary) without mutating disk.
func (u Updater) InspectExecutablePath() (string, error) {
	exe := strings.TrimSpace(u.ExecutablePath)
	if exe == "" {
		var err error
		exe, err = os.Executable()
		if err != nil {
			return "", err
		}
	}
	display := exe
	if !strings.HasSuffix(exe, " (deleted)") {
		if real, err := filepath.EvalSymlinks(exe); err == nil {
			display = real
		}
	}
	resolved, err := u.ResolveTargetBinary()
	if err != nil {
		return display, err
	}
	return resolved, nil
}

func isGoRunPath(p string) bool {
	clean := filepath.Clean(p)
	slash := filepath.ToSlash(clean)
	if !strings.Contains(slash, "/go-build") || !strings.Contains(slash, "/exe/") {
		return false
	}
	tmpDir := filepath.Clean(os.TempDir())
	if realTmp, err := filepath.EvalSymlinks(tmpDir); err == nil {
		tmpDir = filepath.Clean(realTmp)
	}
	if strings.HasPrefix(clean, tmpDir+string(filepath.Separator)) {
		return true
	}
	return strings.HasPrefix(slash, "/tmp/go-build") || strings.HasPrefix(slash, "/private/tmp/go-build")
}

func probeWritableDir(dir string) error {
	f, err := os.CreateTemp(dir, ".sunbook-probe-*")
	if err != nil {
		return err
	}
	name := f.Name()
	_ = f.Close()
	_ = os.Remove(name)
	return nil
}

// Apply downloads, SHA-256 verifies, unpacks, validates, and atomically replaces
// the local SunBook executable with the given release. On any failure before the
// final rename, the existing binary on disk remains completely untouched.
func (u Updater) Apply(ctx context.Context, rel Release, currentVersion string, onProgress func(Progress)) (ApplyResult, error) {
	report := func(stage ProgressStage, dl, total int64, route Route) {
		if onProgress != nil {
			onProgress(Progress{
				Stage:      stage,
				Downloaded: dl,
				Total:      total,
				Route:      route,
			})
		}
	}

	goos, goarch := u.targetOS(), u.targetArch()
	asset, ok := rel.AssetFor(goos, goarch)
	if !ok {
		return ApplyResult{}, fmt.Errorf("release %s has no prebuilt binary for %s/%s", rel.Tag, goos, goarch)
	}
	if !validSHA256Hex(asset.SHA256) {
		return ApplyResult{}, errors.New("release asset is missing a valid SHA-256 digest")
	}
	if err := u.validateReleaseTrust(rel, asset); err != nil {
		return ApplyResult{}, err
	}

	rawExe, targetPath, err := u.resolveExecutablePaths()
	if err != nil {
		return ApplyResult{}, err
	}
	initialID, err := captureTargetIdentity(targetPath)
	if err != nil {
		return ApplyResult{}, fmt.Errorf("capture target binary identity %s: %w", targetPath, err)
	}
	if rel.checkedTargetID != nil {
		if rel.checkedTargetPath != targetPath || !rel.checkedTargetID.matches(initialID) {
			return ApplyResult{}, fmt.Errorf("%w: %s changed since update check", ErrTargetChanged, targetPath)
		}
	}
	if err := u.checkOnDiskVersion(ctx, targetPath, initialID, rel.Version); err != nil {
		return ApplyResult{}, err
	}

	preferProxy := rel.Route == RouteGHProxyFallback && u.AutoFallbackGHProxy && !u.UseGHProxy
	initRoute := RouteDirect
	if u.UseGHProxy {
		initRoute = RouteGHProxy
	} else if preferProxy {
		initRoute = RouteGHProxyFallback
	}
	report(StageDownloading, 0, -1, initRoute)

	archiveBytes, route, directErr, err := u.fetchWithFallback(ctx, asset.URL, maxReleaseArchiveBytes, downloadTimeout, preferProxy, func(r Route, dl, tot int64) {
		report(StageDownloading, dl, tot, r)
	})
	if err != nil {
		return ApplyResult{}, fmt.Errorf("download %s: %w", asset.Filename, err)
	}
	if directErr == "" && rel.DirectError != "" && route == RouteGHProxyFallback {
		directErr = rel.DirectError
	}

	report(StageVerifying, int64(len(archiveBytes)), int64(len(archiveBytes)), route)
	sum := sha256.Sum256(archiveBytes)
	actualHex := hex.EncodeToString(sum[:])
	if !strings.EqualFold(actualHex, asset.SHA256) {
		return ApplyResult{}, fmt.Errorf("SHA-256 mismatch for %s (expected %s, got %s)", asset.Filename, asset.SHA256, actualHex)
	}

	binBytes, err := extractVerifiedBinary(archiveBytes, goos)
	if err != nil {
		return ApplyResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return ApplyResult{}, err
	}

	mode := os.FileMode(0755)
	if st, statErr := os.Stat(targetPath); statErr == nil {
		if perm := st.Mode().Perm(); perm != 0 {
			mode = perm | 0100
		}
	}

	tmpPattern := ".sunbook-update-*"
	if goos == "windows" {
		tmpPattern = ".sunbook-update-*.exe"
	}
	tmp, err := os.CreateTemp(filepath.Dir(targetPath), tmpPattern)
	if err != nil {
		return ApplyResult{}, fmt.Errorf("stage updated binary: %w", err)
	}
	stagedPath := tmp.Name()
	cleanupStaged := true
	defer func() {
		if cleanupStaged && !stagedReferencedByJournal(targetPath, stagedPath) {
			_ = os.Remove(stagedPath)
		}
	}()

	if _, err := tmp.Write(binBytes); err != nil {
		_ = tmp.Close()
		return ApplyResult{}, fmt.Errorf("write staged binary: %w", err)
	}
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return ApplyResult{}, fmt.Errorf("chmod staged binary: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return ApplyResult{}, fmt.Errorf("sync staged binary: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return ApplyResult{}, fmt.Errorf("close staged binary: %w", err)
	}

	report(StageValidating, int64(len(archiveBytes)), int64(len(archiveBytes)), route)
	verifyFn := u.VerifyBinary
	if verifyFn == nil {
		verifyFn = defaultVerifyBinary
	}
	if err := verifyFn(ctx, stagedPath, rel.Version); err != nil {
		return ApplyResult{}, fmt.Errorf("verify downloaded binary: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return ApplyResult{}, err
	}
	if u.BeforeSwap != nil {
		if err := u.BeforeSwap(ctx); err != nil {
			return ApplyResult{}, err
		}
	}

	report(StageReplacing, int64(len(archiveBytes)), int64(len(archiveBytes)), route)
	if err := withTargetLock(ctx, targetPath, func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if curResolved, resolveErr := evalSymlinksClean(rawExe); resolveErr != nil || curResolved != targetPath {
			return fmt.Errorf("%w: %s", ErrTargetChanged, targetPath)
		}
		currentID, idErr := captureTargetIdentity(targetPath)
		if idErr != nil || !initialID.matches(currentID) {
			return fmt.Errorf("%w: %s", ErrTargetChanged, targetPath)
		}
		if rel.checkedTargetID != nil && !rel.checkedTargetID.matches(currentID) {
			return fmt.Errorf("%w: %s", ErrTargetChanged, targetPath)
		}
		if err := u.checkOnDiskVersion(ctx, targetPath, currentID, rel.Version); err != nil {
			return err
		}
		if err := renameBinary(stagedPath, targetPath); err != nil {
			return fmt.Errorf("replace executable %s: %w", targetPath, err)
		}
		return nil
	}); err != nil {
		return ApplyResult{}, err
	}
	cleanupStaged = false

	return ApplyResult{
		FromVersion: currentVersion,
		ToVersion:   rel.Version,
		TargetPath:  targetPath,
		SHA256:      actualHex,
		Route:       route,
		DirectError: directErr,
	}, nil
}

func extractVerifiedBinary(archive []byte, goos string) ([]byte, error) {
	if goos == "windows" {
		return extractVerifiedZipBinary(archive)
	}
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, fmt.Errorf("decompress release archive: %w", err)
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	var binBytes []byte
	count := 0
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read release tar archive: %w", err)
		}
		count++
		if count > 1 {
			return nil, errors.New("release archive must contain only a single sunbook binary")
		}
		rawName := hdr.Name
		if strings.ContainsAny(rawName, "\\\x00") || strings.HasPrefix(rawName, "/") {
			return nil, errors.New("unsafe path in release archive")
		}
		clean := path.Clean(strings.TrimPrefix(rawName, "./"))
		if clean != "sunbook" {
			return nil, fmt.Errorf("unexpected file %q in release archive", hdr.Name)
		}
		if hdr.Typeflag != tar.TypeReg {
			return nil, errors.New("release archive entry is not a regular file")
		}
		data, err := io.ReadAll(io.LimitReader(tr, maxReleaseArchiveBytes+1))
		if err != nil {
			return nil, fmt.Errorf("extract sunbook binary: %w", err)
		}
		if int64(len(data)) > maxReleaseArchiveBytes {
			return nil, errors.New("extracted sunbook binary exceeds size limit")
		}
		if len(data) < 4 {
			return nil, errors.New("extracted sunbook binary is truncated")
		}
		binBytes = data
	}
	if len(binBytes) == 0 {
		return nil, errors.New("sunbook binary not found in release archive")
	}
	if !validExecutableMagic(binBytes[:4], goos) {
		return nil, fmt.Errorf("extracted binary header does not match %s executable format", goos)
	}
	return binBytes, nil
}

func extractVerifiedZipBinary(archive []byte) ([]byte, error) {
	zr, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return nil, fmt.Errorf("read release zip archive: %w", err)
	}
	if len(zr.File) == 0 {
		return nil, errors.New("sunbook.exe binary not found in release archive")
	}
	if len(zr.File) > 1 {
		return nil, errors.New("release archive must contain only a single sunbook.exe binary")
	}
	f := zr.File[0]
	rawName := f.Name
	if strings.ContainsAny(rawName, "\\\x00") || strings.HasPrefix(rawName, "/") {
		return nil, errors.New("unsafe path in release archive")
	}
	clean := path.Clean(strings.TrimPrefix(rawName, "./"))
	if clean != "sunbook.exe" {
		return nil, fmt.Errorf("unexpected file %q in release archive", f.Name)
	}
	mode := f.Mode()
	if f.FileInfo().IsDir() || mode&os.ModeSymlink != 0 || (mode&os.ModeType != 0 && !mode.IsRegular()) {
		return nil, errors.New("release archive entry is not a regular file")
	}
	if f.UncompressedSize64 > uint64(maxReleaseArchiveBytes) {
		return nil, errors.New("extracted sunbook binary exceeds size limit")
	}
	rc, err := f.Open()
	if err != nil {
		return nil, fmt.Errorf("open sunbook.exe in release archive: %w", err)
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, maxReleaseArchiveBytes+1))
	if err != nil {
		return nil, fmt.Errorf("extract sunbook binary: %w", err)
	}
	if int64(len(data)) > maxReleaseArchiveBytes {
		return nil, errors.New("extracted sunbook binary exceeds size limit")
	}
	if len(data) < 4 {
		return nil, errors.New("extracted sunbook binary is truncated")
	}
	if !validExecutableMagic(data[:4], "windows") {
		return nil, errors.New("extracted binary header does not match windows executable format")
	}
	return data, nil
}

func validExecutableMagic(magic []byte, goos string) bool {
	if len(magic) < 4 {
		return false
	}
	switch goos {
	case "linux":
		return bytes.Equal(magic, []byte{0x7f, 'E', 'L', 'F'})
	case "darwin":
		return bytes.Equal(magic, []byte{0xcf, 0xfa, 0xed, 0xfe}) || // MH_MAGIC_64
			bytes.Equal(magic, []byte{0xfe, 0xed, 0xfa, 0xcf}) || // MH_CIGAM_64
			bytes.Equal(magic, []byte{0xca, 0xfe, 0xba, 0xbe}) || // FAT_MAGIC
			bytes.Equal(magic, []byte{0xbe, 0xba, 0xfe, 0xca}) // FAT_CIGAM
	case "windows":
		return magic[0] == 'M' && magic[1] == 'Z'
	default:
		return bytes.Equal(magic, []byte{0x7f, 'E', 'L', 'F'}) ||
			bytes.Equal(magic, []byte{0xcf, 0xfa, 0xed, 0xfe})
	}
}

func defaultVerifyBinary(ctx context.Context, stagedPath, expectedVersion string) error {
	vctx, cancel := context.WithTimeout(ctx, verifyTimeout)
	defer cancel()
	cmd := exec.CommandContext(vctx, stagedPath, "--version")
	cmd.Stdin = nil
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg != "" {
			return fmt.Errorf("new binary failed --version check (%s): %w", msg, err)
		}
		return fmt.Errorf("new binary failed --version check: %w", err)
	}
	got := strings.TrimSpace(string(out))
	want := "SunBook " + expectedVersion
	if got != want {
		return fmt.Errorf("new binary reported %q, want %q", got, want)
	}
	return nil
}
