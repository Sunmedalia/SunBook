package config

import (
	"fmt"
	"math"
	"path/filepath"
	"strings"
)

const (
	WorkspaceModeIDE  = "ide"
	WorkspaceModeADE  = "ade"
	WorkspaceModeLast = "last"

	ADEStageOverview = "overview"
	ADEStageReview   = "review"
	ADEStageCode     = "code"
	ADEStageTerminal = "terminal"

	ADEAutoSwitchReviewBadge = "badge"
	ADEAutoSwitchReviewAuto  = "auto"
	ADEAutoSwitchReviewOff   = "off"

	ADEMuxLayoutFocused = "focused"
	ADEMuxLayoutSplitH  = "split-h"
	ADEMuxLayoutSplitV  = "split-v"
	ADEMuxLayoutGrid    = "grid"

	DefaultADEAgentRatio      = 0.52
	MinADEAgentRatio          = 0.25
	MaxADEAgentRatio          = 0.78
	DefaultADEMaxActiveLanes  = 6
	MinADEMaxActiveLanes      = 1
	MaxADEMaxActiveLanes      = 12
	DefaultADEWorktreeBaseDir = ".worktrees"
)

// ADEConfig configures SunBook's Agent Development Environment (ADE) mode and
// multi-lane multiplexing defaults.
type ADEConfig struct {
	DefaultStage        string  `json:"defaultStage,omitempty"`        // "overview" (default) | "review" | "code" | "terminal"
	AutoSwitchReview    string  `json:"autoSwitchReview,omitempty"`    // "badge" (default) | "auto" | "off"
	AgentRatio          float64 `json:"agentRatio,omitempty"`          // default 0.52, clamped [0.25, 0.78]
	DefaultMuxLayout    string  `json:"defaultMuxLayout,omitempty"`    // "focused" (default) | "split-h" | "split-v" | "grid"
	MaxActiveLanes      int     `json:"maxActiveLanes,omitempty"`      // default 6, valid [1, 12]
	ShowSessionsSidebar *bool   `json:"showSessionsSidebar,omitempty"` // default true
	WorktreeBaseDir     string  `json:"worktreeBaseDir,omitempty"`     // default ".worktrees"
}

// DefaultADEConfig returns the default ADE workspace configuration.
func DefaultADEConfig() ADEConfig {
	return ADEConfig{
		DefaultStage:        ADEStageOverview,
		AutoSwitchReview:    ADEAutoSwitchReviewBadge,
		AgentRatio:          DefaultADEAgentRatio,
		DefaultMuxLayout:    ADEMuxLayoutFocused,
		MaxActiveLanes:      DefaultADEMaxActiveLanes,
		ShowSessionsSidebar: BoolPtr(true),
		WorktreeBaseDir:     DefaultADEWorktreeBaseDir,
	}
}

// ValidWorkspaceMode reports whether mode is a supported top-level workspace mode
// ("ide", "ade", or "last").
func ValidWorkspaceMode(mode string) bool {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case WorkspaceModeIDE, WorkspaceModeADE, WorkspaceModeLast:
		return true
	default:
		return false
	}
}

// EffectiveWorkspaceMode returns the normalized workspaceMode, defaulting to "ide".
func (c Config) EffectiveWorkspaceMode() string {
	m := strings.ToLower(strings.TrimSpace(c.WorkspaceMode))
	if ValidWorkspaceMode(m) {
		return m
	}
	return WorkspaceModeIDE
}

// ValidADEStage reports whether stage is a supported ADE stage name
// ("overview", "review", "code", or "terminal").
func ValidADEStage(stage string) bool {
	switch strings.ToLower(strings.TrimSpace(stage)) {
	case ADEStageOverview, ADEStageReview, ADEStageCode, ADEStageTerminal:
		return true
	default:
		return false
	}
}

// EffectiveDefaultStage returns the normalized ADE default stage, defaulting to "overview".
func (a ADEConfig) EffectiveDefaultStage() string {
	s := strings.ToLower(strings.TrimSpace(a.DefaultStage))
	if ValidADEStage(s) {
		return s
	}
	return ADEStageOverview
}

