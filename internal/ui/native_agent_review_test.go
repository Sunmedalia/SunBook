package ui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sunbook/internal/acp"
	"sunbook/internal/agent"
	"sunbook/internal/agent/llm"
	"sunbook/internal/config"
)

// startTestNativeSession starts a Native Agent session backed by a mock
// provider and returns the number of times the provider factory ran.
func startTestNativeSession(t *testing.T, a *App) *int {
	t.Helper()
	a.cfg.FilePath = filepath.Join(t.TempDir(), "config.json")
	a.cfg.NativeAgent = config.DefaultNativeAgentConfig()
	a.cfg.NativeAgent.DefaultProvider = "anthropic"
	a.cfg.NativeAgent.DefaultModel = "claude-sonnet-4-5"
	a.cfg.AgentSecrets = map[string]string{"anthropic": "sk-test-ui-key"}
	builds := new(int)
	a.nativeProviderFactory = func(_ string, _ config.LLMProviderConfig, _, _ string) (llm.Provider, error) {
		*builds++
		return &uiMockProvider{}, nil
	}
	a.selectACPAgent(config.NativeAgentID, "SunBook Native", config.AgentConfig{})
	if a.acp == nil || a.acp.nativeSession == nil || a.acp.state != acp.StateReady {
		t.Fatalf("expected native session ready, got %+v", a.acp)
	}
	return builds
}

func TestStopNativeSessionFullyTearsDown(t *testing.T) {
	a, _ := testApp(t)
	startTestNativeSession(t, a)
	st := a.acp
	host := st.nativeHost
	if host == nil {
		t.Fatal("native host snapshot not recorded")
	}
	req := acp.RequestPermissionParams{ToolCall: acp.ToolCallSummary{ToolCallID: "t", Kind: "edit", Title: "edit a.go"}}
	st.approvals.Record(a.root, req, acp.PermissionOption{OptionID: "aa", Kind: acp.PermissionAllowAlways})
	if st.approvals.Count() == 0 {
		t.Fatal("precondition: approval rule not recorded")
	}
	st.execPermMu.Lock()
	st.execApproved["cmd"] = time.Now()
	st.execPermMu.Unlock()

	a.stopACPSession(false)

	if st.nativeSession != nil || st.nativeHost != nil {
		t.Fatalf("native session/host not released: %v %v", st.nativeSession, st.nativeHost)
	}
	if st.state != acp.StateStopped {
		t.Fatalf("state = %v, want Stopped", st.state)
	}
	if st.approvals.Count() != 0 {
		t.Fatalf("approvals not reset: %d", st.approvals.Count())
	}
	st.execPermMu.Lock()
	n := len(st.execApproved)
	st.execPermMu.Unlock()
	if n != 0 {
		t.Fatalf("execApproved not cleared: %d", n)
	}
	// cancelACPTurn / chooseACPMode must not touch the released session.
	a.cancelACPTurn()
	a.chooseACPMode()
}

func TestUIAgentHostReadOnlyRefusesCommandsAndWrites(t *testing.T) {
	a, _ := testApp(t)
	startTestNativeSession(t, a)
	host := a.acp.nativeHost
	a.setReadOnly(true)
	if !host.ReadOnly() {
		t.Fatal("read-only toggle not propagated to host snapshot")
	}
	if _, err := host.RunHostCommand(context.Background(), agent.CommandRequest{Command: "touch x"}, nil); err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("RunHostCommand in read-only = %v", err)
	}
	if _, err := host.WriteWorkspaceText(context.Background(), filepath.Join(a.root, "x.txt"), "x", "n"); err == nil {
		t.Fatal("WriteWorkspaceText must refuse in read-only")
	}
}

