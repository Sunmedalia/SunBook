package plugin

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"
	"time"
)

type storeTransport func(*http.Request) (*http.Response, error)

func (f storeTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func fixtureStore(t *testing.T) (Store, StorePlugin, []byte) {
	t.Helper()
	data, err := os.ReadFile("../../marketplace/packages/text-tools-1.0.0.zip")
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(data)
	p := StorePlugin{ID: "text-tools", Name: "Text Tools", Version: "1.0.0", Description: "Text tools", Author: "Sunmedalia", Repository: "https://github.com/Sunmedalia/SunBook-plugins", Runtime: "Python 3.9+", URL: "https://raw.githubusercontent.com/Sunmedalia/SunBook-plugins/main/packages/text-tools-1.0.0.zip", SHA256: hex.EncodeToString(digest[:])}
	catalog, _ := json.Marshal(Catalog{SchemaVersion: 1, Plugins: []StorePlugin{p}})
	store := Store{Client: &http.Client{Transport: storeTransport(func(r *http.Request) (*http.Response, error) {
		body := data
		if strings.HasSuffix(r.URL.Path, ".json") {
			body = catalog
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(body)), Header: make(http.Header), Request: r}, nil
	})}}
	return store, p, data
}
func TestStoreInstallAndCatalog(t *testing.T) {
	store, p, _ := fixtureStore(t)
	catalog, err := store.Fetch(context.Background(), DefaultCatalogURL)
	if err != nil || len(catalog.Plugins) != 1 {
		t.Fatal(catalog, err)
	}
	m := NewManager(context.Background(), filepath.Join(t.TempDir(), "plugins"))
	defer m.Close()
	id, err := store.Install(context.Background(), m, p)
	if err != nil || id != p.ID {
		t.Fatal(id, err)
	}
	if err = m.Refresh(nil); err != nil {
		t.Fatal(err)
	}
	snapshot := m.Snapshot()
	if len(snapshot) != 1 || snapshot[0].State != Disabled {
		t.Fatal(snapshot)
	}
	if _, err = store.Install(context.Background(), m, p); err == nil {
		t.Fatal("overwrote installed package")
	}
}
func TestStoreRejectsTamperedAndMismatchedPackages(t *testing.T) {
	for _, name := range []string{"hash", "version", "name", "cancel"} {
		t.Run(name, func(t *testing.T) {
			store, p, _ := fixtureStore(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			switch name {
			case "hash":
				p.SHA256 = strings.Repeat("0", 64)
			case "version":
				p.Version = "9.0.0"
			case "name":
				p.Name = "Other plugin"
			case "cancel":
				cancel()
			}
			m := NewManager(context.Background(), filepath.Join(t.TempDir(), "plugins"))
			defer m.Close()
			if _, err := store.Install(ctx, m, p); err == nil {
				t.Fatal("accepted invalid installation")
			}
			entries, _ := os.ReadDir(m.Directory)
			if len(entries) != 0 {
				t.Fatal("partial installation left behind", entries)
			}
		})
	}
}
func TestStoreZipRejectsUnsafeEntries(t *testing.T) {
	for _, name := range []string{"../escape", "text-tools/../../escape", "/text-tools/main.py", "text-tools\\main.py", "other/main.py", "text-tools/a/../main.py", "text-tools/link"} {
		t.Run(name, func(t *testing.T) {
			var b bytes.Buffer
			w := zip.NewWriter(&b)
			h := &zip.FileHeader{Name: name}
			if strings.HasSuffix(name, "link") {
				h.SetMode(os.ModeSymlink | 0777)
			}
			f, _ := w.CreateHeader(h)
			f.Write([]byte("outside"))
			w.Close()
			if err := extractPluginZip(context.Background(), b.Bytes(), filepath.Join(t.TempDir(), "text-tools"), "text-tools"); err == nil {
				t.Fatal("accepted unsafe archive")
			}
		})
	}
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for i := 0; i < 2; i++ {
		f, _ := w.Create("text-tools/main.py")
		f.Write([]byte("test"))
	}
	w.Close()
	if err := extractPluginZip(context.Background(), b.Bytes(), filepath.Join(t.TempDir(), "text-tools"), "text-tools"); err == nil {
		t.Fatal("accepted duplicate files")
	}
}
func TestStoreDownloadErrors(t *testing.T) {
	store, _, _ := fixtureStore(t)
	for _, raw := range []string{"http://github.com/file", "https://evil.example/file", "https://github.com:443/file", "https://user@github.com/file"} {
		if _, err := store.Fetch(context.Background(), raw); err == nil {
			t.Fatal("accepted URL", raw)
		}
	}
	for _, status := range []int{404, 429, 500} {
		store.Client.Transport = storeTransport(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader("error")), Header: make(http.Header)}, nil
		})
		if _, err := store.Fetch(context.Background(), DefaultCatalogURL); err == nil {
			t.Fatal("accepted HTTP error", status)
		}
	}
	store.Client.Transport = storeTransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 302, Body: io.NopCloser(strings.NewReader("")), Header: http.Header{"Location": []string{"https://evil.example/payload"}}}, nil
	})
	if _, err := store.Fetch(context.Background(), DefaultCatalogURL); err == nil {
		t.Fatal("accepted unsafe redirect")
	}
}
func TestPublishedCatalog(t *testing.T) {
	data, err := os.ReadFile("../../marketplace/index.json")
	if err != nil {
		t.Fatal(err)
	}
	var c Catalog
	if err = json.Unmarshal(data, &c); err != nil {
		t.Fatal(err)
	}
	for _, p := range c.Plugins {
		if err = p.validate(); err != nil {
			t.Fatal(err)
		}
		data, err = os.ReadFile(filepath.Join("../../marketplace/packages", filepath.Base(p.URL)))
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != p.SHA256 {
			t.Fatal("published hash mismatch", p.ID)
		}
		dir := filepath.Join(t.TempDir(), p.ID)
		if err = extractPluginZip(context.Background(), data, dir, p.ID); err != nil {
			t.Fatal(err)
		}
		entry, err := ReadManifest(dir)
		if err != nil || entry.Manifest.Version != p.Version {
			t.Fatal(entry, err)
		}
		err = filepath.WalkDir(dir, func(file string, d os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				return nil
			}
			rel, _ := filepath.Rel(dir, file)
			actual, e := os.ReadFile(file)
			if e != nil {
				return e
			}
			expected, e := os.ReadFile(filepath.Join("../../examples", p.ID, rel))
			if e != nil {
				return e
			}
			if !bytes.Equal(actual, expected) {
				t.Fatalf("published file %s differs from example; run scripts/package_plugins.py", rel)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestStoreProxyCatalogAndInstall(t *testing.T) {
	store, p, data := fixtureStore(t)
	catalog, _ := json.Marshal(Catalog{SchemaVersion: 1, Plugins: []StorePlugin{p}})
	var requests []string
	store.UseGHProxy = true
	store.Client.Transport = storeTransport(func(r *http.Request) (*http.Response, error) {
		requests = append(requests, r.URL.String())
		if !strings.HasPrefix(r.URL.String(), GHProxyPrefix) {
			t.Fatalf("proxy bypass: %s", r.URL)
		}
		body := data
		if strings.HasSuffix(r.URL.Path, ".json") {
			body = catalog
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(body)), Header: make(http.Header), Request: r}, nil
	})
	if _, err := store.Fetch(context.Background(), DefaultCatalogURL); err != nil {
		t.Fatal(err)
	}
	m := NewManager(context.Background(), filepath.Join(t.TempDir(), "plugins"))
	defer m.Close()
	if _, err := store.Install(context.Background(), m, p); err != nil {
		t.Fatal(err)
	}
	if len(requests) != 2 || requests[0] != GHProxyPrefix+DefaultCatalogURL || requests[1] != GHProxyPrefix+p.URL {
		t.Fatal(requests)
	}
	p.SHA256 = strings.Repeat("0", 64)
	if _, err := store.Install(context.Background(), m, p); err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatal("proxy bypassed hash verification", err)
	}
}
func TestStoreProxyRedirects(t *testing.T) {
	for _, target := range []string{
		"https://raw.githubusercontent.com/owner/repo/main/index.json",
		GHProxyPrefix + "https://github.com/owner/repo/raw/main/index.json",
		"https://evil.example/file",
		"https://gh-proxy.com/https://evil.example/file",
		"http://gh-proxy.com/https://github.com/owner/repo/file",
		"https://gh-proxy.com.evil.example/https://github.com/owner/repo/file",
	} {
		t.Run(target, func(t *testing.T) {
			store, _, _ := fixtureStore(t)
			store.UseGHProxy = true
			calls := 0
			store.Client.Transport = storeTransport(func(r *http.Request) (*http.Response, error) {
				calls++
				if calls == 1 {
					return &http.Response{StatusCode: 302, Body: io.NopCloser(strings.NewReader("")), Header: http.Header{"Location": []string{target}}, Request: r}, nil
				}
				expected := target
				if githubURL(expected) {
					expected = GHProxyPrefix + expected
				}
				if r.URL.String() != expected {
					t.Fatal("redirect bypassed proxy", r.URL)
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"schemaVersion":1,"plugins":[]}`)), Header: make(http.Header), Request: r}, nil
			})
			_, err := store.Fetch(context.Background(), DefaultCatalogURL)
			valid := githubURL(target) || strings.HasPrefix(target, GHProxyPrefix) && githubURL(strings.TrimPrefix(target, GHProxyPrefix))
			if valid && err != nil {
				t.Fatal(err)
			}
			if !valid && (err == nil || calls != 1) {
				t.Fatal("accepted unsafe redirect", err, calls)
			}
		})
	}
}

func TestStoreSafeUpdateAtomicReplaceAndFailurePreservesOld(t *testing.T) {
	readPkg := func(rel, id, name, ver string) (StorePlugin, []byte) {
		t.Helper()
		data, err := os.ReadFile(rel)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(data)
		return StorePlugin{
			ID:          id,
			Name:        name,
			Version:     ver,
			Description: "Text tools",
			Author:      "Sunmedalia",
			Repository:  "https://github.com/Sunmedalia/SunBook-plugins",
			Runtime:     "Python 3.9+",
			URL:         "https://raw.githubusercontent.com/Sunmedalia/SunBook-plugins/main/packages/" + filepath.Base(rel),
			SHA256:      hex.EncodeToString(sum[:]),
		}, data
	}

	pOld, dataOld := readPkg("../../marketplace/packages/text-tools-1.0.0.zip", "text-tools", "Text Tools", "1.0.0")
	pNew, dataNew := readPkg("../../marketplace/packages/text-tools-1.0.4.zip", "text-tools", "Text Tools", "1.0.4")

	serve := map[string][]byte{
		pOld.URL: dataOld,
		pNew.URL: dataNew,
	}
	store := Store{Client: &http.Client{Transport: storeTransport(func(r *http.Request) (*http.Response, error) {
		body, ok := serve[r.URL.String()]
		if !ok {
			return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("missing")), Header: make(http.Header), Request: r}, nil
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(body)), Header: make(http.Header), Request: r}, nil
	})}}

	m := NewManager(context.Background(), filepath.Join(t.TempDir(), "plugins"))
	defer m.Close()

	// Updating a plugin that is not installed yet must fail cleanly.
	if _, err := store.Update(context.Background(), m, pNew); err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Fatalf("expected not-installed error, got %v", err)
	}

	// Install v1.0.0 and record its fingerprint.
	if _, err := store.Install(context.Background(), m, pOld); err != nil {
		t.Fatal(err)
	}
	if err := m.Refresh(nil); err != nil {
		t.Fatal(err)
	}
	oldSnap := m.Snapshot()
	if len(oldSnap) != 1 || oldSnap[0].Entry.Manifest.Version != "1.0.0" {
		t.Fatalf("unexpected initial snapshot: %+v", oldSnap)
	}
	oldFP := oldSnap[0].Entry.Fingerprint

	// Tampered hash, mismatched version, and HTTP error must leave v1.0.0 untouched with no leftover staging dirs.
	for _, tc := range []struct {
		name string
		mod  func(*StorePlugin)
	}{
		{"hash", func(p *StorePlugin) { p.SHA256 = strings.Repeat("a", 64) }},
		{"version", func(p *StorePlugin) { p.Version = "9.9.9" }},
		{"http404", func(p *StorePlugin) {
			p.URL = "https://raw.githubusercontent.com/Sunmedalia/SunBook-plugins/main/packages/missing.zip"
		}},
	} {
		t.Run("failure_"+tc.name, func(t *testing.T) {
			bad := pNew
			tc.mod(&bad)
			if _, err := store.Update(context.Background(), m, bad); err == nil {
				t.Fatalf("case %s unexpectedly succeeded", tc.name)
			}
			if err := m.Refresh(nil); err != nil {
				t.Fatal(err)
			}
			snap := m.Snapshot()
			if len(snap) != 1 || snap[0].Entry.Manifest.Version != "1.0.0" || snap[0].Entry.Fingerprint != oldFP {
				t.Fatalf("failed update altered installed plugin: %+v", snap)
			}
			entries, _ := os.ReadDir(m.Directory)
			if len(entries) != 1 || entries[0].Name() != "text-tools" {
				t.Fatalf("leftover temp dirs after failed update: %v", entries)
			}
		})
	}

	// Valid update atomically replaces v1.0.0 -> v1.0.4 and keeps it disabled.
	id, err := store.Update(context.Background(), m, pNew)
	if err != nil || id != "text-tools" {
		t.Fatalf("valid update failed: id=%q err=%v", id, err)
	}
	snap := m.Snapshot()
	if len(snap) != 1 || snap[0].Entry.Manifest.Version != "1.0.4" || snap[0].State != Disabled {
		t.Fatalf("unexpected post-update snapshot: %+v", snap)
	}
	entries, _ := os.ReadDir(m.Directory)
	if len(entries) != 1 || entries[0].Name() != "text-tools" {
		t.Fatalf("leftover temp/backup dirs after update: %v", entries)
	}

	// Defense in depth: even if old preferences with old fingerprint are still
	// on disk (e.g. crash before config save), Refresh must require review and
	// never auto-run the updated code.
	if err := m.Refresh(map[string]Preference{"text-tools": {Enabled: true, Fingerprint: oldFP}}); err != nil {
		t.Fatal(err)
	}
	snap = m.Snapshot()
	if len(snap) != 1 || snap[0].State != Review {
		t.Fatalf("expected Review state for old fingerprint after update, got %+v", snap)
	}

	// Symlink target directory must be rejected by Manager.Update.
	symMgr := NewManager(context.Background(), filepath.Join(t.TempDir(), "plugins"))
	defer symMgr.Close()
	if err := os.MkdirAll(symMgr.Directory, 0700); err != nil {
		t.Fatal(err)
	}
	realOutside := t.TempDir()
	if err := os.Symlink(realOutside, filepath.Join(symMgr.Directory, "text-tools")); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(context.Background(), symMgr, pNew); err == nil || !strings.Contains(err.Error(), "regular directory") {
		t.Fatalf("expected symlink target to be rejected, got %v", err)
	}

	// Verify Store.Update routes through gh-proxy when enabled and still checks SHA-256.
	proxyStore := store
	proxyStore.UseGHProxy = true
	var proxyURLs []string
	proxyStore.Client = &http.Client{Transport: storeTransport(func(r *http.Request) (*http.Response, error) {
		proxyURLs = append(proxyURLs, r.URL.String())
		if !strings.HasPrefix(r.URL.String(), GHProxyPrefix) {
			t.Fatalf("update bypassed gh-proxy: %s", r.URL)
		}
		rawURL := strings.TrimPrefix(r.URL.String(), GHProxyPrefix)
		body, ok := serve[rawURL]
		if !ok {
			return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("missing")), Header: make(http.Header), Request: r}, nil
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(body)), Header: make(http.Header), Request: r}, nil
	})}
	if _, err := proxyStore.Update(context.Background(), m, pNew); err != nil {
		t.Fatalf("gh-proxy update failed: %v", err)
	}
	if len(proxyURLs) != 1 || proxyURLs[0] != GHProxyPrefix+pNew.URL {
		t.Fatalf("unexpected proxy URLs: %v", proxyURLs)
	}
}

func TestManagerUpdateRollbackStatesBackupAndRunningWorker(t *testing.T) {
	makeSource := func(t *testing.T, id, version string) string {
		t.Helper()
		src := filepath.Join(t.TempDir(), id)
		if err := os.Mkdir(src, 0700); err != nil {
			t.Fatal(err)
		}
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		manifest := Manifest{
			ID:          id,
			Name:        "Demo",
			Version:     version,
			APIVersion:  1,
			Command:     []string{exe, "-test.run=TestPluginHelper", "--", "ok"},
			Permissions: []string{ReadDocument},
			Commands:    []Command{{ID: "run", Title: "Run demo"}},
		}
		raw, _ := json.Marshal(manifest)
		if err := os.WriteFile(filepath.Join(src, "plugin.json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
		return src
	}

	t.Run("failed_store_update_keeps_running_worker_uninterrupted", func(t *testing.T) {
		m, entry := fixture(t, "ok", []string{ReadDocument})
		enable(t, m, entry)
		badPkg := StorePlugin{
			ID:          "demo",
			Name:        "Demo",
			Version:     "2.0.0",
			Description: "Demo v2",
			Author:      "Sunmedalia",
			Repository:  "https://github.com/Sunmedalia/SunBook-plugins",
			Runtime:     "test",
			URL:         "https://raw.githubusercontent.com/Sunmedalia/SunBook-plugins/main/packages/demo-2.0.0.zip",
			SHA256:      strings.Repeat("0", 64),
		}
		store := Store{Client: &http.Client{Transport: storeTransport(func(r *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("not-matching-bytes")), Header: make(http.Header), Request: r}, nil
		})}}
		if _, err := store.Update(context.Background(), m, badPkg); err == nil || !strings.Contains(err.Error(), "SHA-256") {
			t.Fatalf("expected SHA-256 mismatch error, got %v", err)
		}
		snap := m.Snapshot()
		if len(snap) != 1 || snap[0].State != Ready || snap[0].Entry.Manifest.Version != "1.0.0" {
			t.Fatalf("failed update disrupted running worker: %+v", snap)
		}
		if res, err := m.Invoke(context.Background(), "demo", Invocation{Command: "run", Document: &Document{Text: "hi"}}); err != nil || res.Message == "" {
			t.Fatalf("running worker failed to respond after failed update: res=%+v err=%v", res, err)
		}
	})

	t.Run("rename_failure_rolls_back_and_restarts_active_worker", func(t *testing.T) {
		m, entry := fixture(t, "ok", []string{ReadDocument})
		enable(t, m, entry)
		srcV2 := makeSource(t, "demo", "2.0.0")

		origRename := renamePluginPath
		defer func() { renamePluginPath = origRename }()
		calls := 0
		renamePluginPath = func(oldpath, newpath string) error {
			calls++
			if calls == 2 {
				return errors.New("injected replace failure")
			}
			return origRename(oldpath, newpath)
		}

		if _, err := m.Update(srcV2); err == nil || !strings.Contains(err.Error(), "injected replace failure") {
			t.Fatalf("expected injected replace failure, got %v", err)
		}
		waitState(t, m, Ready)
		snap := m.Snapshot()
		if len(snap) != 1 || snap[0].Entry.Manifest.Version != "1.0.0" {
			t.Fatalf("rollback did not preserve v1.0.0: %+v", snap)
		}
		entries, _ := os.ReadDir(m.Directory)
		if len(entries) != 1 || entries[0].Name() != "demo" {
			t.Fatalf("leftover staging/backup dirs after clean rollback: %v", entries)
		}
		if _, err := m.Invoke(context.Background(), "demo", Invocation{Command: "run", Document: &Document{Text: "hi"}}); err != nil {
			t.Fatalf("restarted worker failed after rollback: %v", err)
		}
	})

	t.Run("rename_failure_preserves_review_invalid_and_quarantined_states", func(t *testing.T) {
		srcV2 := makeSource(t, "demo", "2.0.0")

		// Review state preserved.
		mRev, _ := fixture(t, "ok", []string{ReadDocument})
		if err := mRev.Refresh(map[string]Preference{"demo": {Enabled: true, Fingerprint: "stale-fp"}}); err != nil {
			t.Fatal(err)
		}
		if mRev.Snapshot()[0].State != Review {
			t.Fatalf("expected Review setup, got %+v", mRev.Snapshot())
		}
		origRename := renamePluginPath
		defer func() { renamePluginPath = origRename }()
		renamePluginPath = func(oldpath, newpath string) error {
			return errors.New("injected backup rename failure")
		}
		if _, err := mRev.Update(srcV2); err == nil {
			t.Fatal("expected injected rename error")
		}
		if got := mRev.Snapshot()[0].State; got != Review {
			t.Fatalf("expected Review state restored after rename failure, got %s", got)
		}

		// Invalid state preserved.
		mInv, entryInv := fixture(t, "ok", []string{ReadDocument})
		if err := os.WriteFile(filepath.Join(entryInv.Directory, "plugin.json"), []byte("{bad"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := mInv.Refresh(nil); err != nil {
			t.Fatal(err)
		}
		if mInv.Snapshot()[0].State != Invalid {
			t.Fatalf("expected Invalid setup, got %+v", mInv.Snapshot())
		}
		if _, err := mInv.Update(srcV2); err == nil {
			t.Fatal("expected injected rename error")
		}
		if got := mInv.Snapshot()[0].State; got != Invalid {
			t.Fatalf("expected Invalid state restored after rename failure, got %s", got)
		}

		// Quarantined state preserved without restarting worker.
		origDelays := retryDelays
		retryDelays = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
		defer func() { retryDelays = origDelays }()
		mQ, entryQ := fixture(t, "bad-version", nil)
		if err := mQ.Refresh(map[string]Preference{"demo": {Enabled: true, Fingerprint: entryQ.Fingerprint}}); err != nil {
			t.Fatal(err)
		}
		waitState(t, mQ, Quarantined)
		if _, err := mQ.Update(srcV2); err == nil {
			t.Fatal("expected injected rename error")
		}
		if got := mQ.Snapshot()[0].State; got != Quarantined {
			t.Fatalf("expected Quarantined state preserved without restarting worker, got %s", got)
		}
	})

	t.Run("rollback_failure_preserves_backup_and_does_not_restart_worker", func(t *testing.T) {
		m, entry := fixture(t, "ok", []string{ReadDocument})
		enable(t, m, entry)
		srcV2 := makeSource(t, "demo", "2.0.0")

		origRename := renamePluginPath
		defer func() { renamePluginPath = origRename }()
		calls := 0
		renamePluginPath = func(oldpath, newpath string) error {
			calls++
			switch calls {
			case 1:
				return origRename(oldpath, newpath) // target -> backupTarget succeeds
			case 2:
				return errors.New("injected replace fail")
			default:
				return errors.New("injected rollback fail")
			}
		}

		_, err := m.Update(srcV2)
		if err == nil || !strings.Contains(err.Error(), "injected replace fail") ||
			!strings.Contains(err.Error(), "injected rollback fail") ||
			!strings.Contains(err.Error(), "backup preserved at") {
			t.Fatalf("expected combined replace+rollback+backup error, got %v", err)
		}
		// Backup directory must still exist on disk with the original v1.0.0 manifest.
		entries, _ := os.ReadDir(m.Directory)
		foundBackup := false
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".backup-") {
				if _, statErr := os.Stat(filepath.Join(m.Directory, e.Name(), "demo", "plugin.json")); statErr == nil {
					foundBackup = true
				}
			}
		}
		if !foundBackup {
			t.Fatalf("backup directory was deleted despite rollback failure; entries=%v", entries)
		}
		// Worker must NOT be restarted against a missing target directory.
		if got := m.Snapshot()[0].State; got != Invalid {
			t.Fatalf("expected Invalid state when target missing after rollback failure, got %s", got)
		}
	})

	t.Run("closed_manager_aborts_update_before_rename", func(t *testing.T) {
		m, entry := fixture(t, "ok", []string{ReadDocument})
		if err := m.Refresh(nil); err != nil {
			t.Fatal(err)
		}
		srcV2 := makeSource(t, "demo", "2.0.0")
		m.Close()
		if _, err := m.Update(srcV2); err == nil || !strings.Contains(err.Error(), "stopped") {
			t.Fatalf("expected stopped error on closed manager, got %v", err)
		}
		// Original v1.0.0 directory must remain untouched.
		got, err := ReadManifest(entry.Directory)
		if err != nil || got.Manifest.Version != "1.0.0" {
			t.Fatalf("closed manager update modified target: %+v err=%v", got, err)
		}
	})
}

func TestStoreSchemaV2MultiPlatformAndLegacyFallback(t *testing.T) {
	_, legacyPlugin, zipData := fixtureStore(t)
	sum := sha256.Sum256(zipData)
	hexSum := hex.EncodeToString(sum[:])
	curPlat := goruntime.GOOS + "/" + goruntime.GOARCH
	otherPlat := "plan9/mips"

	t.Run("resolves_exact_platform_artifact_and_installs", func(t *testing.T) {
		platURL := "https://github.com/Sunmedalia/SunBook-plugins/releases/download/plugins-v2.0.0/text-tools-1.0.0-" + goruntime.GOOS + "-" + goruntime.GOARCH + ".zip"
		otherURL := "https://github.com/Sunmedalia/SunBook-plugins/releases/download/plugins-v2.0.0/text-tools-1.0.0-plan9-mips.zip"
		p := StorePlugin{
			ID:          "text-tools",
			Name:        "Text Tools",
			Version:     "1.0.0",
			Description: "Native Go text tools",
			Author:      "Sunmedalia",
			Repository:  "https://github.com/Sunmedalia/SunBook-plugins",
			Runtime:     "Native Go binary",
			Platforms: map[string]StoreArtifact{
				curPlat:   {URL: platURL, SHA256: hexSum, Runtime: "Native Go (" + curPlat + ")"},
				otherPlat: {URL: otherURL, SHA256: strings.Repeat("b", 64)},
			},
		}
		rawCatalog, err := json.Marshal(Catalog{SchemaVersion: 2, Plugins: []StorePlugin{p}})
		if err != nil {
			t.Fatal(err)
		}
		var fetched []string
		store := Store{Client: &http.Client{Transport: storeTransport(func(r *http.Request) (*http.Response, error) {
			fetched = append(fetched, r.URL.String())
			switch r.URL.String() {
			case DefaultCatalogURL:
				return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(rawCatalog)), Header: make(http.Header), Request: r}, nil
			case platURL:
				return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(zipData)), Header: make(http.Header), Request: r}, nil
			default:
				return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("missing")), Header: make(http.Header), Request: r}, nil
			}
		})}}
		cat, err := store.Fetch(context.Background(), DefaultCatalogURL)
		if err != nil || cat.SchemaVersion != 2 || len(cat.Plugins) != 1 {
			t.Fatalf("unexpected v2 catalog fetch: cat=%+v err=%v", cat, err)
		}
		got := cat.Plugins[0]
		if !got.SupportsCurrentPlatform() || got.EffectiveRuntime() != "Native Go ("+curPlat+")" || got.CurrentSHA256() != hexSum {
			t.Fatalf("unexpected resolved metadata: runtime=%q sha=%q", got.EffectiveRuntime(), got.CurrentSHA256())
		}
		m := NewManager(context.Background(), filepath.Join(t.TempDir(), "plugins"))
		defer m.Close()
		if id, err := store.Install(context.Background(), m, got); err != nil || id != "text-tools" {
			t.Fatalf("v2 install failed: id=%q err=%v", id, err)
		}
		if len(fetched) != 2 || fetched[1] != platURL {
			t.Fatalf("expected download from %s, got %v", platURL, fetched)
		}
	})

	t.Run("unsupported_platform_rejected_cleanly", func(t *testing.T) {
		p := StorePlugin{
			ID:          "text-tools",
			Name:        "Text Tools",
			Version:     "1.0.0",
			Description: "Native Go text tools",
			Author:      "Sunmedalia",
			Repository:  "https://github.com/Sunmedalia/SunBook-plugins",
			Runtime:     "Native Go binary",
			Platforms: map[string]StoreArtifact{
				otherPlat: {URL: "https://github.com/Sunmedalia/SunBook-plugins/releases/download/v2/other.zip", SHA256: hexSum},
			},
		}
		if p.SupportsCurrentPlatform() {
			t.Fatal("expected unsupported platform")
		}
		m := NewManager(context.Background(), filepath.Join(t.TempDir(), "plugins"))
		defer m.Close()
		store := Store{Client: &http.Client{}}
		if _, err := store.Install(context.Background(), m, p); err == nil || !strings.Contains(err.Error(), "does not provide a package for") {
			t.Fatalf("expected unsupported platform error, got %v", err)
		}
	})

	t.Run("default_url_404_falls_back_to_legacy_v1_catalog", func(t *testing.T) {
		rawLegacy, _ := json.Marshal(Catalog{SchemaVersion: 1, Plugins: []StorePlugin{legacyPlugin}})
		var urls []string
		store := Store{Client: &http.Client{Transport: storeTransport(func(r *http.Request) (*http.Response, error) {
			urls = append(urls, r.URL.String())
			if r.URL.String() == LegacyCatalogURL {
				return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(rawLegacy)), Header: make(http.Header), Request: r}, nil
			}
			return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("not found")), Header: make(http.Header), Request: r}, nil
		})}}
		cat, err := store.Fetch(context.Background(), DefaultCatalogURL)
		if err != nil || cat.SchemaVersion != 1 || len(cat.Plugins) != 1 {
			t.Fatalf("expected legacy fallback catalog, got cat=%+v err=%v", cat, err)
		}
		if len(urls) != 2 || urls[0] != DefaultCatalogURL || urls[1] != LegacyCatalogURL {
			t.Fatalf("unexpected fallback request sequence: %v", urls)
		}
	})

	t.Run("schema_validation_enforces_v1_and_v2_invariants", func(t *testing.T) {
		// Schema 1 must reject platforms field.
		badV1 := Catalog{
			SchemaVersion: 1,
			Plugins: []StorePlugin{{
				ID: "demo", Name: "Demo", Version: "1.0.0", Description: "d", Author: "a",
				Repository: "https://github.com/o/r", Runtime: "Go",
				URL: "https://github.com/o/r/releases/download/v1/demo.zip", SHA256: hexSum,
				Platforms: map[string]StoreArtifact{
					curPlat: {URL: "https://github.com/o/r/releases/download/v1/demo.zip", SHA256: hexSum},
				},
			}},
		}
		// Schema 2 must reject invalid platform key and missing artifacts.
		badPlatKey := Catalog{
			SchemaVersion: 2,
			Plugins: []StorePlugin{{
				ID: "demo", Name: "Demo", Version: "1.0.0", Description: "d", Author: "a",
				Repository: "https://github.com/o/r", Runtime: "Go",
				Platforms: map[string]StoreArtifact{
					"../evil": {URL: "https://github.com/o/r/releases/download/v1/demo.zip", SHA256: hexSum},
				},
			}},
		}
		noArtifacts := Catalog{
			SchemaVersion: 2,
			Plugins: []StorePlugin{{
				ID: "demo", Name: "Demo", Version: "1.0.0", Description: "d", Author: "a",
				Repository: "https://github.com/o/r", Runtime: "Go",
			}},
		}
		for _, tc := range []struct {
			name string
			cat  Catalog
		}{
			{"v1_with_platforms", badV1},
			{"v2_bad_platform_key", badPlatKey},
			{"v2_no_artifacts", noArtifacts},
		} {
			t.Run(tc.name, func(t *testing.T) {
				raw, _ := json.Marshal(tc.cat)
				store := Store{Client: &http.Client{Transport: storeTransport(func(r *http.Request) (*http.Response, error) {
					return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(raw)), Header: make(http.Header), Request: r}, nil
				})}}
				if _, err := store.Fetch(context.Background(), DefaultCatalogURL); err == nil {
					t.Fatalf("case %s unexpectedly accepted", tc.name)
				}
			})
		}
	})
}

func TestStoreResolveArtifactWindowsPlatformsAndArm64Fallback(t *testing.T) {
	amd64Art := StoreArtifact{
		URL:     "https://github.com/Sunmedalia/SunBook-plugins/releases/download/plugins-v2.1.0/text-tools-2.0.0-windows-amd64.zip",
		SHA256:  strings.Repeat("a", 64),
		Runtime: "Native Go (windows/amd64)",
	}
	arm64Art := StoreArtifact{
		URL:     "https://github.com/Sunmedalia/SunBook-plugins/releases/download/plugins-v2.1.0/text-tools-2.0.0-windows-arm64.zip",
		SHA256:  strings.Repeat("b", 64),
		Runtime: "Native Go (windows/arm64)",
	}

	both := StorePlugin{
		ID:      "text-tools",
		Runtime: "Native Go binary",
		Platforms: map[string]StoreArtifact{
			"windows/amd64": amd64Art,
			"windows/arm64": arm64Art,
		},
	}
	if got, ok := both.ResolveArtifact("windows", "amd64"); !ok || got != amd64Art {
		t.Fatalf("windows/amd64 exact match = (%+v, %v), want %+v", got, ok, amd64Art)
	}
	if got, ok := both.ResolveArtifact("windows", "arm64"); !ok || got != arm64Art {
		t.Fatalf("windows/arm64 exact match = (%+v, %v), want %+v", got, ok, arm64Art)
	}

	amd64Only := StorePlugin{
		ID:      "text-tools",
		Runtime: "Native Go binary",
		Platforms: map[string]StoreArtifact{
			"windows/amd64": amd64Art,
		},
	}
	if got, ok := amd64Only.ResolveArtifact("windows", "arm64"); !ok || got != amd64Art {
		t.Fatalf("windows/arm64 fallback to windows/amd64 = (%+v, %v), want %+v", got, ok, amd64Art)
	}
	if _, ok := amd64Only.ResolveArtifact("windows", "386"); ok {
		t.Fatal("windows/386 must not fall back to windows/amd64")
	}
	if _, ok := amd64Only.ResolveArtifact("linux", "arm64"); ok {
		t.Fatal("linux/arm64 must not match windows/amd64")
	}
}
