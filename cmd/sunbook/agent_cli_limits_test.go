package main

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"sunbook/internal/agent/llm"
	"sunbook/internal/config"
)

func TestApplyAgentCLILimits(t *testing.T) {
	na := config.DefaultNativeAgentConfig()
	na.MaxStepsPerTurn = 30
	na.MaxCostUSDPerTurn = 2
	// Negative values inherit config.
	if err := applyAgentCLILimits(&na, agentCLIOptions{MaxSteps: -1, MaxCostUSD: -1}); err != nil {
		t.Fatal(err)
	}
	if na.MaxStepsPerTurn != 30 || na.MaxCostUSDPerTurn != 2 {
		t.Fatalf("inherit failed: %+v", na)
	}
	// Zero means unlimited; positive overrides.
	if err := applyAgentCLILimits(&na, agentCLIOptions{MaxSteps: 0, MaxCostUSD: 5}); err != nil {
		t.Fatal(err)
	}
	if na.EffectiveMaxSteps() != 0 || na.MaxCostUSDPerTurn != 5 {
		t.Fatalf("override failed: steps=%d cost=%v", na.EffectiveMaxSteps(), na.MaxCostUSDPerTurn)
	}
	for _, bad := range []agentCLIOptions{
		{MaxSteps: config.MaxStepsPerTurnLimit + 1, MaxCostUSD: -1},
		{MaxSteps: -1, MaxCostUSD: 1001},
		{MaxSteps: -1, MaxCostUSD: -1, Timeout: -time.Second},
	} {
		if err := applyAgentCLILimits(&na, bad); err == nil {
			t.Fatalf("expected validation error for %+v", bad)
		}
	}
}

type blockingCLIProvider struct{ stubCLIProvider }

func (blockingCLIProvider) Stream(ctx context.Context, _ llm.StreamRequest, _ func(llm.StreamEvent)) (llm.Usage, string, error) {
	<-ctx.Done()
	return llm.Usage{}, "", ctx.Err()
}

func TestRunNativeAgentCLITimeoutExitsIncomplete(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "cache"))

	origFactory := newAgentCLIProvider
	newAgentCLIProvider = func(_ string, _ config.LLMProviderConfig, _, _ string) (llm.Provider, error) {
		return blockingCLIProvider{}, nil
	}
	defer func() { newAgentCLIProvider = origFactory }()

	cfg := config.Default()
	cfg.FilePath = filepath.Join(t.TempDir(), "config.json")
	cfg.NativeAgent = config.DefaultNativeAgentConfig()
	cfg.AgentSecrets = map[string]string{"anthropic": "sk-test-cli"}

	start := time.Now()
	code, err := runNativeAgentCLI(cfg, agentCLIOptions{
		Prompt:     "hang",
		Workspace:  t.TempDir(),
		JSONOutput: true,
		MaxSteps:   -1,
		MaxCostUSD: -1,
		Timeout:    200 * time.Millisecond,
	})
	if err != nil || code != agentExitIncomplete {
		t.Fatalf("timeout run = (%d, %v), want (%d, nil)", code, err, agentExitIncomplete)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatalf("timeout not enforced")
	}
}
