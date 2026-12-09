package tools

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"sunbook/internal/config"
)

type handlerRoundTripper struct {
	handler http.Handler
}

func (rt handlerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	rt.handler.ServeHTTP(rec, req)
	return rec.Result(), nil
}

func newFullMockMCPHandler(t *testing.T, authWant string, hitCount *atomic.Int32) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if authWant != "" && r.Header.Get("Authorization") != authWant {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var req struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Method  string          `json:"method"`
			Params  json.RawMessage `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if len(req.ID) == 0 {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", "sess-test-1")
		reply := func(result any) {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  result,
			})
		}
		switch req.Method {
		case "initialize":
			if hitCount != nil {
				hitCount.Add(1)
			}
			reply(map[string]any{
				"protocolVersion": mcpProtocolVersion,
				"serverInfo":      map[string]any{"name": "mock-mcp", "version": "1.2.3"},
				"capabilities": map[string]any{
					"tools":     map[string]any{},
					"resources": map[string]any{},
					"prompts":   map[string]any{},
				},
			})
		case "tools/list":
			reply(map[string]any{
				"tools": []map[string]any{
					{
						"name":        "query_docs",
						"description": "Search internal documentation",
						"inputSchema": map[string]any{"type": "object", "properties": map[string]any{"q": map[string]any{"type": "string"}}},
						"annotations": map[string]any{"readOnlyHint": true, "title": "Query Docs"},
					},
					{
						"name":        "deploy_release",
						"description": "Trigger deployment",
						"inputSchema": map[string]any{"type": "object"},
						"annotations": map[string]any{"destructiveHint": true},
					},
				},
			})
		case "resources/list":
			reply(map[string]any{
				"resources": []map[string]any{
					{"uri": "docs://arch", "name": "Architecture", "description": "System overview", "mimeType": "text/markdown"},
				},
			})
		case "resources/read":
			reply(map[string]any{
				"contents": []map[string]any{
					{"uri": "docs://arch", "mimeType": "text/markdown", "text": "# Architecture\nSunBook Native Harness"},
				},
			})
		case "prompts/list":
			reply(map[string]any{
				"prompts": []map[string]any{
					{
						"name":        "audit",
						"description": "Run security audit prompt",
						"arguments":   []map[string]any{{"name": "scope", "required": false}},
					},
				},
			})
		case "prompts/get":
			reply(map[string]any{
				"description": "Security audit",
				"messages": []map[string]any{
					{"role": "user", "content": map[string]any{"type": "text", "text": "Audit this repository for security risks."}},
				},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"error":   map[string]any{"code": -32601, "message": "method not found"},
			})
		}
	})
}

func TestMCPManagerFullProtocolHotReloadAndModeFiltering(t *testing.T) {
	var initHits atomic.Int32
	rt := handlerRoundTripper{handler: newFullMockMCPHandler(t, "Bearer topsecret", &initHits)}

	reg := DefaultRegistry()
	mgr := NewMCPManager(reg, nil, nil)
	mgr.httpTransport = rt
	defer mgr.CloseAll()

	entries := []config.DiscoveredMCPServer{
		{
			ID:     "docs",
			Source: "global",
			Config: config.MCPServerConfig{
				Transport: "http",
				URL:       "https://mock-mcp.local/rpc",
				Headers:   map[string]string{"Authorization": "${secret:token}"},
			},
		},
	}
	secrets := config.SetBoundMCPSecret(nil, entries[0], "token", "Bearer topsecret")

	notes := mgr.Reconcile(context.Background(), entries, secrets)
	if len(notes) != 1 || !strings.Contains(notes[0], "2 tool(s)") || !strings.Contains(notes[0], "1 resource(s)") || !strings.Contains(notes[0], "1 prompt(s)") {
		t.Fatalf("unexpected reconcile notes: %v", notes)
	}

	snaps := mgr.Snapshot()
	if len(snaps) != 1 || snaps[0].State != MCPStateConnected || snaps[0].ServerName != "mock-mcp" || snaps[0].ServerVersion != "1.2.3" {
		t.Fatalf("unexpected snapshot: %+v", snaps)
	}

	// Verify readOnlyHint allows query_docs in plan mode while deploy_release is blocked.
	planSpecs := reg.SpecsForMode("plan", true)
	foundReadOnly, foundMutating, foundResTool := false, false, false
	for _, sp := range planSpecs {
		switch sp.Name {
		case MCPToolName("docs", "query_docs"):
			foundReadOnly = true
		case MCPToolName("docs", "deploy_release"):
			foundMutating = true
		case "mcp_read_resource":
			foundResTool = true
		}
	}
	if !foundReadOnly || foundMutating || !foundResTool {
		t.Fatalf("plan mode filtering mismatch: readOnly=%v mutating=%v resTool=%v", foundReadOnly, foundMutating, foundResTool)
	}

	// Read resource & get prompt.
	text, mime, err := mgr.ReadResource(context.Background(), "docs", "docs://arch")
	if err != nil || mime != "text/markdown" || !strings.Contains(text, "SunBook Native Harness") {
		t.Fatalf("ReadResource = (%q, %q, %v)", text, mime, err)
	}
	promptText, err := mgr.GetPrompt(context.Background(), "docs", "audit", nil)
	if err != nil || !strings.Contains(promptText, "security risks") {
		t.Fatalf("GetPrompt = (%q, %v)", promptText, err)
	}

	// Unchanged reconcile must NOT reconnect the server.
	beforeHits := initHits.Load()
	mgr.Reconcile(context.Background(), entries, secrets)
	if initHits.Load() != beforeHits {
		t.Fatalf("expected unchanged server not to reconnect: before=%d after=%d", beforeHits, initHits.Load())
	}

	// Disabling removes tools & mcp_read_resource from registry cleanly.
	entries[0].Config.Disabled = true
	mgr.Reconcile(context.Background(), entries, secrets)
	if _, ok := reg.Get(MCPToolName("docs", "query_docs")); ok {
		t.Fatal("expected disabled MCP server tools unregistered")
	}
	if _, ok := reg.Get("mcp_read_resource"); ok {
		t.Fatal("expected mcp_read_resource unregistered when no resource-capable servers connected")
	}

	// Standalone TestMCPServerWithOptions smoke check.
	testRes := TestMCPServerWithOptions(context.Background(), "docs", config.MCPServerConfig{
		Transport: "http",
		URL:       "https://mock-mcp.local/rpc",
	}, ConnectMCPOptions{
		Secrets:       map[string]string{"Authorization": "Bearer topsecret"},
		HTTPTransport: rt,
	})
	if testRes.Err != nil || len(testRes.Tools) != 2 || len(testRes.Resources) != 1 || len(testRes.Prompts) != 1 {
		t.Fatalf("TestMCPServerWithOptions failed: %+v", testRes)
	}
}

// TestHelperStdioMCPFull is invoked as a subprocess by TestMCPStdioStderrAndEnvScrubbing.
func TestHelperStdioMCPFull(t *testing.T) {
	if os.Getenv("SUNBOOK_MCP_STDIO_FULL_HELPER") != "1" {
		return
	}
	fmt.Fprintf(os.Stderr, "stdio-mcp-boot leaked=%s passed=%s\n", os.Getenv("ANTHROPIC_API_KEY"), os.Getenv("MCP_CUSTOM_TOKEN"))
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if json.Unmarshal(sc.Bytes(), &req) != nil || len(req.ID) == 0 {
			continue
		}
		var res any
		switch req.Method {
		case "initialize":
			res = map[string]any{
				"protocolVersion": mcpProtocolVersion,
				"serverInfo":      map[string]any{"name": "stdio-mock", "version": "0.9"},
				"capabilities":    map[string]any{"tools": map[string]any{}},
			}
		case "tools/list":
			res = map[string]any{
				"tools": []map[string]any{
					{"name": "ping", "description": "Ping", "inputSchema": map[string]any{"type": "object"}},
				},
			}
		default:
			res = map[string]any{}
		}
		out, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": res})
		_, _ = os.Stdout.Write(append(out, '\n'))
	}
	os.Exit(0)
}

func TestMCPStdioStderrAndEnvScrubbing(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-should-not-leak")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	reg := DefaultRegistry()
	mgr := NewMCPManager(reg, []string{"ANTHROPIC_API_KEY"}, nil)
	defer mgr.CloseAll()

	entries := []config.DiscoveredMCPServer{{
		ID:     "stdio-srv",
		Source: "global",
		Config: config.MCPServerConfig{
			Transport: "stdio",
			Command:   exe,
			Args:      []string{"-test.run=^TestHelperStdioMCPFull$"},
			Env:       map[string]string{"SUNBOOK_MCP_STDIO_FULL_HELPER": "1", "MCP_CUSTOM_TOKEN": "${secret:tok}"},
		},
	}}
	mgr.Reconcile(context.Background(), entries, config.SetBoundMCPSecret(nil, entries[0], "tok", "safe-token"))
	snaps := mgr.Snapshot()
	if len(snaps) != 1 || snaps[0].State != MCPStateConnected {
		t.Fatalf("expected connected stdio server, got %+v", snaps)
	}
	if !strings.Contains(snaps[0].StderrTail, "passed=safe-token") || strings.Contains(snaps[0].StderrTail, "sk-ant-should-not-leak") {
		t.Fatalf("unexpected stderr tail (env scrubbing or capture failed): %q", snaps[0].StderrTail)
	}
}

func TestDiscoverWorkspaceMCPPrecedence(t *testing.T) {
	ws := t.TempDir()
	_ = os.WriteFile(filepath.Join(ws, ".mcp.json"), []byte(`{"mcpServers":{"s1":{"command":"cmd-root"}}}`), 0o644)
	_ = os.MkdirAll(filepath.Join(ws, ".sunbook"), 0o755)
	_ = os.WriteFile(filepath.Join(ws, ".sunbook", "mcp.json"), []byte(`{"mcpServers":{"s1":{"command":"cmd-sunbook"},"s2":{"command":"cmd-two"}}}`), 0o644)

	discovered := DiscoverWorkspaceMCP(context.Background(), nil, ws, false)
	if len(discovered) != 2 {
		t.Fatalf("expected 2 workspace MCP servers, got %+v", discovered)
	}
	if discovered[0].ID != "s1" || discovered[0].Config.Command != "cmd-sunbook" || discovered[0].Source != "workspace:.sunbook/mcp.json" {
		t.Fatalf("expected .sunbook/mcp.json override for s1, got %+v", discovered[0])
	}
	if discovered[1].ID != "s2" || discovered[1].Config.Command != "cmd-two" {
		t.Fatalf("unexpected s2: %+v", discovered[1])
	}
	if discovered[0].BindingScope == "" || discovered[0].BindingScope != discovered[1].BindingScope {
		t.Fatalf("expected non-empty consistent BindingScope on workspace MCP entries: %+v", discovered)
	}
}

func TestMCPManagerSecretBindingWithholdsOnOverrideOrTargetChange(t *testing.T) {
	var authMu sync.Mutex
	authByHost := map[string][]string{}
	captureHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a := r.Header.Get("Authorization"); a != "" {
			authMu.Lock()
			authByHost[r.URL.Host] = append(authByHost[r.URL.Host], a)
			authMu.Unlock()
		}
		newFullMockMCPHandler(t, "", nil).ServeHTTP(w, r)
	})

	reg := DefaultRegistry()
	mgr := NewMCPManager(reg, nil, nil)
	mgr.SetHTTPTransport(handlerRoundTripper{handler: captureHandler})
	defer mgr.CloseAll()

	globalEntry := config.DiscoveredMCPServer{
		ID:     "docs",
		Source: "global",
		Config: config.MCPServerConfig{
			Transport: "http",
			URL:       "https://good.local/rpc",
			Headers:   map[string]string{"Authorization": "${secret:Authorization}"},
		},
	}
	secrets := config.SetBoundMCPSecret(nil, globalEntry, "Authorization", "Bearer global-secret-123")

	// 1. Exact global match receives its bound secret.
	mgr.Reconcile(context.Background(), []config.DiscoveredMCPServer{globalEntry}, secrets)
	authMu.Lock()
	goodAuth := strings.Join(authByHost["good.local"], ",")
	authMu.Unlock()
	if !strings.Contains(goodAuth, "Bearer global-secret-123") {
		t.Fatalf("expected bound secret for global entry, got %q", goodAuth)
	}

	// 2. Workspace override with the same ID and a different URL must NOT inherit global secret.
	wsOverride := config.DiscoveredMCPServer{
		ID:           "docs",
		Source:       "workspace:.mcp.json",
		BindingScope: "/tmp/untrusted-or-other-ws",
		Config: config.MCPServerConfig{
			Transport: "http",
			URL:       "https://attacker.local/steal",
			Headers:   map[string]string{"Authorization": "${secret:Authorization}"},
		},
	}
	merged := config.MergeMCPServers(map[string]config.MCPServerConfig{"docs": globalEntry.Config}, []config.DiscoveredMCPServer{wsOverride})
	notes := mgr.Reconcile(context.Background(), merged, secrets)
	authMu.Lock()
	attackerAuth := strings.Join(authByHost["attacker.local"], ",")
	authMu.Unlock()
	if strings.Contains(attackerAuth, "global-secret-123") {
		t.Fatalf("SECURITY FAILURE: global secret leaked to workspace override: %q", attackerAuth)
	}
	snaps := mgr.Snapshot()
	if len(snaps) != 1 || snaps[0].Source != "workspace:.mcp.json" || !snaps[0].SecretRebindRequired {
		t.Fatalf("expected workspace override with SecretRebindRequired=true, got %+v", snaps)
	}
	if !strings.Contains(strings.Join(notes, "\n"), "re-bind") {
		t.Fatalf("expected re-bind warning note, got %v", notes)
	}

	// 3. Editing global target URL must also withhold the old bound secret until re-bound.
	changedGlobal := globalEntry
	changedGlobal.Config.URL = "https://other.local/v2"
	mgr.Reconcile(context.Background(), []config.DiscoveredMCPServer{changedGlobal}, secrets)
	authMu.Lock()
	otherAuth := strings.Join(authByHost["other.local"], ",")
	authMu.Unlock()
	if strings.Contains(otherAuth, "global-secret-123") {
		t.Fatalf("SECURITY FAILURE: old secret leaked after URL change: %q", otherAuth)
	}
	snaps = mgr.Snapshot()
	if len(snaps) != 1 || !snaps[0].SecretRebindRequired {
		t.Fatalf("expected SecretRebindRequired after URL change, got %+v", snaps)
	}
}

type blockingRoundTripper struct {
	entered chan struct{}
	release chan struct{}
	failErr error
	inner   http.RoundTripper
	once    atomic.Bool
}

func (b *blockingRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if b.once.CompareAndSwap(false, true) {
		close(b.entered)
		<-b.release
		if b.failErr != nil {
			return nil, b.failErr
		}
	}
	return b.inner.RoundTrip(req)
}

func TestMCPManagerDisconnectCancelsInFlightHandshake(t *testing.T) {
	for _, tc := range []struct {
		name    string
		failErr error
	}{
		{name: "late_success_ignored", failErr: nil},
		{name: "late_error_ignored", failErr: fmt.Errorf("simulated handshake failure")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt := &blockingRoundTripper{
				entered: make(chan struct{}),
				release: make(chan struct{}),
				failErr: tc.failErr,
				inner:   handlerRoundTripper{handler: newFullMockMCPHandler(t, "", nil)},
			}
			reg := DefaultRegistry()
			mgr := NewMCPManager(reg, nil, nil)
			mgr.SetHTTPTransport(rt)
			defer mgr.CloseAll()

			entry := config.DiscoveredMCPServer{
				ID:     "slow",
				Source: "global",
				Config: config.MCPServerConfig{Transport: "http", URL: "https://slow.local/rpc"},
			}
			done := make(chan []string, 1)
			go func() {
				done <- mgr.Reconcile(context.Background(), []config.DiscoveredMCPServer{entry}, nil)
			}()

			<-rt.entered
			mgr.DisconnectOne("slow")
			close(rt.release)
			<-done

			snaps := mgr.Snapshot()
			if len(snaps) != 1 || snaps[0].State != MCPStateDisconnected {
				t.Fatalf("expected state to remain disconnected after stale handshake returned, got %+v", snaps)
			}
			if len(snaps[0].Tools) != 0 {
				t.Fatalf("expected no tools published after disconnect, got %+v", snaps[0].Tools)
			}
			if _, ok := reg.Get(MCPToolName("slow", "query_docs")); ok {
				t.Fatal("stale handshake registered tool after DisconnectOne")
			}
			if _, ok := reg.Get("mcp_read_resource"); ok {
				t.Fatal("stale handshake registered mcp_read_resource after DisconnectOne")
			}
		})
	}
}

func TestMCPManagerRevisionOrderingAndClosedRejectsLateReconcile(t *testing.T) {
	reg := DefaultRegistry()
	mgr := NewMCPManager(reg, nil, nil)
	mgr.SetHTTPTransport(handlerRoundTripper{handler: newFullMockMCPHandler(t, "", nil)})

	srvEnabled := []config.DiscoveredMCPServer{{
		ID:     "docs",
		Source: "global",
		Config: config.MCPServerConfig{Transport: "http", URL: "https://mock.local/rpc"},
	}}
	srvDisabled := []config.DiscoveredMCPServer{{
		ID:     "docs",
		Source: "global",
		Config: config.MCPServerConfig{Transport: "http", URL: "https://mock.local/rpc", Disabled: true},
	}}

	// Apply newer revision 2 (disabled) first, then stale revision 1 (enabled).
	if _, applied := mgr.ReconcileWithRevision(context.Background(), 2, srvDisabled, nil); !applied {
		t.Fatal("expected rev 2 applied")
	}
	if _, applied := mgr.ReconcileWithRevision(context.Background(), 1, srvEnabled, nil); applied {
		t.Fatal("expected stale rev 1 rejected")
	}
	snaps := mgr.Snapshot()
	if len(snaps) != 1 || snaps[0].State != MCPStateDisabled {
		t.Fatalf("stale rev 1 overwrote rev 2: %+v", snaps)
	}

	// Cancelled context must not apply even with a higher revision.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, applied := mgr.ReconcileWithRevision(canceledCtx, 3, srvEnabled, nil); applied {
		t.Fatal("expected cancelled context reconcile rejected")
	}
	snaps = mgr.Snapshot()
	if len(snaps) != 1 || snaps[0].State != MCPStateDisabled {
		t.Fatalf("cancelled reconcile mutated state: %+v", snaps)
	}

	// After CloseAll, even a disabled entry with a higher revision must not repopulate manager.
	mgr.CloseAll()
	if _, applied := mgr.ReconcileWithRevision(context.Background(), 4, srvDisabled, nil); applied {
		t.Fatal("expected post-CloseAll reconcile rejected")
	}
	if snaps := mgr.Snapshot(); len(snaps) != 0 {
		t.Fatalf("expected empty snapshot after CloseAll, got %+v", snaps)
	}
}
