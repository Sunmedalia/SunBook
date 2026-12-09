package plugin

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"sort"
	"strings"
	"time"
)

const LegacyCatalogURL = "https://raw.githubusercontent.com/Sunmedalia/SunBook-plugins/main/index.json"
const DefaultCatalogURL = "https://raw.githubusercontent.com/Sunmedalia/SunBook-plugins/main/index-v2.json"
const GHProxyPrefix = "https://gh-proxy.com/"
const maxDownload = 64 * 1024 * 1024
const maxPlatformArtifacts = 16

var platformKeyPattern = regexp.MustCompile(`^[a-z0-9]+/[a-z0-9]+$`)

type httpStatusError struct {
	Code int
}

func (e *httpStatusError) Error() string {
	return fmt.Sprintf("GitHub download: HTTP %d", e.Code)
}

type Catalog struct {
	SchemaVersion int           `json:"schemaVersion"`
	Plugins       []StorePlugin `json:"plugins"`
}

// StoreArtifact describes a single downloadable plugin package ZIP and its
// expected SHA-256 digest, optionally specializing Runtime for one OS/arch.
type StoreArtifact struct {
	URL     string `json:"url"`
	SHA256  string `json:"sha256"`
	Runtime string `json:"runtime,omitempty"`
}

type StorePlugin struct {
	ID          string                   `json:"id"`
	Name        string                   `json:"name"`
	Version     string                   `json:"version"`
	Description string                   `json:"description"`
	Author      string                   `json:"author"`
	Repository  string                   `json:"repository"`
	Runtime     string                   `json:"runtime"`
	URL         string                   `json:"url,omitempty"`
	SHA256      string                   `json:"sha256,omitempty"`
	Platforms   map[string]StoreArtifact `json:"platforms,omitempty"`
}

// ResolveArtifact returns the best downloadable package for goos/goarch,
// preferring an exact platform entry, falling back from windows/arm64 to
// windows/amd64 (x64 emulation on Windows ARM64), and finally to universal URL/SHA256.
func (p StorePlugin) ResolveArtifact(goos, goarch string) (StoreArtifact, bool) {
	if len(p.Platforms) > 0 {
		if art, ok := p.Platforms[goos+"/"+goarch]; ok {
			if art.Runtime == "" {
				art.Runtime = p.Runtime
			}
			return art, true
		}
		if goos == "windows" && goarch == "arm64" {
			if art, ok := p.Platforms["windows/amd64"]; ok {
				if art.Runtime == "" {
					art.Runtime = p.Runtime
				}
				return art, true
			}
		}
	}
	if p.URL != "" && p.SHA256 != "" {
		return StoreArtifact{URL: p.URL, SHA256: p.SHA256, Runtime: p.Runtime}, true
	}
	return StoreArtifact{}, false
}

// CurrentArtifact resolves the downloadable artifact for the running host OS/arch.
func (p StorePlugin) CurrentArtifact() (StoreArtifact, bool) {
	return p.ResolveArtifact(goruntime.GOOS, goruntime.GOARCH)
}

// SupportsCurrentPlatform reports whether the catalog provides an artifact for
// the running host OS/arch (universal v1 entries without a platforms map are
// treated as platform-independent; download still validates URL and SHA-256).
func (p StorePlugin) SupportsCurrentPlatform() bool {
	if len(p.Platforms) == 0 {
		return true
	}
	_, ok := p.CurrentArtifact()
	return ok
}

// EffectiveRuntime returns the resolved runtime label for the running host.
func (p StorePlugin) EffectiveRuntime() string {
	if art, ok := p.CurrentArtifact(); ok && art.Runtime != "" {
		return art.Runtime
	}
	return p.Runtime
}

// CurrentSHA256 returns the SHA-256 digest for the running host's artifact.
func (p StorePlugin) CurrentSHA256() string {
	if art, ok := p.CurrentArtifact(); ok {
		return art.SHA256
	}
	return p.SHA256
}