// ValidADEAutoSwitchReview reports whether mode is a supported ADE review
// auto-switch behavior ("badge", "auto", or "off").
func ValidADEAutoSwitchReview(mode string) bool {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case ADEAutoSwitchReviewBadge, ADEAutoSwitchReviewAuto, ADEAutoSwitchReviewOff:
		return true
	default:
		return false
	}
}

// EffectiveAutoSwitchReview returns the normalized ADE review auto-switch policy,
// defaulting to "badge".
func (a ADEConfig) EffectiveAutoSwitchReview() string {
	m := strings.ToLower(strings.TrimSpace(a.AutoSwitchReview))
	if ValidADEAutoSwitchReview(m) {
		return m
	}
	return ADEAutoSwitchReviewBadge
}

// EffectiveAgentRatio returns the ADE agent pane split ratio, defaulting to 0.52
// and clamped to [0.25, 0.78].
func (a ADEConfig) EffectiveAgentRatio() float64 {
	if a.AgentRatio <= 0 || math.IsNaN(a.AgentRatio) || math.IsInf(a.AgentRatio, 0) {
		return DefaultADEAgentRatio
	}
	if a.AgentRatio < MinADEAgentRatio {
		return MinADEAgentRatio
	}
	if a.AgentRatio > MaxADEAgentRatio {
		return MaxADEAgentRatio
	}
	return a.AgentRatio
}

// ValidADEMuxLayout reports whether layout is a supported ADE multiplexer layout
// ("focused", "split-h", "split-v", or "grid").
func ValidADEMuxLayout(layout string) bool {
	switch strings.ToLower(strings.TrimSpace(layout)) {
	case ADEMuxLayoutFocused, ADEMuxLayoutSplitH, ADEMuxLayoutSplitV, ADEMuxLayoutGrid:
		return true
	default:
		return false
	}
}

// EffectiveDefaultMuxLayout returns the normalized ADE multiplexer layout,
// defaulting to "focused".
func (a ADEConfig) EffectiveDefaultMuxLayout() string {
	l := strings.ToLower(strings.TrimSpace(a.DefaultMuxLayout))
	if ValidADEMuxLayout(l) {
		return l
	}
	return ADEMuxLayoutFocused
}

// EffectiveMaxActiveLanes returns the maximum number of concurrent ADE lanes,
// defaulting to 6 and clamped to [1, 12].
func (a ADEConfig) EffectiveMaxActiveLanes() int {
	if a.MaxActiveLanes <= 0 {
		return DefaultADEMaxActiveLanes
	}
	if a.MaxActiveLanes > MaxADEMaxActiveLanes {
		return MaxADEMaxActiveLanes
	}
	return a.MaxActiveLanes
}

// EffectiveShowSessionsSidebar reports whether the ADE sessions sidebar is shown
// by default (true when omitted).
func (a ADEConfig) EffectiveShowSessionsSidebar() bool {
	return a.ShowSessionsSidebar == nil || *a.ShowSessionsSidebar
}

