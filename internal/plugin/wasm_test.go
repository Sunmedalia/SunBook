package plugin

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testWasmPluginSource = `package main

import (
	"bufio"
	"encoding/json"
	"os"
	"strings"
)

type req struct {
	JSONRPC string          ` + "`json:\"jsonrpc\"`" + `
	ID      uint64          ` + "`json:\"id\"`" + `
	Method  string          ` + "`json:\"method\"`" + `
	Params  json.RawMessage ` + "`json:\"params\"`" + `
}

func main() {
	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 4096), 4*1024*1024)
	enc := json.NewEncoder(os.Stdout)
	for sc.Scan() {
		var r req
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			continue
		}
		var result any
		switch r.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": 1}
		case "ping":
			result = map[string]any{}
		case "execute":
			var inv struct {
				Command  string ` + "`json:\"command\"`" + `
				Document *struct {
					Text string ` + "`json:\"text\"`" + `
				} ` + "`json:\"document\"`" + `
			}
			_ = json.Unmarshal(r.Params, &inv)
			switch inv.Command {
			case "upper":
				txt := ""
				if inv.Document != nil {
					txt = inv.Document.Text
				}
				result = map[string]any{
					"message": "wasm upper ok",
					"edits":   []map[string]any{{"start": 0, "end": len(txt), "text": strings.ToUpper(txt)}},
				}
			case "escape-fs":
				_, err := os.ReadFile("/etc/hosts")
				if err != nil {
					result = map[string]any{"message": "denied:" + err.Error()}
				} else {
					result = map[string]any{"message": "allowed"}
				}
			case "hang":
				for {
				}
			case "oom":
				big := make([]byte, 128<<20)
				result = map[string]any{"message": string(big[:1])}
			}
		}
		_ = enc.Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      r.ID,
			"result":  result,
		})
	}
}
`

func buildTestWasmPlugin(t *testing.T) (root, dir string, entry Entry) {
	t.Helper()
	srcDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(srcDir, "go.mod"), []byte("module wasmtest\n\ngo 1.24\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "main.go"), []byte(testWasmPluginSource), 0600); err != nil {
		t.Fatal(err)
	}
	root = t.TempDir()
	dir = filepath.Join(root, "wasm-demo")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	outWasm := filepath.Join(dir, "plugin.wasm")
	cmd := exec.Command("go", "build", "-o", outWasm, ".")
	cmd.Dir = srcDir
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm", "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("compile WASI test plugin failed: %v\n%s", err, string(out))
	}
	manifest := Manifest{
		ID:          "wasm-demo",
		Name:        "WASM Demo",
		Version:     "1.0.0",
		APIVersion:  1,
		Runtime:     "wasm",
		Module:      "plugin.wasm",
		Permissions: []string{ReadDocument, EditDocument},
		Commands: []Command{
			{ID: "upper", Title: "Uppercase"},
			{ID: "escape-fs", Title: "Attempt Host FS Read"},
			{ID: "hang", Title: "Infinite Loop"},
			{ID: "oom", Title: "Exceed Memory Cap"},
		},
	}
	raw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	entry, err = ReadManifest(dir)
	if err != nil {
		t.Fatal(err)
	}
	return root, dir, entry
}

func TestWasmPluginLifecycleSandboxTimeoutAndMemoryCap(t *testing.T) {
	root, dir, entry := buildTestWasmPlugin(t)
	if !strings.Contains(IsolationDescription(entry.Manifest), "WebAssembly WASI sandbox") {
		t.Fatalf("unexpected wasm isolation description: %q", IsolationDescription(entry.Manifest))
	}

	// 1. plugin.Check validates initialize + ping over WASI.
	if err := Check(context.Background(), dir); err != nil {
		t.Fatalf("Check on wasm plugin failed: %v", err)
	}

	// 2. Full Manager lifecycle + command execution + filesystem isolation.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mgr := NewManager(ctx, root)
	defer mgr.Close()
	if err := mgr.Refresh(map[string]Preference{
		entry.Manifest.ID: {Enabled: true, Fingerprint: entry.Fingerprint},
	}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		snap := mgr.Snapshot()
		if len(snap) == 1 && snap[0].State == Ready {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("wasm plugin did not become Ready: %+v", snap)
		}
		time.Sleep(20 * time.Millisecond)
	}

	res, err := mgr.Invoke(context.Background(), entry.Manifest.ID, Invocation{
		Command:  "upper",
		Document: &Document{Path: "/tmp/a.txt", Version: 1, Text: "hello wasm"},
	})
	if err != nil {
		t.Fatalf("wasm upper command failed: %v", err)
	}
	if res.Message != "wasm upper ok" || len(res.Edits) != 1 || res.Edits[0].Text != "HELLO WASM" {
		t.Fatalf("unexpected wasm edit result: %+v", res)
	}

	// 3. Zero-filesystem WASI sandbox denies host file reads.
	fsRes, err := mgr.Invoke(context.Background(), entry.Manifest.ID, Invocation{Command: "escape-fs"})
	if err != nil {
		t.Fatalf("escape-fs returned error instead of denied result: %v", err)
	}
	if !strings.HasPrefix(fsRes.Message, "denied:") {
		t.Fatalf("WASI sandbox allowed host filesystem read: %+v", fsRes)
	}

	// 4. Context deadline kills infinite loop cleanly without hanging.
	w, err := startWasmWorker(entry)
	if err != nil {
		t.Fatal(err)
	}
	defer w.stop()
	hangCtx, hangCancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer hangCancel()
	if err := w.call(hangCtx, "execute", Invocation{Command: "hang"}, nil); err == nil {
		t.Fatal("infinite loop wasm call unexpectedly succeeded")
	}

	// 5. 64 MiB linear memory limit traps memory bomb cleanly.
	oomCtx, oomCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer oomCancel()
	if err := w.call(oomCtx, "execute", Invocation{Command: "oom"}, nil); err == nil {
		t.Fatal("128 MiB memory bomb unexpectedly bypassed 64 MiB WASI cap")
	}
}

func TestWasmManifestValidation(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "bad-wasm")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "plugin.wasm"), []byte{0x00, 0x61, 0x73, 0x6d}, 0600); err != nil {
		t.Fatal(err)
	}
	// Reject network permission on WASI plugin.
	bad := `{"id":"bad-wasm","name":"Bad","version":"1.0.0","apiVersion":1,"runtime":"wasm","module":"plugin.wasm","permissions":["network"],"commands":[{"id":"run","title":"Run"}]}`
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(bad), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadManifest(dir); err == nil || !strings.Contains(err.Error(), "network") {
		t.Fatalf("expected network rejection for wasm manifest, got %v", err)
	}
	// Reject path traversal in module field.
	trav := `{"id":"bad-wasm","name":"Bad","version":"1.0.0","apiVersion":1,"runtime":"wasm","module":"../evil.wasm","commands":[{"id":"run","title":"Run"}]}`
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(trav), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadManifest(dir); err == nil {
		t.Fatal("expected path traversal rejection for wasm module")
	}
}