// SupportedPlatforms returns sorted platform keys declared on a v2 plugin entry.
func (p StorePlugin) SupportedPlatforms() []string {
	if len(p.Platforms) == 0 {
		return nil
	}
	out := make([]string, 0, len(p.Platforms))
	for k := range p.Platforms {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Store downloads data only. Installation never starts a plugin or a shell.
type Store struct {
	Client     *http.Client
	UseGHProxy bool
}

func githubURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || u.Fragment != "" {
		return false
	}
	switch u.Host {
	case "github.com", "raw.githubusercontent.com", "objects.githubusercontent.com", "release-assets.githubusercontent.com":
		return true
	}
	return false
}

func validSHA256Hex(raw string) bool {
	digest, err := hex.DecodeString(raw)
	return err == nil && len(digest) == 32
}

func (p StorePlugin) validate() error {
	return p.validateForSchema(2)
}

func (p StorePlugin) validateForSchema(schemaVersion int) error {
	if !identifier.MatchString(p.ID) || !label(p.Name, 80) || !version.MatchString(p.Version) || !label(p.Description, 500) || !label(p.Author, 100) || !label(p.Runtime, 200) || !githubURL(p.Repository) {
		return errors.New("invalid store plugin metadata or GitHub URL")
	}
	hasUniversal := p.URL != "" || p.SHA256 != ""
	if hasUniversal {
		if !githubURL(p.URL) || !validSHA256Hex(p.SHA256) {
			return errors.New("invalid store plugin metadata or GitHub URL")
		}
	}
	if schemaVersion == 1 {
		if !hasUniversal || len(p.Platforms) > 0 {
			return errors.New("invalid store plugin metadata or GitHub URL")
		}
		return nil
	}
	if !hasUniversal && len(p.Platforms) == 0 {
		return errors.New("invalid store plugin metadata or GitHub URL")
	}
	if len(p.Platforms) > maxPlatformArtifacts {
		return errors.New("store plugin declares too many platform artifacts")
	}
	for plat, art := range p.Platforms {
		if !platformKeyPattern.MatchString(plat) || !githubURL(art.URL) || !validSHA256Hex(art.SHA256) {
			return errors.New("invalid store platform artifact metadata or GitHub URL")
		}
		if art.Runtime != "" && !label(art.Runtime, 200) {
			return errors.New("invalid store platform runtime metadata")
		}
	}
	return nil
}
func (s Store) download(ctx context.Context, raw string, limit int64) ([]byte, error) {
	if !githubURL(raw) {
		return nil, errors.New("store sources must use HTTPS GitHub URLs")
	}
	if s.UseGHProxy {
		raw = GHProxyPrefix + raw
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "SunBook-Plugin-Store/2")
	client := http.Client{Timeout: 30 * time.Second}
	if s.Client != nil {
		client = *s.Client
	}
	// Validate every redirect, including release asset redirects.
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("too many store redirects")
		}
		target := req.URL.String()
		if s.UseGHProxy {
			if githubURL(target) {
				// Keep GitHub redirects on the selected proxy route.
				req.URL, _ = url.Parse(GHProxyPrefix + target)
				req.Host = ""
				return nil
			}
			if strings.HasPrefix(target, GHProxyPrefix) && githubURL(strings.TrimPrefix(target, GHProxyPrefix)) {
				return nil
			}
		} else if githubURL(target) {
			return nil
		}
		return errors.New("unsafe store redirect")
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, &httpStatusError{Code: resp.StatusCode}
	}
	rawBytes, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(rawBytes)) > limit {
		return nil, errors.New("store download exceeds size limit")
	}
	return rawBytes, nil
}
func (s Store) Fetch(ctx context.Context, source string) (Catalog, error) {
	data, err := s.download(ctx, source, 1024*1024)
	if err != nil {
		var statusErr *httpStatusError
		if source == DefaultCatalogURL && errors.As(err, &statusErr) && statusErr.Code == http.StatusNotFound {
			data, err = s.download(ctx, LegacyCatalogURL, 1024*1024)
		}
		if err != nil {
			return Catalog{}, err
		}
	}
	var catalog Catalog
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&catalog); err != nil {
		return Catalog{}, err
	}
	if decoder.Decode(new(any)) != io.EOF || (catalog.SchemaVersion != 1 && catalog.SchemaVersion != 2) || len(catalog.Plugins) > 500 {
		return Catalog{}, errors.New("unsupported or invalid plugin catalog")
	}
	seen := map[string]bool{}
	for _, p := range catalog.Plugins {
		if err = p.validateForSchema(catalog.SchemaVersion); err != nil {
			return Catalog{}, err
		}
		if seen[p.ID] {
			return Catalog{}, errors.New("duplicate catalog plugin")
		}
		seen[p.ID] = true
	}
	return catalog, nil
}
func (s Store) downloadAndExtract(ctx context.Context, p StorePlugin) (string, string, error) {
	if err := p.validate(); err != nil {
		return "", "", err
	}
	art, ok := p.CurrentArtifact()
	if !ok {
		return "", "", fmt.Errorf("plugin %s does not provide a package for %s/%s", p.ID, goruntime.GOOS, goruntime.GOARCH)
	}
	data, err := s.download(ctx, art.URL, maxDownload)
	if err != nil {
		return "", "", err
	}
	digest := sha256.Sum256(data)
	if !strings.EqualFold(hex.EncodeToString(digest[:]), art.SHA256) {
		return "", "", errors.New("plugin download SHA-256 mismatch")
	}
	root, err := os.MkdirTemp("", "sunbook-download-*")
	if err != nil {
		return "", "", err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.RemoveAll(root)
		}
	}()
	dir := filepath.Join(root, p.ID)
	if err = extractPluginZip(ctx, data, dir, p.ID); err != nil {
		return "", "", err
	}
	entry, err := ReadManifest(dir)
	if err != nil {
		return "", "", err
	}
	if entry.Manifest.ID != p.ID || entry.Manifest.Version != p.Version || entry.Manifest.Name != p.Name {
		return "", "", errors.New("downloaded plugin does not match catalog identity/version")
	}
	if err = ctx.Err(); err != nil {
		return "", "", err
	}
	cleanup = false
	return root, dir, nil
}
func (s Store) Install(ctx context.Context, manager *Manager, p StorePlugin) (string, error) {
	root, dir, err := s.downloadAndExtract(ctx, p)
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(root)
	return manager.Install(dir)
}

