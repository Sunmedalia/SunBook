package sshclient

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
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const maxReleaseArchiveBytes = 128 << 20

func githubReleaseURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || u.Fragment != "" {
		return false
	}
	switch u.Host {
	case "github.com", "objects.githubusercontent.com", "release-assets.githubusercontent.com":
		return true
	}
	return false
}

// resolveLocalServerBinary finds or prepares a local sunbook binary matching
// (remoteOS, remoteArch) for SSH upload when remote download is unavailable.
func resolveLocalServerBinary(ctx context.Context, opts ConnectOptions, remoteOS, remoteArch string, logf func(string)) (string, error) {
	// 1. Per-host or global explicit server binary override.
	candidates := []string{}
	if hostCfg, ok := opts.Config.SSH.Hosts[opts.Target.Host]; ok && strings.TrimSpace(hostCfg.ServerBinary) != "" {
		candidates = append(candidates, hostCfg.ServerBinary)
	}
	if strings.TrimSpace(opts.Config.SSH.LocalServerBinary) != "" {
		candidates = append(candidates, opts.Config.SSH.LocalServerBinary)
	}
	for _, cand := range candidates {
		if resolved, ok := lookupExplicitBinary(cand, opts.Version, remoteOS, remoteArch); ok {
			logf("Using configured local server binary: " + resolved)
			return resolved, nil
		}
	}

	// 2. Local remote-cache hit.
	cacheDir := opts.CacheDir
	if cacheDir == "" && opts.Config.FilePath != "" {
		cacheDir = filepath.Join(filepath.Dir(opts.Config.FilePath), "remote-cache")
	}
	if cacheDir == "" {
		if dir, err := os.UserCacheDir(); err == nil {
			cacheDir = filepath.Join(dir, "SunBook", "remote-cache")
		}
	}
	cachedBin := ""
	if cacheDir != "" {
		cachedBin = filepath.Join(cacheDir, opts.ServerBuildID, remoteOS+"_"+remoteArch, "sunbook")
		if st, err := os.Stat(cachedBin); err == nil && st.Mode().IsRegular() && (runtime.GOOS == "windows" || st.Mode()&0111 != 0) {
			logf("Using cached server binary: " + cachedBin)
			return cachedBin, nil
		}
	}

	// 3. Same OS/Arch: upload our own executable directly (zero network required).
	if remoteOS == runtime.GOOS && remoteArch == runtime.GOARCH {
		exe := opts.Executable
		if exe == "" {
			exe, _ = os.Executable()
		}
		if exe != "" {
			if st, err := os.Stat(exe); err == nil && st.Mode().IsRegular() {
				logf(fmt.Sprintf("Platform matches (%s/%s); uploading local executable %s", remoteOS, remoteArch, exe))
				return exe, nil
			}
		}
	}

	// 4. Local download from GitHub Releases (with optional gh-proxy + SHA256 verification).
	if opts.ReleaseVersion != "" && cachedBin != "" {
		logf(fmt.Sprintf("Downloading release v%s (%s/%s) locally for SSH upload…", opts.ReleaseVersion, remoteOS, remoteArch))
		if err := downloadReleaseToCache(ctx, opts.ReleaseVersion, remoteOS, remoteArch, opts.Config.EffectiveSSHUseGHProxy(), opts.HTTPClient, cachedBin); err == nil {
			logf("Cached verified release binary at " + cachedBin)
			return cachedBin, nil
		} else {
			logf("Local release download unavailable: " + err.Error())
		}
	}

	// 5. Dev checkout cross-compile fallback when explicitly allowed.
	if opts.Config.EffectiveSSHAllowDevCrossBuild() && cachedBin != "" {
		if srcRoot := findSunBookSourceRoot(opts.SourceDir); srcRoot != "" {
			if _, err := exec.LookPath("go"); err == nil {
				logf(fmt.Sprintf("Cross-compiling SunBook server for %s/%s from %s…", remoteOS, remoteArch, srcRoot))
				if err := crossBuildServer(ctx, srcRoot, remoteOS, remoteArch, opts.Version, opts.RawBuildID, cachedBin); err == nil {
					logf("Cross-compiled server binary cached at " + cachedBin)
					return cachedBin, nil
				} else {
					logf("Cross-compile failed: " + err.Error())
				}
			}
		}
	}

	return "", fmt.Errorf("no SunBook server binary available for %s/%s (build %s); set ssh.localServerBinary or publish release v%s", remoteOS, remoteArch, opts.ServerBuildID, opts.Version)
}

func lookupExplicitBinary(raw, version, remoteOS, remoteArch string) (string, bool) {
	p := expandUserHome(strings.TrimSpace(raw))
	st, err := os.Stat(p)
	if err != nil {
		return "", false
	}
	if st.Mode().IsRegular() {
		return p, true
	}
	if !st.IsDir() {
		return "", false
	}
	names := []string{
		fmt.Sprintf("sunbook_%s_%s_%s", version, remoteOS, remoteArch),
		fmt.Sprintf("sunbook_%s_%s", remoteOS, remoteArch),
		filepath.Join(remoteOS+"_"+remoteArch, "sunbook"),
		"sunbook",
	}
	for _, n := range names {
		cand := filepath.Join(p, n)
		if info, err := os.Stat(cand); err == nil && info.Mode().IsRegular() {
			return cand, true
		}
	}
	return "", false
}

func expandUserHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			rest := strings.TrimPrefix(p, "~")
			rest = strings.TrimLeft(rest, `/\`)
			return filepath.Join(home, rest)
		}
	}
	return p
}

func downloadReleaseToCache(ctx context.Context, version, remoteOS, remoteArch string, useGHProxy bool, customClient *http.Client, dest string) error {
	archiveName := fmt.Sprintf("sunbook_%s_%s_%s.tar.gz", version, remoteOS, remoteArch)
	sumsURL := fmt.Sprintf("%s/v%s/SHA256SUMS", releaseBaseURL, version)
	archiveURL := fmt.Sprintf("%s/v%s/%s", releaseBaseURL, version, archiveName)

	sumsData, err := fetchGitHubAsset(ctx, sumsURL, useGHProxy, customClient, 1<<20)
	if err != nil {
		return fmt.Errorf("download SHA256SUMS: %w", err)
	}
	expectedHash := parseSHA256Sums(string(sumsData), archiveName)
	if expectedHash == "" {
		return fmt.Errorf("SHA256SUMS missing entry for %s", archiveName)
	}
	archiveData, err := fetchGitHubAsset(ctx, archiveURL, useGHProxy, customClient, maxReleaseArchiveBytes)
	if err != nil {
		return fmt.Errorf("download %s: %w", archiveName, err)
	}
	actual := sha256.Sum256(archiveData)
	if hex.EncodeToString(actual[:]) != expectedHash {
		return fmt.Errorf("SHA-256 mismatch for %s", archiveName)
	}
	binBytes, err := extractSunBookFromTarGz(archiveData)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dest), ".sunbook-dl-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0755); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(binBytes); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, dest)
}

func fetchGitHubAsset(ctx context.Context, rawURL string, useGHProxy bool, custom *http.Client, limit int64) ([]byte, error) {
	if !githubReleaseURL(rawURL) {
		return nil, errors.New("release URL must use HTTPS GitHub host")
	}
	targetURL := rawURL
	if useGHProxy {
		targetURL = ghProxyPrefix + rawURL
	}
	reqCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "SunBook-Remote-SSH/1")
	client := http.Client{Timeout: 90 * time.Second}
	if custom != nil {
		client = *custom
	}
	client.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("too many redirects")
		}
		next := r.URL.String()
		if useGHProxy {
			if githubReleaseURL(next) {
				r.URL, _ = url.Parse(ghProxyPrefix + next)
				r.Host = ""
				return nil
			}
			if strings.HasPrefix(next, ghProxyPrefix) && githubReleaseURL(strings.TrimPrefix(next, ghProxyPrefix)) {
				return nil
			}
		} else if githubReleaseURL(next) {
			return nil
		}
		return errors.New("unsafe redirect target")
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("release archive exceeds size limit")
	}
	return data, nil
}

func parseSHA256Sums(contents, filename string) string {
	for _, line := range strings.Split(contents, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		name := strings.TrimPrefix(fields[1], "*")
		if name == filename && len(fields[0]) == 64 {
			if _, err := hex.DecodeString(fields[0]); err == nil {
				return strings.ToLower(fields[0])
			}
		}
	}
	return ""
}

func extractSunBookFromTarGz(archive []byte) ([]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(archive))
	if err != nil {
		return nil, fmt.Errorf("decompress archive: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read tar archive: %w", err)
		}
		if hdr.Typeflag == tar.TypeReg && filepath.Base(hdr.Name) == "sunbook" {
			data, err := io.ReadAll(io.LimitReader(tr, maxReleaseArchiveBytes+1))
			if err != nil {
				return nil, err
			}
			if int64(len(data)) > maxReleaseArchiveBytes {
				return nil, errors.New("extracted sunbook binary exceeds size limit")
			}
			return data, nil
		}
	}
	return nil, errors.New("sunbook binary not found in archive")
}

func findSunBookSourceRoot(hint string) string {
	starts := []string{}
	if hint != "" {
		starts = append(starts, hint)
	}
	if cwd, err := os.Getwd(); err == nil {
		starts = append(starts, cwd)
	}
	if exe, err := os.Executable(); err == nil {
		starts = append(starts, filepath.Dir(exe))
	}
	for _, start := range starts {
		dir := start
		for range 6 {
			gomod := filepath.Join(dir, "go.mod")
			if data, err := os.ReadFile(gomod); err == nil && strings.Contains(string(data), "module sunbook") {
				if _, err := os.Stat(filepath.Join(dir, "cmd", "sunbook", "main.go")); err == nil {
					return dir
				}
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
	}
	return ""
}

func crossBuildServer(ctx context.Context, srcRoot, targetOS, targetArch, version, rawBuildID, dest string) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(dest), ".sunbook-xbuild-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	_ = tmp.Close()
	defer os.Remove(tmpName)

	ldflags := fmt.Sprintf("-s -w -X main.version=%s", version)
	if rawBuildID != "" {
		ldflags += fmt.Sprintf(" -X main.buildID=%s", rawBuildID)
	}
	buildCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(buildCtx, "go", "build", "-trimpath", "-ldflags", ldflags, "-o", tmpName, "./cmd/sunbook")
	cmd.Dir = srcRoot
	cmd.Env = append(os.Environ(), "GOOS="+targetOS, "GOARCH="+targetArch, "CGO_ENABLED=0")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("go build %s/%s: %s (%w)", targetOS, targetArch, strings.TrimSpace(stderr.String()), err)
	}
	if err := os.Chmod(tmpName, 0755); err != nil {
		return err
	}
	return os.Rename(tmpName, dest)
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
