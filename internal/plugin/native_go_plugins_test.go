package plugin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"
	"time"
)

func buildNativeGoPluginForTest(t *testing.T, id string) string {
	t.Helper()
	pluginsRoot, err := filepath.Abs("../../plugins")
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), id)
	if err := os.MkdirAll(dest, 0700); err != nil {
		t.Fatal(err)
	}
	binName := id
	if goruntime.GOOS == "windows" {
		binName += ".exe"
	}
	binPath := filepath.Join(dest, binName)
	cmd := exec.Command("go", "build", "-trimpath", "-o", binPath, "./"+id)
	cmd.Dir = pluginsRoot
	if goruntime.GOOS != "darwin" || id != "system-monitor" {
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build native Go plugin %s failed: %v\n%s", id, err, string(out))
	}
	if err := os.Chmod(binPath, 0755); err != nil {
		t.Fatal(err)
	}
	manifestBytes, err := os.ReadFile(filepath.Join(pluginsRoot, id, "plugin.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dest, "plugin.json"), manifestBytes, 0600); err != nil {
		t.Fatal(err)
	}
	return dest
}

func waitPluginReady(t *testing.T, m *Manager, id string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		for _, s := range m.Snapshot() {
			if s.Entry.Manifest.ID == id && s.State == Ready {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("native Go plugin %s did not become Ready: %+v", id, m.Snapshot())
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func TestNativeGoOfficialPluginsEndToEndInSandbox(t *testing.T) {
	allIDs := []string{
		"text-tools",
		"markdown-tools",
		"send-to-terminal",
		"system-monitor",
		"ai-explain",
		"ai-complete",
	}

	// Build and validate all 6 official Go plugins with plugin.Check first.
	installedRoot := filepath.Join(t.TempDir(), "plugins")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mgr := NewManager(ctx, installedRoot)
	defer mgr.Close()

	prefs := make(map[string]Preference, len(allIDs))
	for _, id := range allIDs {
		bundle := buildNativeGoPluginForTest(t, id)
		if err := Check(context.Background(), bundle); err != nil {
			t.Fatalf("Check(%s) failed: %v", id, err)
		}
		if _, err := mgr.Install(bundle); err != nil {
			t.Fatalf("Install(%s) failed: %v", id, err)
		}
		entry, err := ReadManifest(filepath.Join(installedRoot, id))
		if err != nil {
			t.Fatalf("ReadManifest(%s) failed: %v", id, err)
		}
		prefs[id] = Preference{Enabled: true, Fingerprint: entry.Fingerprint}
	}

	if err := mgr.Refresh(prefs); err != nil {
		t.Fatal(err)
	}
	for _, id := range allIDs {
		waitPluginReady(t, mgr, id)
	}

	t.Run("text-tools", func(t *testing.T) {
		doc := &Document{
			Path:       "/tmp/a.txt",
			Version:    1,
			Text:       "中 hello Straße ﬃ",
			Selections: []Position{{Anchor: 4, Head: 9}, {Anchor: 10, Head: len("中 hello Straße ﬃ")}},
		}
		res, err := mgr.Invoke(context.Background(), "text-tools", Invocation{Command: "uppercase-selection", Document: doc})
		if err != nil || len(res.Edits) != 2 || res.Edits[0].Text != "HELLO" || res.Edits[1].Text != "STRASSE FFI" {
			t.Fatalf("text-tools uppercase failed: res=%+v err=%v", res, err)
		}
	})

	t.Run("markdown-tools", func(t *testing.T) {
		doc := &Document{Path: "/tmp/doc.md", Version: 1, Text: "# Title ###\n* item\n- [X] done\n"}
		res, err := mgr.Invoke(context.Background(), "markdown-tools", Invocation{Command: "format-preview", Document: doc})
		if err != nil || res.Preview == nil || !strings.Contains(res.Preview.Text, "- [x] done") {
			t.Fatalf("markdown-tools format-preview failed: res=%+v err=%v", res, err)
		}
	})

	t.Run("send-to-terminal", func(t *testing.T) {
		doc := &Document{Path: "/tmp/main.go", Version: 1, Text: "fmt.Println(1)\n", Selections: []Position{{Anchor: 0, Head: 14}}}
		res, err := mgr.Invoke(context.Background(), "send-to-terminal", Invocation{
			Command:   "send-reference-to-agent",
			Document:  doc,
			Terminals: []TerminalInfo{{ID: 1, Active: true, Agent: "claude", AgentName: "Claude Code"}},
		})
		if err != nil || res.Terminal == nil || res.Terminal.Text != "@/tmp/main.go:L1 " {
			t.Fatalf("send-to-terminal failed: res=%+v err=%v", res, err)
		}
	})

	t.Run("system-monitor", func(t *testing.T) {
		sbRes, err := mgr.InvokeStatusBar(context.Background(), "system-monitor", "status-bar", nil)
		if err != nil || sbRes.StatusBar == nil || !strings.Contains(sbRes.StatusBar.Text, "CPU") {
			t.Fatalf("system-monitor status-bar failed: res=%+v err=%v", sbRes, err)
		}
		dashRes, err := mgr.Invoke(context.Background(), "system-monitor", Invocation{Command: "dashboard"})
		if err != nil || dashRes.Popover == nil || len(dashRes.Popover.Tabs) != 2 || dashRes.Popover.Tabs[0].ID != "overview" || dashRes.Popover.Tabs[1].ID != "top" {
			t.Fatalf("system-monitor dashboard popover failed: res=%+v err=%v", dashRes, err)
		}
		if goruntime.GOOS == "darwin" {
			if !strings.Contains(dashRes.Popover.Tabs[0].Text, "| CPU 0 |") || strings.Contains(dashRes.Popover.Tabs[0].Text, "Estimated from 1m load average") {
				t.Fatalf("darwin system-monitor missing native Mach per-core metrics:\n%s", dashRes.Popover.Tabs[0].Text)
			}
		}
	})

	t.Run("ai-explain-and-ai-complete", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if strings.HasSuffix(r.URL.Path, "/v1/completions") {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"choices": []map[string]any{{"text": "return a + b"}},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"choices": []map[string]any{
					{"message": map[string]any{"content": "## Native Go Explain OK"}},
				},
			})
		}))
		defer srv.Close()

		explainSettings := map[string]any{"endpoint": srv.URL + "/v1/chat/completions", "model": "mock"}
		deadline := time.Now().Add(5 * time.Second)
		for {
			res, err := mgr.Invoke(context.Background(), "ai-explain", Invocation{
				Command:  "explain-file",
				Settings: explainSettings,
				Document: &Document{Path: "/tmp/a.go", Version: 1, Text: "package main\nfunc main() {}\n"},
			})
			if err != nil {
				t.Fatalf("ai-explain failed: %v", err)
			}
			if !res.Pending {
				if res.Preview == nil || !strings.Contains(res.Preview.Text, "## Native Go Explain OK") {
					t.Fatalf("unexpected ai-explain result: %+v", res)
				}
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("ai-explain polling timed out")
			}
			time.Sleep(25 * time.Millisecond)
		}

		compSettings := map[string]any{"endpoint": srv.URL + "/v1/completions", "api-mode": "fim", "model": "mock"}
		deadline = time.Now().Add(5 * time.Second)
		for {
			res, err := mgr.InvokeInlineCompletion(context.Background(), "ai-complete", "inline-complete", compSettings, InlineCompletionContext{
				Path:      "/tmp/a.go",
				Language:  "go",
				Prefix:    "func sum(a, b int) int {\n\t",
				Suffix:    "\n}",
				RequestID: 42,
			})
			if err != nil {
				t.Fatalf("ai-complete failed: %v", err)
			}
			if !res.Pending {
				if res.InlineCompletion == nil || len(res.InlineCompletion.Items) != 1 || res.InlineCompletion.Items[0].Text != "return a + b" {
					t.Fatalf("unexpected ai-complete result: %+v", res)
				}
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("ai-complete polling timed out")
			}
			time.Sleep(25 * time.Millisecond)
		}
	})
}
