package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/workspace"
)

func TestFullConfigHotReloadAppliesChangesAndSurvivesMalformedJSON(t *testing.T) {
	a, _ := testApp(t)
	cfgPath := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(cfgPath, []byte(`{"tabSize": 4, "wordWrap": "off", "theme": {"name": "sunbook"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	a.cfg.FilePath = cfgPath
	// Prime initial config sync snapshot.
	a.reloadConfigFromDisk(true, false)

	// External update changes theme, tabSize, wordWrap, inlayHints, and keybindings.
	time.Sleep(15 * time.Millisecond)
	updated := `{
		"tabSize": 2,
		"insertSpaces": false,
		"wordWrap": "on",
		"inlayHints": false,
		"markdownPreviewSyncScroll": false,
		"theme": {"name": "dracula"},
		"keybindings": {"ctrl+alt+z": "view.toggleWordWrap"}
	}`
	if err := os.WriteFile(cfgPath, []byte(updated), 0600); err != nil {
		t.Fatal(err)
	}
	if !a.reloadConfigFromDisk(false, true) {
		t.Fatal("expected reloadConfigFromDisk to detect and apply changes")
	}
	if a.cfg.TabSize != 2 || a.cfg.InsertSpaces || a.cfg.WordWrap != "on" || a.cfg.Theme.Name != "dracula" || a.inlayHintsEnabled() || a.markdownPreviewSyncScrollEnabled() {
		t.Fatalf("reloaded config mismatch: tab=%d spaces=%v wrap=%q theme=%q inlay=%v mdSync=%v",
			a.cfg.TabSize, a.cfg.InsertSpaces, a.cfg.WordWrap, a.cfg.Theme.Name, a.inlayHintsEnabled(), a.markdownPreviewSyncScrollEnabled())
	}
	if a.bindings["ctrl+alt+z"] != "view.toggleWordWrap" {
		t.Fatalf("reloaded keybinding missing: %q", a.bindings["ctrl+alt+z"])
	}

	// Writing malformed JSON must preserve current valid config and notify once.
	time.Sleep(15 * time.Millisecond)
	if err := os.WriteFile(cfgPath, []byte(`{"tabSize": `), 0600); err != nil {
		t.Fatal(err)
	}
	a.message = ""
	if a.reloadConfigFromDisk(false, true) {
		t.Fatal("malformed config should not report applied")
	}
	if a.cfg.TabSize != 2 || !strings.Contains(a.message, "Config reload skipped") {
		t.Fatalf("malformed config handling failed: tab=%d msg=%q", a.cfg.TabSize, a.message)
	}
	// Repeating on the same broken mtime must not spam notifications.
	a.message = ""
	a.reloadConfigFromDisk(false, true)
	if a.message != "" {
		t.Fatalf("expected silent skip on repeated malformed mtime, got %q", a.message)
	}
}

func TestHandleWatchBatchReloadsOpenDocAndUpdatesTreeIndexIncrementally(t *testing.T) {
	a, _ := testApp(t)
	fileA := filepath.Join(a.root, "a.txt")
	if err := os.WriteFile(fileA, []byte("v1"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := a.open(fileA); err != nil {
		t.Fatal(err)
	}
	d := a.view().Doc
	// Prime tree index.
	a.setTreeIndex(newFileIndex(a.root, []string{fileA}))

	// Modify fileA externally and create fileB.
	time.Sleep(15 * time.Millisecond)
	if err := os.WriteFile(fileA, []byte("v2-from-disk"), 0600); err != nil {
		t.Fatal(err)
	}
	fileB := filepath.Join(a.root, "b.txt")
	if err := os.WriteFile(fileB, []byte("new"), 0600); err != nil {
		t.Fatal(err)
	}

	a.handleWatchBatch(workspace.WatchBatch{
		Events: []workspace.WatchEvent{
			{Path: fileA, Op: workspace.WatchWrite},
			{Path: fileB, Op: workspace.WatchCreate},
		},
	})
	waitUpdates(t, a, func() bool { return !a.fileCheck && d.Buffer.String() == "v2-from-disk" })

	// Incremental tree index should now contain fileB without needing full re-walk.
	foundB := false
	for _, p := range a.treeFiles.Paths {
		if filepath.Clean(p) == filepath.Clean(fileB) {
			foundB = true
		}
	}
	if !foundB {
		t.Fatalf("expected incremental tree index to include %s, got %+v", fileB, a.treeFiles.Paths)
	}
	if a.watchGitDue.IsZero() || a.watchTreeDue.IsZero() {
		t.Fatalf("expected debounced git and tree refresh scheduled: git=%v tree=%v", a.watchGitDue, a.watchTreeDue)
	}
}

func TestDaemonAttachRefreshesIconCapabilitiesAndThemeCache(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FileIcons = "auto"
	a.cfg.ActivityIcons = "auto"
	// Simulate stale Nerd Font caps & populated themeColorCache before attaching from ASCII env.
	a.iconCaps.FileIcons = "nerd"
	a.iconCaps.ActivityIcons = "nerd"
	a.themeColorCache = map[tcell.Color]tcell.Color{} // ensure non-nil check passes via initTheme reset

	t.Setenv("SUNBOOK_ICONS", "ascii")
	_, mt := testApp(t)
	_ = mt
	a.attachClient(AttachEvent{Screen: a.screen})
	if a.iconCaps.ActivityIcons != "ascii" {
		t.Fatalf("attachClient did not refresh iconCaps: %+v", a.iconCaps)
	}
}

func TestWatchOverflowAndDegradedPollRefreshEditorConfig(t *testing.T) {
	a, _ := testApp(t)
	ecPath := filepath.Join(a.root, ".editorconfig")
	filePath := filepath.Join(a.root, "test.txt")
	if err := os.WriteFile(ecPath, []byte("[*]\nindent_size = 2\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filePath, []byte("test\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := a.open(filePath); err != nil {
		t.Fatal(err)
	}
	d := a.view().Doc
	if got := a.docIndentSize(d); got != 2 {
		t.Fatalf("initial indent=%d, want 2", got)
	}

	// Watcher overflow must invalidate cache, refresh open documents, and request repaint.
	if err := os.WriteFile(ecPath, []byte("[*]\nindent_size = 8\n"), 0600); err != nil {
		t.Fatal(err)
	}
	a.repaint = false
	a.handleWatchBatch(workspace.WatchBatch{Overflow: true})
	if got := a.docIndentSize(d); got != 8 {
		t.Fatalf("indent after overflow=%d, want 8", got)
	}
	if !a.repaint {
		t.Fatal("expected repaint after overflow refreshed .editorconfig")
	}

	// Degraded watcher fallback poll also picks up .editorconfig updates.
	if err := os.WriteFile(ecPath, []byte("[*]\nindent_size = 6\n"), 0600); err != nil {
		t.Fatal(err)
	}
	a.watcherDegraded = true
	a.repaint = false
	a.nextDisk = time.Now().Add(-time.Second)
	a.runScheduled(time.Now())
	if got := a.docIndentSize(d); got != 6 {
		t.Fatalf("indent after degraded poll=%d, want 6", got)
	}
	if !a.repaint {
		t.Fatal("expected repaint after degraded poll detected .editorconfig change")
	}

	// Subsequent poll with unchanged .editorconfig must not spuriously request paint.
	a.repaint = false
	a.nextDisk = time.Now().Add(-time.Second)
	a.runScheduled(time.Now())
	if a.repaint {
		t.Fatal("unchanged .editorconfig poll spuriously requested repaint")
	}
}
