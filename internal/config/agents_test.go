package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAgentConfigDefaultsAndMerge(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.json")
	raw := `{
		"defaultAgent": "claude",
		"agents": {
			"claude": {"args": ["--debug"], "initTimeoutSec": 45},
			"custom": {"name": "My ACP", "command": "/usr/local/bin/my-acp", "enableTerminal": false}
		},
		"agentReview": {
			"autoSaveOnReject": false,
			"defaultViewMode": "split"
		}
	}`
	if err := os.WriteFile(cfgPath, []byte(raw), 0644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if cfg.DefaultAgent != "claude" {
		t.Fatalf("expected defaultAgent claude, got %q", cfg.DefaultAgent)
	}
	cl, ok := cfg.Agents["claude"]
	if !ok {
		t.Fatalf("expected claude preset merged")
	}
	if cl.Command != "claude-agent-acp" {
		t.Fatalf("expected claude default command preserved, got %q", cl.Command)
	}
	if len(cl.Args) != 1 || cl.Args[0] != "--debug" {
		t.Fatalf("expected overridden args, got %#v", cl.Args)
	}
	if cl.EffectiveInitTimeoutSec() != 45 {
		t.Fatalf("expected timeout 45, got %d", cl.EffectiveInitTimeoutSec())
	}
	if !cl.FSEnabled() || !cl.TerminalEnabled() || !cl.RequiresTerminalPermission() {
		t.Fatalf("expected default capabilities true")
	}
	// Other built-in presets should still be present.
	if _, ok := cfg.Agents["gemini"]; !ok {
		t.Fatalf("expected gemini preset preserved")
	}
	cust, ok := cfg.Agents["custom"]
	if !ok {
		t.Fatalf("expected custom agent present")
	}
	if cust.TerminalEnabled() {
		t.Fatalf("expected custom agent enableTerminal=false")
	}
	if cfg.AgentReview.EffectiveAutoSaveOnReject() {
		t.Fatalf("expected autoSaveOnReject=false")
	}
	if cfg.AgentReview.EffectiveViewMode() != "split" {
		t.Fatalf("expected defaultViewMode=split, got %q", cfg.AgentReview.EffectiveViewMode())
	}
}

func TestAgentConfigValidationErrors(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{"emptyCommand", `{"agents":{"broken":{"name":"Broken"}}}`},
		{"badTimeout", `{"agents":{"claude":{"initTimeoutSec":999}}}`},
		{"badEnv", `{"agents":{"claude":{"env":{"BAD=KEY":"1"}}}}`},
		{"badPermTimeout", `{"agents":{"claude":{"permissionTimeoutSec":99999}}}`},
		{"badSensitivePolicy", `{"agents":{"claude":{"sensitiveFilePolicy":"bogus"}}}`},
		{"badReviewMode", `{"agentReview":{"defaultViewMode":"invalid"}}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "config.json")
			if err := os.WriteFile(p, []byte(tc.raw), 0644); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(p); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}
}

func TestSaveDefaultAgentAndReview(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.json")
	if err := SaveDefaultAgent(p, "gemini"); err != nil {
		t.Fatal(err)
	}
	if err := SaveAgentReview(p, AgentReviewConfig{
		AutoSaveOnReject: BoolPtr(false),
		DefaultViewMode:  "split",
	}); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(p)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DefaultAgent != "gemini" || cfg.AgentReview.EffectiveAutoSaveOnReject() || cfg.AgentReview.EffectiveViewMode() != "split" {
		t.Fatalf("unexpected loaded config: %+v", cfg)
	}
}

func TestDoctorReportsACPAgents(t *testing.T) {
	cfg := Default()
	cfg.Agents["custom-disabled"] = AgentConfig{
		Name:     "Disabled Agent",
		Command:  "nonexistent-acp-bin",
		Disabled: true,
	}
	report := Doctor(cfg)
	if !strings.Contains(report, "ACP Agents") {
		t.Fatalf("expected Doctor report to include ACP Agents section, got:\n%s", report)
	}
	if !strings.Contains(report, "claude") || !strings.Contains(report, "custom-disabled") || !strings.Contains(report, "disabled") {
		t.Fatalf("expected Doctor report to include preset and disabled agent status, got:\n%s", report)
	}
}