// Update downloads and verifies a store package before replacing an already
// installed copy. Any network, checksum, archive, or manifest failure leaves
// the existing installation untouched.
func (s Store) Update(ctx context.Context, manager *Manager, p StorePlugin) (string, error) {
	root, dir, err := s.downloadAndExtract(ctx, p)
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(root)
	return manager.Update(dir)
}

// Packages have exactly one top-level directory named after the plugin ID.
func extractPluginZip(ctx context.Context, data []byte, dir, id string) error {
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return err
	}
	if len(reader.File) > 2000 {
		return errors.New("plugin archive exceeds 2000 entries")
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	seen := map[string]bool{}
	files := 0
	var size int64
	for _, f := range reader.File {
		if err = ctx.Err(); err != nil {
			return err
		}
		name := strings.TrimSuffix(f.Name, "/")
		if strings.ContainsAny(name, "\\\x00") || path.Clean(name) != name || !strings.HasPrefix(name, id+"/") && name != id {
			return errors.New("unsafe plugin archive path")
		}
		if seen[name] {
			return errors.New("duplicate plugin archive path")
		}
		seen[name] = true
		if f.Mode()&os.ModeSymlink != 0 || !f.FileInfo().IsDir() && !f.Mode().IsRegular() {
			return errors.New("plugin archive contains a special file")
		}
		rel := strings.TrimPrefix(strings.TrimPrefix(name, id), "/")
		target := filepath.Join(dir, filepath.FromSlash(rel))
		if f.FileInfo().IsDir() {
			if err = os.MkdirAll(target, 0700); err != nil {
				return err
			}
			continue
		}
		files++
		if files > 1000 || f.UncompressedSize64 > uint64(maxDownload-size) {
			return errors.New("plugin archive exceeds 1000 files or 64 MiB")
		}
		if err = os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			return err
		}
		in, e := f.Open()
		if e != nil {
			return e
		}
		out, e := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			in.Close()
			return e
		}
		n, e := io.Copy(out, io.LimitReader(in, maxDownload-size+1))
		in.Close()
		if e == nil {
			e = out.Chmod(0600 | f.Mode().Perm()&0111)
		}
		closeErr := out.Close()
		size += n
		if e != nil {
			return e
		}
		if closeErr != nil {
			return closeErr
		}
		if size > maxDownload {
			return errors.New("plugin archive exceeds 64 MiB")
		}
	}
	return nil
}