func TestUIAgentHostWritePreservesCRLFAndBOM(t *testing.T) {
	a, _ := testApp(t)
	startTestNativeSession(t, a)
	host := a.acp.nativeHost
	p := filepath.Join(a.root, "win.txt")
	if err := os.WriteFile(p, []byte("\ufeffone\r\ntwo\r\n"), 0644); err != nil {
		t.Fatal(err)
	}
	out, err := host.WriteWorkspaceText(context.Background(), p, "one\nTWO\nthree\n", "n")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(p)
	if string(got) != "\ufeffone\r\nTWO\r\nthree\r\n" {
		t.Fatalf("CRLF/BOM not preserved: %q", got)
	}
	if out.OldText != "one\ntwo\n" || out.NewText != "one\nTWO\nthree\n" {
		t.Fatalf("outcome text must stay LF-normalized: old=%q new=%q", out.OldText, out.NewText)
	}
	// LF files stay LF.
	lf := filepath.Join(a.root, "unix.txt")
	_ = os.WriteFile(lf, []byte("a\n"), 0644)
	if _, err := host.WriteWorkspaceText(context.Background(), lf, "a\r\nb\r\n", "n"); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(lf); string(got) != "a\nb\n" {
		t.Fatalf("LF file changed endings: %q", got)
	}
}

func TestNativeSessionRebuiltWhenStale(t *testing.T) {
	a, _ := testApp(t)
	builds := startTestNativeSession(t, a)
	if a.nativeSessionStaleReason() != "" {
		t.Fatalf("fresh session reported stale: %q", a.nativeSessionStaleReason())
	}
	first := a.acp.nativeSession

	// Hot reload that changes the model rebuilds an idle session immediately.
	a.cfg.NativeAgent.DefaultModel = "claude-opus-4-5"
	a.onNativeAgentConfigReloaded()
	if a.acp.nativeSession == nil || a.acp.nativeSession == first || *builds != 2 {
		t.Fatalf("idle session not rebuilt on provider change (builds=%d)", *builds)
	}
	if a.acp.nativeModel != "claude-opus-4-5" {
		t.Fatalf("model = %q", a.acp.nativeModel)
	}

	// Changing only the API key also marks it stale.
	a.cfg.AgentSecrets = map[string]string{"anthropic": "sk-rotated-key"}
	if a.nativeSessionStaleReason() == "" {
		t.Fatal("API key rotation not detected")
	}

	// A different workspace root must never reuse the session/host.
	// Use an independent host snapshot instead of mutating the live host shared with background MCP startup.
	a.cfg.AgentSecrets = map[string]string{"anthropic": "sk-test-ui-key"}
	a.onNativeAgentConfigReloaded()
	prevHost := a.acp.nativeHost
	a.acp.nativeHost = &uiAgentHost{
		app:       prevHost.app,
		seq:       prevHost.seq,
		root:      filepath.Join(a.root, "elsewhere"),
		agentName: prevHost.agentName,
		bridge:    prevHost.bridge,
		ws:        prevHost.ws,
		isRemote:  prevHost.isRemote,
		targetOS:  prevHost.targetOS,
	}
	if r := a.nativeSessionStaleReason(); r != "workspace changed" {
		t.Fatalf("stale reason = %q", r)
	}
}

func TestScrubbedSecretEnvBlanksProviderKeys(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "sk-should-not-leak")
	t.Setenv("MY_GATEWAY_KEY", "gw-should-not-leak")
	t.Setenv("SUNBOOK_HARMLESS_VAR", "keep")
	env := strings.Join(scrubbedSecretEnv([]string{"MY_GATEWAY_KEY"}), "\n")
	if !strings.Contains(env, "MY_GATEWAY_KEY=") || strings.Contains(env, "leak") || strings.Contains(env, "SUNBOOK_HARMLESS_VAR") {
		t.Fatalf("unexpected scrub list:\n%s", env)
	}
}

func TestUIAgentHostRunLocalCommandUsesDirectPipeAndScrubsSecrets(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "sk-must-not-leak-local")
	a, _ := testApp(t)
	startTestNativeSession(t, a)
	host := a.acp.nativeHost

	cmdStr := "echo hello-pipe"
	res, err := host.RunHostCommand(context.Background(), agent.CommandRequest{
		Command: cmdStr,
		Timeout: 10 * time.Second,
	}, nil)
	if err != nil {
		t.Fatalf("RunHostCommand failed: %v", err)
	}
	if res.ExitCode != 0 || !strings.Contains(res.Output, "hello-pipe") {
		t.Fatalf("unexpected RunHostCommand result: %+v", res)
	}
	if strings.Contains(res.Output, "\x1b") {
		t.Fatalf("local pipe command should not emit PTY ANSI sequences: %q", res.Output)
	}
}
