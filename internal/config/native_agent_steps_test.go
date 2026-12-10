package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNativeAgentMaxStepsUnlimitedByDefaultAndLargeCapsAccepted(t *testing.T) {
	cases := []struct {
		json string
		want int
	}{
		{`{"nativeAgent":{}}`, 0},
		{`{"nativeAgent":{"maxStepsPerTurn":0}}`, 0},
		{`{"nativeAgent":{"maxStepsPerTurn":40}}`, 40},
		{`{"nativeAgent":{"maxStepsPerTurn":250}}`, 250},
	}
	for _, tc := range cases {
		p := filepath.Join(t.TempDir(), "config.json")
		if err := os.WriteFile(p, []byte(tc.json), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(p)
		if err != nil {
			t.Fatalf("Load(%s): %v", tc.json, err)
		}
		if got := cfg.NativeAgent.EffectiveMaxSteps(); got != tc.want {
			t.Fatalf("%s: EffectiveMaxSteps = %d, want %d", tc.json, got, tc.want)
		}
	}
}
