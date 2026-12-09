// Package eval provides a deterministic trajectory-replay and benchmark harness
// to measure SunBook Native Agent reliability, edit accuracy, KV cache hit rate,
// compaction recovery, and guardrail behavior as measurable engineering artifacts.
package eval

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"sunbook/internal/agent"
	"sunbook/internal/agent/harness"
	"sunbook/internal/agent/llm"
	"sunbook/internal/config"
)

// Scenario defines one self-contained coding benchmark task.
type Scenario struct {
	Name             string
	InitialFiles     map[string]string
	Mode             string
	Prompt           string
	ConfigOverride   func(*config.NativeAgentConfig)
	Provider         llm.Provider
	SubagentProvider llm.Provider
	SubagentModel    string
	Model            string
	HostWrapper      func(base *agent.LocalHostEnv) agent.HostEnv
	Verify           func(root string, sess *harness.Session, events []harness.Event) error
}

// ScenarioResult records quantitative telemetry for one evaluated scenario.
type ScenarioResult struct {
	Name             string  `json:"name"`
	Passed           bool    `json:"passed"`
	Error            string  `json:"error,omitempty"`
	StopReason       string  `json:"stopReason"`
	ToolCalls        int     `json:"toolCalls"`
	ToolErrors       int     `json:"toolErrors"`
	EditCalls        int     `json:"editCalls"`
	EditSuccesses    int     `json:"editSuccesses"`
	Compactions      int     `json:"compactions"`
	Checkpoints      int     `json:"checkpoints"`
	Subagents        int     `json:"subagents"`
	InputTokens      int     `json:"inputTokens"`
	CacheReadTokens  int     `json:"cacheReadTokens"`
	OutputTokens     int     `json:"outputTokens"`
	CacheHitRatio    float64 `json:"cacheHitRatio"`
	EstimatedCostUSD float64 `json:"estimatedCostUSD"`
	DurationMs       int64   `json:"durationMs"`
}

// SuiteReport aggregates metrics across all scenarios in an evaluation run.
type SuiteReport struct {
	Total             int              `json:"total"`
	Passed            int              `json:"passed"`
	PassRate          float64          `json:"passRate"`
	EditFirstPassRate float64          `json:"editFirstPassRate"`
	MeanCacheHitRatio float64          `json:"meanCacheHitRatio"`
	TotalEstimatedUSD float64          `json:"totalEstimatedUSD"`
	Results           []ScenarioResult `json:"results"`
}

func (r SuiteReport) JSON() string {
	b, _ := json.MarshalIndent(r, "", "  ")
	return string(b)
}

// RunSuite executes all scenarios in isolated temporary workspaces and returns
// a structured SuiteReport.
func RunSuite(ctx context.Context, scenarios []Scenario) SuiteReport {
	report := SuiteReport{
		Total:   len(scenarios),
		Results: make([]ScenarioResult, 0, len(scenarios)),
	}
	var totalEdits, editSuccesses int
	var sumCacheRatio float64
	var cacheCount int

	for _, sc := range scenarios {
		res := runScenario(ctx, sc)
		report.Results = append(report.Results, res)
		if res.Passed {
			report.Passed++
		}
		totalEdits += res.EditCalls
		editSuccesses += res.EditSuccesses
		if res.InputTokens+res.CacheReadTokens > 0 {
			sumCacheRatio += res.CacheHitRatio
			cacheCount++
		}
		report.TotalEstimatedUSD += res.EstimatedCostUSD
	}
	if report.Total > 0 {
		report.PassRate = float64(report.Passed) / float64(report.Total)
	}
	if totalEdits > 0 {
		report.EditFirstPassRate = float64(editSuccesses) / float64(totalEdits)
	}
	if cacheCount > 0 {
		report.MeanCacheHitRatio = sumCacheRatio / float64(cacheCount)
	}
	return report
}

func runScenario(ctx context.Context, sc Scenario) ScenarioResult {
	start := time.Now()
	res := ScenarioResult{Name: sc.Name}
	root, err := os.MkdirTemp("", "sunbook-agent-eval-*")
	if err != nil {
		res.Error = err.Error()
		return res
	}
	defer os.RemoveAll(root)

	stateDir, err := os.MkdirTemp("", "sunbook-agent-eval-state-*")
	if err != nil {
		res.Error = err.Error()
		return res
	}
	defer os.RemoveAll(stateDir)

	for rel, content := range sc.InitialFiles {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			res.Error = err.Error()
			return res
		}
		if err := os.WriteFile(full, []byte(content), 0644); err != nil {
			res.Error = err.Error()
			return res
		}
	}

	cfg := config.DefaultNativeAgentConfig()
	if sc.Mode != "" {
		cfg.DefaultMode = sc.Mode
	}
	if sc.ConfigOverride != nil {
		sc.ConfigOverride(&cfg)
	}
	model := sc.Model
	if model == "" {
		model = "claude-sonnet-4-5"
	}

	baseHost := agent.NewLocalHostEnv(root, false, true)
	var host agent.HostEnv = baseHost
	if sc.HostWrapper != nil {
		host = sc.HostWrapper(baseHost)
	}

	// Harness serializes OnEvent; the mutex keeps this collector safe even if
	// that contract is relaxed (read-only tool batches run in parallel).
	var (
		evMu   sync.Mutex
		events []harness.Event
	)
	sess, err := harness.NewSession(harness.Options{
		WorkspaceKey:     root,
		SessionDir:       filepath.Join(stateDir, "sessions"),
		CheckpointDir:    filepath.Join(stateDir, "checkpoints"),
		ScratchDir:       filepath.Join(stateDir, "scratch"),
		Config:           cfg,
		ProviderID:       sc.Provider.ID(),
		Provider:         sc.Provider,
		Model:            model,
		SubagentProvider: sc.SubagentProvider,
		SubagentModel:    sc.SubagentModel,
		Host:             host,
		OnEvent: func(ev harness.Event) {
			evMu.Lock()
			defer evMu.Unlock()
			events = append(events, ev)
			switch ev.Kind {
			case harness.EventToolDone:
				res.ToolCalls++
				if ev.IsError {
					res.ToolErrors++
				}
				if ev.ToolName == "edit_file" || ev.ToolName == "write_file" {
					res.EditCalls++
					if !ev.IsError {
						res.EditSuccesses++
					}
				}
			case harness.EventCompacted:
				res.Compactions++
			case harness.EventCheckpointCreated:
				res.Checkpoints++
			case harness.EventSubagentDone:
				res.Subagents++
			}
		},
	})
	if err != nil {
		res.Error = err.Error()
		return res
	}
	defer sess.Close()

	stopReason, err := sess.Prompt(ctx, sc.Prompt, nil, nil)
	res.StopReason = stopReason
	res.DurationMs = time.Since(start).Milliseconds()

	tot, _, _ := sess.Telemetry()
	res.InputTokens = tot.InputTokens
	res.CacheReadTokens = tot.CacheReadTokens
	res.OutputTokens = tot.OutputTokens
	res.CacheHitRatio = tot.CacheHitRatio()
	res.EstimatedCostUSD = tot.EstimatedCostUSD()

	if err != nil {
		res.Error = fmt.Sprintf("prompt failed: %v", err)
		return res
	}
	if sc.Verify != nil {
		evMu.Lock()
		evSnapshot := append([]harness.Event(nil), events...)
		evMu.Unlock()
		if verr := sc.Verify(root, sess, evSnapshot); verr != nil {
			res.Error = verr.Error()
			return res
		}
	}
	res.Passed = true
	return res
}
