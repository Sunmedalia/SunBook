package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"sunbook/internal/plugin"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestPluginPackDeterministicZipAndStoreV2RoundTrip(t *testing.T) {
	pluginsDir, err := filepath.Abs("../../plugins")
	if err != nil {
		t.Fatal(err)
	}
	curTarget := runtime.GOOS + "/" + runtime.GOARCH
	out1 := filepath.Join(t.TempDir(), "mp1")
	out2 := filepath.Join(t.TempDir(), "mp2")
	const baseURL = "https://github.com/Sunmedalia/SunBook-plugins/releases/download/plugins-v2.0.0"

	for _, out := range []string{out1, out2} {
		if err := run([]string{
			"package",
			"--plugins-dir", pluginsDir,
			"--plugin", "text-tools",
			"--targets", curTarget,
			"--base-url", baseURL,
			"--output", out,
		}); err != nil {
			t.Fatalf("pluginpack package failed: %v", err)
		}
	}

	index1, err := os.ReadFile(filepath.Join(out1, "index-v2.json"))
	if err != nil {
		t.Fatal(err)
	}
	index2, err := os.ReadFile(filepath.Join(out2, "index-v2.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(index1, index2) {
		t.Fatalf("non-deterministic index-v2.json:\n---1---\n%s\n---2---\n%s", string(index1), string(index2))
	}

	// Verify Store.Fetch + Store.Install consumes the generated index-v2.json and ZIP seamlessly.
	store := plugin.Store{Client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() == plugin.DefaultCatalogURL {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(index1)), Header: make(http.Header), Request: r}, nil
		}
		if strings.HasPrefix(r.URL.String(), baseURL+"/") {
			name := strings.TrimPrefix(r.URL.String(), baseURL+"/")
			data, rErr := os.ReadFile(filepath.Join(out1, "packages", name))
			if rErr != nil {
				return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("missing")), Header: make(http.Header), Request: r}, nil
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(data)), Header: make(http.Header), Request: r}, nil
		}
		return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("not found")), Header: make(http.Header), Request: r}, nil
	})}}

	cat, err := store.Fetch(context.Background(), plugin.DefaultCatalogURL)
	if err != nil || cat.SchemaVersion != 2 || len(cat.Plugins) != 1 {
		t.Fatalf("Store.Fetch failed on generated v2 catalog: cat=%+v err=%v", cat, err)
	}
	mgr := plugin.NewManager(context.Background(), filepath.Join(t.TempDir(), "plugins"))
	defer mgr.Close()
	id, err := store.Install(context.Background(), mgr, cat.Plugins[0])
	if err != nil || id != "text-tools" {
		t.Fatalf("Store.Install failed on generated Go plugin zip: id=%q err=%v", id, err)
	}
	binInfo, err := os.Stat(filepath.Join(mgr.Directory, "text-tools", "text-tools"))
	if err != nil || binInfo.Mode().Perm()&0100 == 0 {
		t.Fatalf("installed native Go binary missing executable permission: info=%v err=%v", binInfo, err)
	}
}

func TestPluginPackMergeCatalog(t *testing.T) {
	dir := t.TempDir()
	catA := `{"schemaVersion":2,"plugins":[{"id":"text-tools","name":"Text Tools","version":"2.0.0","description":"Desc","author":"Sunmedalia","repository":"https://github.com/Sunmedalia/SunBook-plugins","runtime":"Native Go","platforms":{"linux/amd64":{"url":"https://github.com/Sunmedalia/SunBook-plugins/releases/download/v2/a.zip","sha256":"` + strings.Repeat("a", 64) + `"}}}]}`
	catB := `{"schemaVersion":2,"plugins":[{"id":"text-tools","name":"Text Tools","version":"2.0.0","description":"Desc","author":"Sunmedalia","repository":"https://github.com/Sunmedalia/SunBook-plugins","runtime":"Native Go","platforms":{"darwin/arm64":{"url":"https://github.com/Sunmedalia/SunBook-plugins/releases/download/v2/b.zip","sha256":"` + strings.Repeat("b", 64) + `"}}}]}`
	pA := filepath.Join(dir, "a.json")
	pB := filepath.Join(dir, "b.json")
	out := filepath.Join(dir, "merged.json")
	_ = os.WriteFile(pA, []byte(catA), 0644)
	_ = os.WriteFile(pB, []byte(catB), 0644)
	if err := run([]string{"merge-catalog", "--inputs", pA + "," + pB, "--output", out}); err != nil {
		t.Fatalf("merge-catalog failed: %v", err)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "linux/amd64") || !strings.Contains(string(raw), "darwin/arm64") {
		t.Fatalf("merged catalog missing platforms:\n%s", string(raw))
	}
}