// ValidADEWorktreeBaseDir reports whether dir is a non-empty worktree base path
// that does not contain path traversal ("..") or control characters (NUL/CR/LF),
// and does not resolve to "." or a filesystem root.
func ValidADEWorktreeBaseDir(dir string) bool {
	s := strings.TrimSpace(dir)
	if s == "" || strings.ContainsAny(s, "\x00\r\n") || strings.Contains(s, "..") {
		return false
	}
	if strings.Trim(s, `/\`) == "" {
		return false
	}
	clean := filepath.Clean(s)
	if clean == "." || clean == filepath.Dir(clean) {
		return false
	}
	return true
}

// EffectiveWorktreeBaseDir returns the cleaned worktree base directory,
// defaulting to ".worktrees" if empty or unsafe (contains "..").
func (a ADEConfig) EffectiveWorktreeBaseDir() string {
	if !ValidADEWorktreeBaseDir(a.WorktreeBaseDir) {
		return DefaultADEWorktreeBaseDir
	}
	return filepath.Clean(strings.TrimSpace(a.WorktreeBaseDir))
}

// normalizeADE normalizes WorkspaceMode and ADE fields in place, appending
// non-fatal LoadWarnings and falling back to defaults for any invalid values.
func (c *Config) normalizeADE() {
	rawMode := strings.TrimSpace(c.WorkspaceMode)
	if rawMode == "" {
		c.WorkspaceMode = WorkspaceModeIDE
	} else {
		norm := strings.ToLower(rawMode)
		if ValidWorkspaceMode(norm) {
			c.WorkspaceMode = norm
		} else {
			c.LoadWarnings = append(c.LoadWarnings, fmt.Sprintf("invalid workspaceMode %q (must be ide, ade, or last); falling back to %q", c.WorkspaceMode, WorkspaceModeIDE))
			c.WorkspaceMode = WorkspaceModeIDE
		}
	}

	rawStage := strings.TrimSpace(c.ADE.DefaultStage)
	if rawStage == "" {
		c.ADE.DefaultStage = ADEStageOverview
	} else {
		norm := strings.ToLower(rawStage)
		if ValidADEStage(norm) {
			c.ADE.DefaultStage = norm
		} else {
			c.LoadWarnings = append(c.LoadWarnings, fmt.Sprintf("invalid ade.defaultStage %q (must be overview, review, code, or terminal); falling back to %q", c.ADE.DefaultStage, ADEStageOverview))
			c.ADE.DefaultStage = ADEStageOverview
		}
	}

	rawAuto := strings.TrimSpace(c.ADE.AutoSwitchReview)
	if rawAuto == "" {
		c.ADE.AutoSwitchReview = ADEAutoSwitchReviewBadge
	} else {
		norm := strings.ToLower(rawAuto)
		if ValidADEAutoSwitchReview(norm) {
			c.ADE.AutoSwitchReview = norm
		} else {
			c.LoadWarnings = append(c.LoadWarnings, fmt.Sprintf("invalid ade.autoSwitchReview %q (must be badge, auto, or off); falling back to %q", c.ADE.AutoSwitchReview, ADEAutoSwitchReviewBadge))
			c.ADE.AutoSwitchReview = ADEAutoSwitchReviewBadge
		}
	}

	if c.ADE.AgentRatio == 0 {
		c.ADE.AgentRatio = DefaultADEAgentRatio
	} else if math.IsNaN(c.ADE.AgentRatio) || math.IsInf(c.ADE.AgentRatio, 0) || c.ADE.AgentRatio < MinADEAgentRatio || c.ADE.AgentRatio > MaxADEAgentRatio {
		c.LoadWarnings = append(c.LoadWarnings, fmt.Sprintf("invalid ade.agentRatio %v (must be between %.2f and %.2f); falling back to %.2f", c.ADE.AgentRatio, MinADEAgentRatio, MaxADEAgentRatio, DefaultADEAgentRatio))
		c.ADE.AgentRatio = DefaultADEAgentRatio
	}

	rawLayout := strings.TrimSpace(c.ADE.DefaultMuxLayout)
	if rawLayout == "" {
		c.ADE.DefaultMuxLayout = ADEMuxLayoutFocused
	} else {
		norm := strings.ToLower(rawLayout)
		if ValidADEMuxLayout(norm) {
			c.ADE.DefaultMuxLayout = norm
		} else {
			c.LoadWarnings = append(c.LoadWarnings, fmt.Sprintf("invalid ade.defaultMuxLayout %q (must be focused, split-h, split-v, or grid); falling back to %q", c.ADE.DefaultMuxLayout, ADEMuxLayoutFocused))
			c.ADE.DefaultMuxLayout = ADEMuxLayoutFocused
		}
	}

	if c.ADE.MaxActiveLanes == 0 {
		c.ADE.MaxActiveLanes = DefaultADEMaxActiveLanes
	} else if c.ADE.MaxActiveLanes < MinADEMaxActiveLanes || c.ADE.MaxActiveLanes > MaxADEMaxActiveLanes {
		c.LoadWarnings = append(c.LoadWarnings, fmt.Sprintf("invalid ade.maxActiveLanes %d (must be between %d and %d); falling back to %d", c.ADE.MaxActiveLanes, MinADEMaxActiveLanes, MaxADEMaxActiveLanes, DefaultADEMaxActiveLanes))
		c.ADE.MaxActiveLanes = DefaultADEMaxActiveLanes
	}

	if c.ADE.ShowSessionsSidebar == nil {
		c.ADE.ShowSessionsSidebar = BoolPtr(true)
	}

	if c.ADE.WorktreeBaseDir == "" {
		c.ADE.WorktreeBaseDir = DefaultADEWorktreeBaseDir
	} else if !ValidADEWorktreeBaseDir(c.ADE.WorktreeBaseDir) {
		c.LoadWarnings = append(c.LoadWarnings, fmt.Sprintf("invalid ade.worktreeBaseDir %q (must be a non-empty path without '..'); falling back to %q", c.ADE.WorktreeBaseDir, DefaultADEWorktreeBaseDir))
		c.ADE.WorktreeBaseDir = DefaultADEWorktreeBaseDir
	} else {
		c.ADE.WorktreeBaseDir = filepath.Clean(strings.TrimSpace(c.ADE.WorktreeBaseDir))
	}
}

func validateADEConfigForSave(cfg ADEConfig) (ADEConfig, error) {
	out := cfg
	if strings.TrimSpace(out.DefaultStage) != "" {
		norm := strings.ToLower(strings.TrimSpace(out.DefaultStage))
		if !ValidADEStage(norm) {
			return ADEConfig{}, fmt.Errorf("ade.defaultStage must be overview, review, code, or terminal")
		}
		out.DefaultStage = norm
	} else {
		out.DefaultStage = ""
	}
	if strings.TrimSpace(out.AutoSwitchReview) != "" {
		norm := strings.ToLower(strings.TrimSpace(out.AutoSwitchReview))
		if !ValidADEAutoSwitchReview(norm) {
			return ADEConfig{}, fmt.Errorf("ade.autoSwitchReview must be badge, auto, or off")
		}
		out.AutoSwitchReview = norm
	} else {
		out.AutoSwitchReview = ""
	}
	if out.AgentRatio != 0 {
		if math.IsNaN(out.AgentRatio) || math.IsInf(out.AgentRatio, 0) || out.AgentRatio < MinADEAgentRatio || out.AgentRatio > MaxADEAgentRatio {
			return ADEConfig{}, fmt.Errorf("ade.agentRatio must be between %.2f and %.2f", MinADEAgentRatio, MaxADEAgentRatio)
		}
	}
	if strings.TrimSpace(out.DefaultMuxLayout) != "" {
		norm := strings.ToLower(strings.TrimSpace(out.DefaultMuxLayout))
		if !ValidADEMuxLayout(norm) {
			return ADEConfig{}, fmt.Errorf("ade.defaultMuxLayout must be focused, split-h, split-v, or grid")
		}
		out.DefaultMuxLayout = norm
	} else {
		out.DefaultMuxLayout = ""
	}
	if out.MaxActiveLanes != 0 {
		if out.MaxActiveLanes < MinADEMaxActiveLanes || out.MaxActiveLanes > MaxADEMaxActiveLanes {
			return ADEConfig{}, fmt.Errorf("ade.maxActiveLanes must be between %d and %d", MinADEMaxActiveLanes, MaxADEMaxActiveLanes)
		}
	}
	if out.WorktreeBaseDir != "" {
		if !ValidADEWorktreeBaseDir(out.WorktreeBaseDir) {
			return ADEConfig{}, fmt.Errorf("ade.worktreeBaseDir must be a non-empty path without '..'")
		}
		out.WorktreeBaseDir = filepath.Clean(strings.TrimSpace(out.WorktreeBaseDir))
	}
	return out, nil
}
