package ui

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v3/vt"
	"sunbook/internal/config"
)

func TestADESessionPersistenceV2RoundTripAndBackwardCompat(t *testing.T) {
	a, mt := testApp(t)
	mt.SetSize(vt.Coord{X: 132, Y: 38})
	a.screen.Sync()
	a.cfg.FilePath = filepath.Join(t.TempDir(), "config.json")
	a.cfg.WorkspaceMode = config.WorkspaceModeLast

	sample := filepath.Join(a.root, "main.go")
	if err := os.WriteFile(sample, []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := a.open(sample); err != nil {
		t.Fatal(err)
	}

	a.enterADEMode()
	a.adeSetStage(adeStageCode, false)
	a.ade.stageOpen = true
	a.ade.agentRatio = 0.64
	a.ensureADEMux().layout = adeMuxSplitV
	a.sidebar = true
	a.sidebarView = "Sessions"

	if err := a.saveSession(); err != nil {
		t.Fatalf("saveSession: %v", err)
	}

	// Verify saved JSON retains Version 2 and ADE fields.
	sessPath := sessionFilePath(a.cfg.FilePath, a.root)
	raw, err := os.ReadFile(sessPath)
	if err != nil {
		t.Fatalf("read session file: %v", err)
	}
	var saved workspaceSession
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatalf("unmarshal session: %v", err)
	}
	if saved.Version != 2 || !saved.ADEMode || saved.ADEStageTab != string(adeStageCode) ||
		saved.ADEMuxLayout != config.ADEMuxLayoutSplitV || math.Abs(saved.ADEAgentRatio-0.64) > 0.001 {
		t.Fatalf("unexpected saved session fields: %+v", saved)
	}

	// Restore into a fresh App pointing to the same root & config dir with workspaceMode="last".
	a2, mt2 := testApp(t)
	mt2.SetSize(vt.Coord{X: 132, Y: 38})
	a2.screen.Sync()
	a2.root = a.root
	a2.cfg.FilePath = a.cfg.FilePath
	a2.cfg.WorkspaceMode = config.WorkspaceModeLast
	a2.readOnly = false
	a2.restoreSession()

	if !a2.inADEMode() {
		t.Fatalf("expected restoreSession with workspaceMode=last to re-enter ADE mode")
	}
	if a2.ade.stageTab != adeStageCode || math.Abs(a2.ade.agentRatio-0.64) > 0.001 {
		t.Fatalf("expected restored ADE prefs stage=code ratio=0.64, got stage=%q ratio=%.2f", a2.ade.stageTab, a2.ade.agentRatio)
	}
	if a2.adeMux == nil || a2.adeMux.layout != adeMuxSplitV {
		t.Fatalf("expected restored ADE mux layout SplitV, got %+v", a2.adeMux)
	}

	// Backward compatibility: loading an old v2 JSON without any ADE fields must succeed in IDE mode.
	legacyJSON := `{"version":2,"root":"` + filepath.ToSlash(a.root) + `","layout":{"kind":"leaf","tabs":[{"path":"` + filepath.ToSlash(sample) + `"}],"activeTab":"` + filepath.ToSlash(sample) + `"}}`
	if err := os.WriteFile(sessPath, []byte(legacyJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	a3, mt3 := testApp(t)
	mt3.SetSize(vt.Coord{X: 132, Y: 38})
	a3.screen.Sync()
	a3.root = a.root
	a3.cfg.FilePath = a.cfg.FilePath
	a3.cfg.WorkspaceMode = config.WorkspaceModeLast
	a3.readOnly = false
	a3.restoreSession()
	if a3.inADEMode() {
		t.Fatalf("legacy v2 session without adeMode must remain in IDE mode")
	}
}

func TestApplyStartupWorkspaceModePrecedenceAndReadOnlyGuard(t *testing.T) {
	// 1. CLI --ade overrides config workspaceMode="ide".
	a, _ := testApp(t)
	a.cfg.WorkspaceMode = config.WorkspaceModeIDE
	a.readOnly = false
	a.ApplyStartupWorkspaceMode(config.WorkspaceModeADE)
	if !a.inADEMode() {
		t.Fatalf("expected --ade override to enter ADE mode over config ide")
	}

	// 2. CLI --ide overrides config workspaceMode="ade".
	a.cfg.WorkspaceMode = config.WorkspaceModeADE
	a.ApplyStartupWorkspaceMode(config.WorkspaceModeIDE)
	if a.inADEMode() {
		t.Fatalf("expected --ide override to exit ADE mode over config ade")
	}

	// 3. Config workspaceMode="ade" enters ADE when override is empty.
	a.ApplyStartupWorkspaceMode("")
	if !a.inADEMode() {
		t.Fatalf("expected config workspaceMode=ade to enter ADE mode")
	}

	// 4. Config workspaceMode="last" preserves restored ADE state.
	a.cfg.WorkspaceMode = config.WorkspaceModeLast
	a.ApplyStartupWorkspaceMode("")
	if !a.inADEMode() {
		t.Fatalf("expected workspaceMode=last to preserve active ADE mode")
	}

	// 5. Read-Only workspace blocks ADE even with --ade override.
	a.readOnly = true
	a.ApplyStartupWorkspaceMode(config.WorkspaceModeADE)
	if a.inADEMode() {
		t.Fatalf("Read-Only workspace must never stay in ADE mode even with --ade")
	}
}

func TestADESettingsTabEntriesAndAtomicConfigPersistence(t *testing.T) {
	a, _ := testApp(t)
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(cfgPath, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	a.cfg.FilePath = cfgPath

	entries := a.buildSettingsEntries()
	wantIDs := map[string]bool{
		"workspaceMode":          false,
		"adeDefaultStage":        false,
		"adeAutoSwitchReview":    false,
		"adeDefaultMuxLayout":    false,
		"adeMaxActiveLanes":      false,
		"adeAgentRatio":          false,
		"adeShowSessionsSidebar": false,
	}
	byID := make(map[string]settingsEntry, len(entries))
	for _, e := range entries {
		if _, ok := wantIDs[e.ID]; ok {
			if e.Category != settingsCatCodeAI {
				t.Fatalf("expected setting %q in category %q, got %q", e.ID, settingsCatCodeAI, e.Category)
			}
			wantIDs[e.ID] = true
			byID[e.ID] = e
		}
	}
	for id, found := range wantIDs {
		if !found {
			t.Fatalf("missing ADE setting entry %q in Settings Tab", id)
		}
	}

	// Apply edits via Settings Tab callbacks and verify atomic persistence to config.json.
	byID["workspaceMode"].OnSetString(config.WorkspaceModeADE)
	byID["adeDefaultStage"].OnSetString(config.ADEStageReview)
	byID["adeAutoSwitchReview"].OnSetString(config.ADEAutoSwitchReviewAuto)
	byID["adeDefaultMuxLayout"].OnSetString(config.ADEMuxLayoutGrid)
	byID["adeMaxActiveLanes"].OnSetInt(8)
	byID["adeAgentRatio"].OnSetInt(65)
	byID["adeShowSessionsSidebar"].OnToggle()

	loaded, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if loaded.EffectiveWorkspaceMode() != config.WorkspaceModeADE {
		t.Fatalf("persisted workspaceMode=%q, want ade", loaded.EffectiveWorkspaceMode())
	}
	if loaded.ADE.EffectiveDefaultStage() != config.ADEStageReview {
		t.Fatalf("persisted defaultStage=%q, want review", loaded.ADE.EffectiveDefaultStage())
	}
	if loaded.ADE.EffectiveAutoSwitchReview() != config.ADEAutoSwitchReviewAuto {
		t.Fatalf("persisted autoSwitchReview=%q, want auto", loaded.ADE.EffectiveAutoSwitchReview())
	}
	if loaded.ADE.EffectiveDefaultMuxLayout() != config.ADEMuxLayoutGrid {
		t.Fatalf("persisted defaultMuxLayout=%q, want grid", loaded.ADE.EffectiveDefaultMuxLayout())
	}
	if loaded.ADE.EffectiveMaxActiveLanes() != 8 {
		t.Fatalf("persisted maxActiveLanes=%d, want 8", loaded.ADE.EffectiveMaxActiveLanes())
	}
	if math.Abs(loaded.ADE.EffectiveAgentRatio()-0.65) > 0.001 {
		t.Fatalf("persisted agentRatio=%.2f, want 0.65", loaded.ADE.EffectiveAgentRatio())
	}
	if loaded.ADE.EffectiveShowSessionsSidebar() {
		t.Fatalf("persisted showSessionsSidebar=true, want false after toggle")
	}
}

func TestADEConfigHotReloadAppliesLiveFields(t *testing.T) {
	a, _ := testApp(t)
	a.enterADEMode()
	a.ensureADEMux()

	next := a.cfg
	next.WorkspaceMode = config.WorkspaceModeLast
	next.ADE.MaxActiveLanes = 9
	next.ADE.AutoSwitchReview = config.ADEAutoSwitchReviewAuto
	next.ADE.AgentRatio = 0.70

	changed := a.applyReloadedConfig(next, false, false)
	if !changed {
		t.Fatalf("expected applyReloadedConfig to detect ADE config changes")
	}
	if a.adeMux.maxLanes != 9 {
		t.Fatalf("expected live maxLanes=9, got %d", a.adeMux.maxLanes)
	}
	if a.ade.autoSwitchReview != config.ADEAutoSwitchReviewAuto {
		t.Fatalf("expected live autoSwitchReview=auto, got %q", a.ade.autoSwitchReview)
	}
	if math.Abs(a.ade.agentRatio-0.70) > 0.001 {
		t.Fatalf("expected live agentRatio=0.70, got %.2f", a.ade.agentRatio)
	}
}

func TestADEDaemonSnapshotAttachModeAndBusyError(t *testing.T) {
	a, _ := testApp(t)
	a.readOnly = false

	// Initially IDE mode with lazy adeMux (0 lanes before ADE/ACP starts).
	snap := a.daemonSnapshot()
	if snap.WorkspaceMode != config.WorkspaceModeIDE || snap.ActiveLanes != 0 || snap.RunningLanes != 0 {
		t.Fatalf("unexpected initial IDE daemonSnapshot: %+v", snap)
	}

	// Entering ADE mode and creating a running second lane updates snapshot & summary.
	a.enterADEMode()
	lane2, err := a.createADELane("Runner", "", adeLaneShared, "", "", "")
	if err != nil {
		t.Fatalf("createADELane: %v", err)
	}
	lane2.ACP.turnActive = true

	snap = a.daemonSnapshot()
	if snap.WorkspaceMode != config.WorkspaceModeADE || snap.ActiveLanes != 2 || snap.RunningLanes != 1 {
		t.Fatalf("unexpected ADE daemonSnapshot: %+v", snap)
	}
	summary := a.daemonSessionSummary()
	if !strings.Contains(summary, "[ADE]") || !strings.Contains(summary, "2 lanes (1 running)") {
		t.Fatalf("unexpected daemonSessionSummary: %q", summary)
	}

	busyErr := (&DaemonBusyError{Root: a.root, WorkspaceMode: config.WorkspaceModeADE, ActiveLanes: 2, RunningLanes: 1}).Error()
	if !strings.Contains(busyErr, "1 running agent lane") {
		t.Fatalf("expected DaemonBusyError to mention running agent lane, got %q", busyErr)
	}

	// Attaching with WorkspaceMode="ide" switches back to IDE mode cleanly.
	lane2.ACP.turnActive = false
	a.attached = false
	a.attachClient(AttachEvent{Screen: a.screen, WorkspaceMode: config.WorkspaceModeIDE})
	if a.inADEMode() {
		t.Fatalf("expected attachClient with WorkspaceMode=ide to exit ADE mode")
	}

	// Attaching with WorkspaceMode="ade" switches back into ADE mode cleanly.
	a.attached = false
	a.attachClient(AttachEvent{Screen: a.screen, WorkspaceMode: config.WorkspaceModeADE})
	if !a.inADEMode() {
		t.Fatalf("expected attachClient with WorkspaceMode=ade to enter ADE mode")
	}
}
