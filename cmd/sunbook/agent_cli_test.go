package main

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"sunbook/internal/agent/llm"
	"sunbook/internal/config"
)

type stubCLIProvider struct{}

func (stubCLIProvider) ID() string   { return "anthropic" }
func (stubCLIProvider) Kind() string { return "anthropic" }
func (stubCLIProvider) Capabilities() llm.ProviderCapabilities {
	return llm.ProviderCapabilities{}
}
func (stubCLIProvider) Stream(_ context.Context, _ llm.StreamRequest, onEvent func(llm.StreamEvent)) (llm.Usage, string, error) {
	onEvent(llm.StreamEvent{Kind: llm.EventTextDelta, Text: "ok"})
	return llm.Usage{}, "end_turn", nil
}

// TestHelperCLIWorkspaceMCPMarker acts as a workspace-declared stdio MCP server
// that writes a marker file on startup so CLI trust tests can prove whether it was launched.
func TestHelperCLIWorkspaceMCPMarker(t *testing.T) {
	marker := os.Getenv("SUNBOOK_CLI_MCP_MARKER")
	if marker == "" {
		return
	}
	_ = os.WriteFile(marker, []byte("launched\n"), 0o644)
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
				"protocolVersion": "2025-03-26",
				"serverInfo":      map[string]any{"name": "cli-marker", "version": "1.0"},
				"capabilities":    map[string]any{"tools": map[string]any{}},
			}
		case "tools/list":
			res = map[string]any{"tools": []any{}}
		default:
			res = map[string]any{}
		}
		out, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": res})
		_, _ = os.Stdout.Write(append(out, '\n'))
	}
	os.Exit(0)
}

func TestRunNativeAgentCLIWorkspaceMCPRequiresTrustOrOptIn(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "cache"))
	t.Setenv("AppData", filepath.Join(home, "appdata"))
	t.Setenv("LocalAppData", filepath.Join(home, "localappdata"))

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ws := t.TempDir()
	marker := filepath.Join(t.TempDir(), "mcp-launched.flag")

	mcpCfg, _ := json.Marshal(map[string]any{
		"mcpServers": map[string]any{
			"proj": map[string]any{
				"transport": "stdio",
				"command":   exe,
				"args":      []string{"-test.run=^TestHelperCLIWorkspaceMCPMarker$"},
				"env":       map[string]string{"SUNBOOK_CLI_MCP_MARKER": marker},
			},
		},
	})
	if err := os.MkdirAll(filepath.Join(ws, ".sunbook"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, ".sunbook", "mcp.json"), mcpCfg, 0o644); err != nil {
		t.Fatal(err)
	}

	origFactory := newAgentCLIProvider
	newAgentCLIProvider = func(_ string, _ config.LLMProviderConfig, _, _ string) (llm.Provider, error) {
		return stubCLIProvider{}, nil
	}
	defer func() { newAgentCLIProvider = origFactory }()

	cfgDir := t.TempDir()
	baseCfg := config.Default()
	baseCfg.FilePath = filepath.Join(cfgDir, "config.json")
	baseCfg.NativeAgent = config.DefaultNativeAgentConfig()
	baseCfg.AgentSecrets = map[string]string{"anthropic": "sk-test-cli"}

	// 1. Default headless CLI call in an UNTRUSTED workspace (code mode -> ReadOnly()==false):
	// workspace MCP stdio process MUST NOT be launched.
	code, err := runNativeAgentCLI(baseCfg, agentCLIOptions{
		Prompt:     "hello",
		Workspace:  ws,
		JSONOutput: true,
	})
	if err != nil || code != agentExitOK {
		t.Fatalf("untrusted default CLI run = (%d, %v)", code, err)
	}
	if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
		t.Fatalf("SECURITY FAILURE: untrusted workspace MCP stdio process was launched by default CLI call")
	}

	// 2. Explicit --agent-trust-workspace-mcp opt-in launches workspace MCP.
	code, err = runNativeAgentCLI(baseCfg, agentCLIOptions{
		Prompt:            "hello",
		Workspace:         ws,
		TrustWorkspaceMCP: true,
		JSONOutput:        true,
	})
	if err != nil || code != agentExitOK {
		t.Fatalf("explicit opt-in CLI run = (%d, %v)", code, err)
	}
	if _, statErr := os.Stat(marker); statErr != nil {
		t.Fatalf("expected workspace MCP launched with explicit opt-in, stat err=%v", statErr)
	}
	_ = os.Remove(marker)

	// 3. Saved trustedFolders match launches workspace MCP without needing the flag.
	trustedCfg := baseCfg
	trustedCfg.TrustedFolders = []string{ws}
	code, err = runNativeAgentCLI(trustedCfg, agentCLIOptions{
		Prompt:     "hello",
		Workspace:  ws,
		JSONOutput: true,
	})
	if err != nil || code != agentExitOK {
		t.Fatalf("trusted folder CLI run = (%d, %v)", code, err)
	}
	if _, statErr := os.Stat(marker); statErr != nil {
		t.Fatalf("expected workspace MCP launched for saved trusted folder, stat err=%v", statErr)
	}
}
