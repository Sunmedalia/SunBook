package ui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v3"
	"github.com/gdamore/tcell/v3/vt"
	"sunbook/internal/config"
	gitservice "sunbook/internal/git"
	"sunbook/internal/lsp"
	"sunbook/internal/plugin"
	"sunbook/internal/text"
)

func testAppAt(t *testing.T, root, cfgPath string) (*App, vt.MockTerm) {
	t.Helper()
	mt := vt.NewMockTerm(vt.MockOptSize{X: 110, Y: 32})
	screen, err := tcell.NewTerminfoScreenFromTty(mt)
	if err != nil {
		t.Fatal(err)
	}
	if err = screen.Init(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(screen.Fini)
	cfg := config.Default()
	if cfgPath != "" {
		cfg, err = config.Load(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
	}
	cfg.RestoreSession = false
	app, err := New(screen, cfg, root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Close)
	app.layout()
	return app, mt
}

func trustModalScreenRow(a *App, y int) string {
	w, _ := a.screen.Size()
	var b strings.Builder
	for x := 0; x < w; x++ {
		ch, _, _ := a.screen.Get(x, y)
		if ch == "" {
			ch = " "
		}
		b.WriteString(ch)
	}
	return b.String()
}

func TestOpenDialogOpensSiblingFolderViaButtonAndReadOnlyMode(t *testing.T) {
	parent := t.TempDir()
	projA := filepath.Join(parent, "projA")
	projB := filepath.Join(parent, "projB")
	subB := filepath.Join(projB, "sub")
	fileB := filepath.Join(subB, "hello.txt")
	writeOpenFixture(t, filepath.Join(projA, "a.txt"), "alpha\n")
	writeOpenFixture(t, fileB, "hello world\n")

	cfgPath := filepath.Join(t.TempDir(), "config.json")
	a, _ := testAppAt(t, projA, cfgPath)
	projBCanon := canonicalFolderPath(projB)
	fileBCanon := canonicalFolderPath(fileB)

	// Open browser (Ctrl+O) -> Up to parent -> enter projB -> click [Open Folder].
	a.fileOpen()
	waitPicker(t, a)
	a.draw()
	if !strings.Contains(a.modal.Title, "Open File") || !strings.Contains(a.modal.Title, "Folder") {
		t.Fatalf("unexpected Open title: %q", a.modal.Title)
	}
	click(a, a.modal.openPicker().UpRect.X+1, a.modal.openPicker().UpRect.Y)
	waitPicker(t, a)
	a.draw()

	// Find projB row and click it to browse into projB.
	projBIdx := -1
	for i, it := range a.modal.Visible {
		if it.Dir && it.Label == "projB" {
			projBIdx = i
			break
		}
	}
	if projBIdx < 0 {
		t.Fatalf("projB sibling folder missing in Open modal: %+v", a.modal.Visible)
	}
	click(a, a.modalRect.X+6, a.modal.ListY+projBIdx)
	waitPicker(t, a)
	a.draw()
	if canonicalFolderPath(a.modal.openPicker().Dir) != projBCanon {
		t.Fatalf("did not browse into projB: got %q, want %q", a.modal.openPicker().Dir, projBCanon)
	}

	// Click the [Open Folder] button in the Open navigation bar.
	if a.modal.openPicker().FolderRect.W == 0 {
		t.Fatal("Open Folder button not rendered in Open navigation bar")
	}
	click(a, a.modal.openPicker().FolderRect.X+1, a.modal.openPicker().FolderRect.Y)

	// Sibling folder is untrusted -> Trust confirmation modal must appear.
	if a.modal == nil || !strings.Contains(a.modal.Title, "Trust folder projB") {
		t.Fatalf("expected Trust folder modal, got %+v", a.modal)
	}
	if len(a.modal.Items) != 3 || a.modal.Items[0].Label != "Trust & Edit" || a.modal.Items[1].Label != "Open Read-Only" || a.modal.Items[2].Label != "Cancel" {
		t.Fatalf("unexpected trust choices: %+v", a.modal.Items)
	}

	// Choose Open Read-Only (index 1).
	a.modal.Selected = 1
	a.modalAccept()
	if a.modal != nil {
		t.Fatalf("trust modal stayed open: %+v", a.modal)
	}
	if a.root != projBCanon || !a.readOnly {
		t.Fatalf("root=%q readOnly=%v, want %q true", a.root, a.readOnly, projBCanon)
	}
	if a.isFolderTrusted(projBCanon) {
		t.Fatal("read-only open must not trust folder")
	}

	// Status bar shows clickable READ-ONLY badge and disables write toolbar buttons.
	a.draw()
	_, h := a.screen.Size()
	statusLine := trustModalScreenRow(a, h-1)
	if !strings.Contains(statusLine, "READ-ONLY") {
		t.Fatalf("status bar missing READ-ONLY badge: %q", statusLine)
	}
	if a.buttonEnabled("file.save") || a.buttonEnabled("file.new") || a.buttonEnabled("file.newFolder") {
		t.Fatal("write toolbar buttons should be disabled in Read-Only mode")
	}
	if !a.buttonEnabled("file.open") {
		t.Fatal("Open button must remain enabled in Read-Only mode")
	}

	// Open a file inside projB: viewing works, all edits/saves/mutations are blocked.
	if err := a.open(fileBCanon); err != nil {
		t.Fatal(err)
	}
	a.key(tcell.NewEventKey(tcell.KeyRune, "X", 0))
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	a.key(tcell.NewEventKey(tcell.KeyBackspace, "", 0))
	a.key(tcell.NewEventKey(tcell.KeyDelete, "", 0))
	a.key(tcell.NewEventKey(tcell.KeyTab, "", 0))
	a.paste("pasted text")
	a.execute("file.save")
	a.execute("file.new")
	a.execute("file.newFolder")
	a.execute("search.workspaceReplace")
	a.renameFile()
	a.deleteExplorerFile()
	if a.modal != nil {
		t.Fatalf("blocked read-only action opened modal: %+v", a.modal)
	}
	if got := a.view().Doc.Buffer.String(); got != "hello world\n" {
		t.Fatalf("buffer modified in Read-Only mode: %q", got)
	}
	if !strings.Contains(a.message, "Read-Only") {
		t.Fatalf("expected Read-Only notice, got %q", a.message)
	}
	diskBytes, err := os.ReadFile(fileBCanon)
	if err != nil || string(diskBytes) != "hello world\n" {
		t.Fatalf("disk file modified in Read-Only mode: %q err=%v", string(diskBytes), err)
	}
}

func TestWorkspaceTrustInheritanceAcrossSubfoldersAndRePromptForNewSibling(t *testing.T) {
	parent := t.TempDir()
	projA := filepath.Join(parent, "projA")
	subA := filepath.Join(projA, "subA")
	projB := filepath.Join(parent, "projB")
	subB := filepath.Join(projB, "subB")
	deepB := filepath.Join(subB, "deep")
	projBSimilar := filepath.Join(parent, "projB-other")
	projC := filepath.Join(parent, "projC")
	for _, dir := range []string{subA, deepB, projBSimilar, projC} {
		writeOpenFixture(t, filepath.Join(dir, "f.txt"), "ok\n")
	}

	cfgPath := filepath.Join(t.TempDir(), "config.json")
	a, _ := testAppAt(t, projA, cfgPath)

	// 1. Subfolder of initial workspace opens directly in Edit mode without prompting.
	if err := a.openWorkspaceFolder(subA); err != nil {
		t.Fatal(err)
	}
	if a.modal != nil || a.root != canonicalFolderPath(subA) || a.readOnly {
		t.Fatalf("subfolder of trusted workspace prompted or readOnly: modal=%+v root=%q ro=%v", a.modal, a.root, a.readOnly)
	}

	// 2. Sibling projB prompts; choosing Read-Only does NOT trust projB or its subfolders.
	if err := a.openWorkspaceFolder(projB); err != nil {
		t.Fatal(err)
	}
	if a.modal == nil || !strings.Contains(a.modal.Title, "Trust folder projB") {
		t.Fatalf("expected trust prompt for projB, got %+v", a.modal)
	}
	a.modal.Selected = 1 // Open Read-Only
	a.modalAccept()
	if !a.readOnly || a.root != canonicalFolderPath(projB) {
		t.Fatalf("expected Read-Only in projB, got root=%q ro=%v", a.root, a.readOnly)
	}

	// Opening subB after opening projB Read-Only must STILL prompt!
	if err := a.openWorkspaceFolder(subB); err != nil {
		t.Fatal(err)
	}
	if a.modal == nil || !strings.Contains(a.modal.Title, "Trust folder subB") {
		t.Fatalf("subfolder of untrusted Read-Only folder must still prompt, got %+v", a.modal)
	}
	a.key(tcell.NewEventKey(tcell.KeyEsc, "", 0))

	// 3. Reopen projB and choose Trust & Edit -> switches to Edit mode and persists trust.
	if err := a.openWorkspaceFolder(projB); err != nil {
		t.Fatal(err)
	}
	if a.modal == nil || !strings.Contains(a.modal.Title, "Trust folder projB") {
		t.Fatalf("expected trust prompt for current Read-Only projB, got %+v", a.modal)
	}
	a.modal.Selected = 0 // Trust & Edit
	a.modalAccept()
	if a.readOnly || a.root != canonicalFolderPath(projB) {
		t.Fatalf("expected Edit mode in projB, got root=%q ro=%v", a.root, a.readOnly)
	}
	// Editing works now.
	a.key(tcell.NewEventKey(tcell.KeyRune, "Z", 0))
	if a.view().Doc.Buffer.String() != "Z" {
		t.Fatalf("editing failed after trusting folder: %q", a.view().Doc.Buffer.String())
	}
	a.view().Undo(false)

	// 4. After trusting projB, subB, deepB, and projB itself NEVER prompt again!
	for _, dir := range []string{subB, deepB, projB} {
		if err := a.openWorkspaceFolder(dir); err != nil {
			t.Fatal(err)
		}
		if a.modal != nil || a.readOnly || a.root != canonicalFolderPath(dir) {
			t.Fatalf("trusted folder/subfolder %q prompted or readOnly: modal=%+v root=%q ro=%v", dir, a.modal, a.root, a.readOnly)
		}
	}

	// 5. Prefix-similar sibling projB-other, sibling projC, and parent directory MUST prompt!
	for _, untrusted := range []string{projBSimilar, projC, parent} {
		if err := a.openWorkspaceFolder(untrusted); err != nil {
			t.Fatal(err)
		}
		if a.modal == nil || !strings.Contains(a.modal.Title, "Trust folder") {
			t.Fatalf("untrusted folder %q bypassed trust prompt", untrusted)
		}
		a.key(tcell.NewEventKey(tcell.KeyEsc, "", 0))
	}

	// 6. Reload fresh App with the same config.json: projB and deepB stay trusted across restarts; projC still prompts!
	a2, _ := testAppAt(t, projC, cfgPath)
	if err := a2.openWorkspaceFolder(deepB); err != nil {
		t.Fatal(err)
	}
	if a2.modal != nil || a2.readOnly || a2.root != canonicalFolderPath(deepB) {
		t.Fatalf("persisted trust not honored for subfolder across restart: modal=%+v root=%q ro=%v", a2.modal, a2.root, a2.readOnly)
	}
	if err := a2.openWorkspaceFolder(projBSimilar); err != nil {
		t.Fatal(err)
	}
	if a2.modal == nil || !strings.Contains(a2.modal.Title, "Trust folder projB-other") {
		t.Fatalf("new sibling after restart did not prompt trust: %+v", a2.modal)
	}
}

func TestOpenFolderCommandAndKeyboardShortcuts(t *testing.T) {
	parent := t.TempDir()
	projA := filepath.Join(parent, "projA")
	projB := filepath.Join(parent, "projB")
	writeOpenFixture(t, filepath.Join(projA, "main.go"), "package main\n")
	writeOpenFixture(t, filepath.Join(projB, "sub", "app.go"), "package sub\n")

	cfgPath := filepath.Join(t.TempDir(), "config.json")
	a, _ := testAppAt(t, projA, cfgPath)

	// Ctrl+O -> Alt+Up -> Ctrl+Enter on selected sibling folder opens Trust prompt directly.
	a.fileOpen()
	waitPicker(t, a)
	a.key(tcell.NewEventKey(tcell.KeyUp, "", tcell.ModAlt))
	waitPicker(t, a)
	for i, it := range a.modal.Visible {
		if it.Dir && it.Label == "projB" {
			a.modal.Selected = i
			break
		}
	}
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", tcell.ModCtrl))
	if a.modal == nil || !strings.Contains(a.modal.Title, "Trust folder projB") {
		t.Fatalf("Ctrl+Enter on folder did not open trust prompt: %+v", a.modal)
	}
	// Cancel keeps workspace unchanged and does not trust projB.
	a.modal.Selected = 2 // Cancel
	a.modalAccept()
	if a.root != canonicalFolderPath(projA) || a.isFolderTrusted(projB) {
		t.Fatalf("Cancel mutated workspace or trust: root=%q trusted=%v", a.root, a.isFolderTrusted(projB))
	}

	// Ctrl+O -> Ctrl+L edit path -> Ctrl+Enter opens typed folder directly.
	a.fileOpen()
	waitPicker(t, a)
	a.key(tcell.NewEventKey(tcell.KeyCtrlL, "", 0))
	a.paste(projB)
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", tcell.ModCtrl))
	if a.modal == nil || !strings.Contains(a.modal.Title, "Trust folder projB") {
		t.Fatalf("Ctrl+L + Ctrl+Enter did not open trust prompt: %+v", a.modal)
	}
	a.key(tcell.NewEventKey(tcell.KeyEsc, "", 0))

	// File: Open Folder… browser shows only folders; Tab enters; Enter opens selected folder.
	a.execute("file.folder")
	waitPicker(t, a)
	if a.modal == nil || a.modal.Title != "Open Folder" || !a.modal.openPicker().FolderOnly {
		t.Fatalf("expected Open Folder modal, got %+v", a.modal)
	}
	// projA only has main.go (a file), so FolderOnly lists 0 items.
	if len(a.modal.Visible) != 0 {
		t.Fatalf("FolderOnly listed non-folders: %+v", a.modal.Visible)
	}
	a.key(tcell.NewEventKey(tcell.KeyUp, "", tcell.ModAlt))
	waitPicker(t, a)
	for i, it := range a.modal.Visible {
		if !it.Dir {
			t.Fatalf("FolderOnly listed file: %+v", it)
		}
		if it.Label == "projB" {
			a.modal.Selected = i
		}
	}
	a.key(tcell.NewEventKey(tcell.KeyTab, "", 0)) // Tab browses inside projB
	waitPicker(t, a)
	if canonicalFolderPath(a.modal.openPicker().Dir) != canonicalFolderPath(projB) {
		t.Fatalf("Tab did not browse into projB: %q", a.modal.openPicker().Dir)
	}
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0)) // Enter selects "sub" and prompts trust
	if a.modal == nil || !strings.Contains(a.modal.Title, "Trust folder sub") {
		t.Fatalf("Enter in Open Folder did not trigger trust prompt: %+v", a.modal)
	}
	a.key(tcell.NewEventKey(tcell.KeyEsc, "", 0))

	// Cancelling save on a dirty buffer during workspace switch must NOT record trust.
	a.typeInput("unsaved edit")
	if err := a.openWorkspaceFolder(projB); err != nil {
		t.Fatal(err)
	}
	a.modal.Selected = 0 // Trust & Edit
	a.modalAccept()
	// Now confirmDocument prompt for dirty buffer appears; choose Cancel (index 2).
	if a.modal == nil || !strings.Contains(a.modal.Title, "Save changes") {
		t.Fatalf("expected unsaved confirmation modal, got %+v", a.modal)
	}
	a.modal.Selected = 2 // Cancel
	a.modalAccept()
	if a.root != canonicalFolderPath(projA) || a.isFolderTrusted(projB) {
		t.Fatalf("cancelled switch leaked workspace or trust: root=%q trusted=%v", a.root, a.isFolderTrusted(projB))
	}
}

func TestReadOnlyPromoteViaStatusBadgeAndManageTrustedFolders(t *testing.T) {
	parent := t.TempDir()
	projA := filepath.Join(parent, "projA")
	projB := filepath.Join(parent, "projB")
	writeOpenFixture(t, filepath.Join(projA, "a.txt"), "a\n")
	writeOpenFixture(t, filepath.Join(projB, "b.txt"), "b\n")

	cfgPath := filepath.Join(t.TempDir(), "config.json")
	a, _ := testAppAt(t, projA, cfgPath)

	if err := a.openWorkspaceFolder(projB); err != nil {
		t.Fatal(err)
	}
	a.modal.Selected = 1 // Open Read-Only
	a.modalAccept()
	if !a.readOnly {
		t.Fatal("expected Read-Only mode")
	}

	// Click the READ-ONLY badge on the status bar.
	a.draw()
	roBtn := rect{}
	for _, b := range a.buttons {
		if b.Command == "workspace.trust" {
			roBtn = b.rect
			break
		}
	}
	if roBtn.W == 0 {
		t.Fatal("READ-ONLY status bar button not registered")
	}
	click(a, roBtn.X+1, roBtn.Y)
	if a.modal == nil || !strings.Contains(a.modal.Title, "Trust folder projB") {
		t.Fatalf("clicking READ-ONLY did not open trust dialog: %+v", a.modal)
	}
	a.modal.Selected = 0 // Trust & Edit
	a.modalAccept()
	if a.readOnly || !a.isFolderTrusted(projB) {
		t.Fatalf("promoting via READ-ONLY failed: ro=%v trusted=%v", a.readOnly, a.isFolderTrusted(projB))
	}

	// Manage Trusted Folders -> revoke trust for projB -> switches back to Read-Only.
	a.execute("workspace.trustedFolders")
	if a.modal == nil || a.modal.Title != "Trusted Folders" {
		t.Fatalf("expected Trusted Folders modal, got %+v", a.modal)
	}
	found := false
	for i, it := range a.modal.Visible {
		if it.Label == "projB" {
			a.modal.Selected = i
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("projB missing from Trusted Folders modal: %+v", a.modal.Visible)
	}
	a.modalAccept() // opens "Remove trust for projB?"
	a.modal.Selected = 0
	a.modalAccept() // confirms removal
	if a.isFolderTrusted(projB) || !a.readOnly {
		t.Fatalf("revoking trust did not reset to Read-Only: trusted=%v ro=%v", a.isFolderTrusted(projB), a.readOnly)
	}
}

func TestOpenNavigationLayoutBoundsAndSymlinkEscapePrevented(t *testing.T) {
	parent := t.TempDir()
	projA := filepath.Join(parent, "projA")
	projB := filepath.Join(parent, "projB")
	writeOpenFixture(t, filepath.Join(projA, "a.txt"), "a\n")
	writeOpenFixture(t, filepath.Join(projB, "b.txt"), "b\n")
	linkPath := filepath.Join(projA, "escape-to-b")
	if err := os.Symlink(projB, linkPath); err != nil {
		t.Skip("symlinks unsupported:", err)
	}

	a, mt := testAppAt(t, projA, "")
	if a.isFolderTrusted(linkPath) {
		t.Fatal("symlink inside trusted workspace escaping to untrusted sibling must not be trusted")
	}

	a.fileOpen()
	waitPicker(t, a)
	s := a.modal.openPicker()
	for _, size := range []vt.Coord{{X: 120, Y: 32}, {X: 110, Y: 32}, {X: 80, Y: 24}, {X: 50, Y: 16}, {X: 32, Y: 12}, {X: 16, Y: 8}, {X: 6, Y: 3}} {
		mt.SetSize(size)
		a.screen.Sync()
		a.draw()
		w, _ := a.screen.Size()
		rects := []rect{s.UpRect, s.PathRect, s.GoRect, s.FolderRect}
		for i, r := range rects {
			if r.W <= 0 {
				continue
			}
			if r.X < 0 || r.X+r.W > w {
				t.Fatalf("nav rect %d out of bounds at %v: %+v", i, size, r)
			}
			for j := i + 1; j < len(rects); j++ {
				o := rects[j]
				if o.W <= 0 {
					continue
				}
				if r.X < o.X+o.W && o.X < r.X+r.W {
					t.Fatalf("nav rects %d and %d overlap at %v: %+v vs %+v", i, j, size, r, o)
				}
			}
		}
	}
}

func TestRevokeSavedParentTrustWhenStartedInSubfolder(t *testing.T) {
	parent := t.TempDir()
	subA := filepath.Join(parent, "subA")
	subB := filepath.Join(parent, "subB")
	writeOpenFixture(t, filepath.Join(subA, "a.txt"), "a\n")
	writeOpenFixture(t, filepath.Join(subB, "b.txt"), "b\n")

	cfgPath := filepath.Join(t.TempDir(), "config.json")
	if err := config.SaveTrustedFolders(cfgPath, []string{canonicalFolderPath(parent)}); err != nil {
		t.Fatal(err)
	}
	a, _ := testAppAt(t, subA, cfgPath)
	if len(a.sessionTrusted) != 0 {
		t.Fatalf("expected startup inside saved trusted parent to skip sessionTrusted, got %v", a.sessionTrusted)
	}
	// Even if a descendant was also recorded in sessionTrusted, revoking parent clears it too.
	a.sessionTrusted = append(a.sessionTrusted, canonicalFolderPath(subB))
	if err := a.revokeTrustedFolder(parent); err != nil {
		t.Fatal(err)
	}
	if a.isFolderTrusted(subA) || a.isFolderTrusted(subB) || !a.readOnly {
		t.Fatalf("revoking parent failed: subA=%v subB=%v readOnly=%v", a.isFolderTrusted(subA), a.isFolderTrusted(subB), a.readOnly)
	}
}

func TestReadOnlySkipsAutomaticGitExecutionAndHardensFsmonitor(t *testing.T) {
	parent := t.TempDir()
	projA := filepath.Join(parent, "projA")
	projB := filepath.Join(parent, "projB")
	writeOpenFixture(t, filepath.Join(projA, "a.txt"), "a\n")
	writeOpenFixture(t, filepath.Join(projB, "b.txt"), "b\n")

	ctx := context.Background()
	if _, err := gitservice.Run(ctx, projB, "init"); err != nil {
		t.Skip("git unavailable:", err)
	}
	marker := filepath.Join(parent, "fsmonitor-ran")
	if _, err := gitservice.Run(ctx, projB, "config", "core.fsmonitor", "touch "+marker); err != nil {
		t.Fatal(err)
	}

	a, _ := testAppAt(t, projA, "")
	if err := a.openWorkspaceFolder(projB); err != nil {
		t.Fatal(err)
	}
	a.modal.Selected = 1 // Open Read-Only
	a.modalAccept()
	if !a.readOnly || a.git.Root != "" || a.gitError != gitReadOnlyDisabledMessage {
		t.Fatalf("expected git disabled in Read-Only mode: ro=%v root=%q err=%q", a.readOnly, a.git.Root, a.gitError)
	}
	a.refreshGit()
	a.refreshGitLog()
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("Read-Only mode executed repository core.fsmonitor")
	}
	// Even direct gitservice.ReadStatus disables core.fsmonitor via -c core.fsmonitor=false.
	if _, err := gitservice.ReadStatus(ctx, projB); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("gitservice.ReadStatus executed repository core.fsmonitor")
	}
}

func TestPluginPreviewApplyReadOnlyDistinguishesFormatAndStaticRefresh(t *testing.T) {
	a, _ := testApp(t)
	a.typeInput("#   hello\n")
	d := a.view().Doc
	out := &pluginOutcome{
		doc:     d,
		buffer:  d.Buffer,
		version: d.Buffer.Version,
		edits:   []text.Edit{{Start: 0, End: d.Buffer.Len(), Text: "# hello\n"}},
		result:  plugin.Result{Title: "Markdown Preview", Preview: &plugin.Preview{Kind: "markdown", Text: "# hello\n", Mode: "reading"}},
	}
	a.markdownPreview = &pluginSplitPreview{Outcome: out, Reading: true}
	a.setReadOnly(true)

	// Write-back format preview must be disabled and blocked via both button and keybinding.
	if a.buttonEnabled("plugins.previewApply") {
		t.Fatal("write-back Format button should be disabled in Read-Only mode")
	}
	a.focus = "markdown"
	a.pluginSplitKey(tcell.NewEventKey(tcell.KeyRune, "a", 0), "a")
	if d.Buffer.String() != "#   hello\n" {
		t.Fatalf("plugin split shortcut modified document in Read-Only mode: %q", d.Buffer.String())
	}
	if !strings.Contains(a.message, "Read-Only") {
		t.Fatalf("expected Read-Only notice, got %q", a.message)
	}

	// Read-only static preview (e.g. AI Explain) keeps Refresh enabled in Read-Only mode.
	a.markdownPreview.StaticBuffer = text.New("# Explanation\n")
	if !a.buttonEnabled("plugins.previewApply") {
		t.Fatal("static preview Refresh button should remain enabled in Read-Only mode")
	}
}

func TestReadOnlyBlocksWorkspaceReplaceCleansLSPAndAvoidsDirtyDeadlock(t *testing.T) {
	a, _ := testApp(t)
	file1 := filepath.Join(a.root, "one.txt")
	file2 := filepath.Join(a.root, "two.txt")
	writeOpenFixture(t, file1, "hello\n")
	writeOpenFixture(t, file2, "hello\n")
	if err := a.open(file1); err != nil {
		t.Fatal(err)
	}
	a.typeInput("X") // make dirty

	// Seed LSP diagnostics/floats and confirm setReadOnly(true) clears them and bumps replaceSeq.
	a.diagnostics[lsp.URI(file1)] = lsp.Diagnostics{URI: lsp.URI(file1), Diagnostics: []lsp.Diagnostic{{Message: "err"}}}
	a.hoverFloat = &hoverFloatState{Markdown: "hover"}
	a.sigFloat = &signatureFloatState{Help: &lsp.SignatureHelp{}}
	prevSeq := a.search.replaceSeq
	a.setReadOnly(true)
	if a.search.replaceSeq == prevSeq {
		t.Fatal("setReadOnly(true) did not invalidate replaceSeq")
	}
	if len(a.diagnostics) != 0 || a.hoverFloat != nil || a.sigFloat != nil {
		t.Fatalf("setReadOnly(true) left stale LSP state: diags=%d hover=%v sig=%v", len(a.diagnostics), a.hoverFloat, a.sigFloat)
	}

	// Direct applyWorkspaceReplace is blocked in Read-Only mode.
	plan := workspaceReplacePlan{
		Query:       "hello",
		Replacement: "world",
		Files:       []workspaceReplaceFile{{Path: file2, Rel: "two.txt", Matches: 1, NewContent: "world\n"}},
	}
	a.applyWorkspaceReplace(plan, true)
	raw, _ := os.ReadFile(file2)
	if string(raw) != "hello\n" {
		t.Fatalf("applyWorkspaceReplace wrote file in Read-Only mode: %q", string(raw))
	}

	// Dirty buffer close in Read-Only mode offers Discard (no deadlock) and Trust & Save.
	dirtyDoc := a.view().Doc
	a.closeDocument(dirtyDoc)
	if a.modal == nil || len(a.modal.Items) != 3 || a.modal.Items[0].Label != "Discard" || a.modal.Items[1].Label != "Trust & Save" {
		t.Fatalf("unexpected Read-Only confirmDocument modal: %+v", a.modal)
	}
	a.modal.Selected = 0 // Discard
	a.modalAccept()
	if a.modal != nil || a.view().Doc == dirtyDoc {
		t.Fatal("Discard in Read-Only mode failed to close dirty tab")
	}

	// Trust & Save flow saves file and leaves Read-Only mode cleanly.
	a.setReadOnly(false)
	if err := a.open(file2); err != nil {
		t.Fatal(err)
	}
	a.typeInput("!")
	dirty2 := a.view().Doc
	a.setReadOnly(true)
	a.closeDocument(dirty2)
	a.modal.Selected = 1 // Trust & Save
	a.modalAccept()
	if a.readOnly {
		t.Fatal("Trust & Save did not exit Read-Only mode")
	}
	raw, _ = os.ReadFile(file2)
	if string(raw) != "!hello\n" {
		t.Fatalf("Trust & Save did not persist dirty buffer: %q", string(raw))
	}
}

func TestOpenPrefixMatchHonorsSelectedAndClickedSubfolder(t *testing.T) {
	parent := t.TempDir()
	projA := filepath.Join(parent, "projA")
	sub := filepath.Join(projA, "sub")
	sub2 := filepath.Join(projA, "sub2")
	subFile := filepath.Join(projA, "sub.txt")
	writeOpenFixture(t, filepath.Join(sub, "a.txt"), "a\n")
	writeOpenFixture(t, filepath.Join(sub2, "b.txt"), "b\n")
	writeOpenFixture(t, subFile, "file content\n")

	// Untrust sub & sub2 by starting in parent/other and browsing into projA.
	other := filepath.Join(parent, "other")
	writeOpenFixture(t, filepath.Join(other, "o.txt"), "o\n")
	a, _ := testAppAt(t, other, "")

	// 1. Open Folder: browse to projA, type "sub", select "sub2", Enter -> opens sub2 (not sub).
	a.openFolder()
	waitPicker(t, a)
	a.enterOpenDirectory(a.modal, projA)
	waitPicker(t, a)
	openInput(a, "sub")
	idxSub2 := -1
	for i, it := range a.modal.Visible {
		if it.Label == "sub2" {
			idxSub2 = i
			break
		}
	}
	if idxSub2 < 0 {
		t.Fatalf("sub2 missing from filtered Open Folder list: %+v", a.modal.Visible)
	}
	a.modal.Selected = idxSub2
	a.modalAccept()
	if a.modal == nil || !strings.Contains(a.modal.Title, "Trust folder sub2") {
		t.Fatalf("expected Trust folder sub2, got %+v", a.modal)
	}
	a.key(tcell.NewEventKey(tcell.KeyEsc, "", 0))

	// 2. Open Folder mouse click on sub2 while input is "sub" -> opens sub2 (not sub).
	a.openFolder()
	waitPicker(t, a)
	a.enterOpenDirectory(a.modal, projA)
	waitPicker(t, a)
	openInput(a, "sub")
	a.draw()
	click(a, a.modalRect.X+6, a.modal.ListY+idxSub2)
	if a.modal == nil || !strings.Contains(a.modal.Title, "Trust folder sub2") {
		t.Fatalf("mouse click on sub2 opened wrong folder: %+v", a.modal)
	}
	a.key(tcell.NewEventKey(tcell.KeyEsc, "", 0))

	// 3. Ctrl+O: type "sub", select "sub2", Ctrl+Enter -> opens sub2 (not sub).
	a.fileOpen()
	waitPicker(t, a)
	a.enterOpenDirectory(a.modal, projA)
	waitPicker(t, a)
	openInput(a, "sub")
	idxSub2, idxFile := -1, -1
	for i, it := range a.modal.Visible {
		if it.Label == "sub2" {
			idxSub2 = i
		}
		if it.Label == "sub.txt" {
			idxFile = i
		}
	}
	if idxSub2 < 0 || idxFile < 0 {
		t.Fatalf("expected sub2 and sub.txt in Ctrl+O list: %+v", a.modal.Visible)
	}
	a.modal.Selected = idxSub2
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", tcell.ModCtrl))
	if a.modal == nil || !strings.Contains(a.modal.Title, "Trust folder sub2") {
		t.Fatalf("Ctrl+O Ctrl+Enter on sub2 opened wrong folder: %+v", a.modal)
	}
	a.key(tcell.NewEventKey(tcell.KeyEsc, "", 0))

	// 4. Ctrl+O: type "sub", select file "sub.txt", Ctrl+Enter -> opens sub.txt in split (not folder sub).
	a.fileOpen()
	waitPicker(t, a)
	a.enterOpenDirectory(a.modal, projA)
	waitPicker(t, a)
	openInput(a, "sub")
	a.modal.Selected = idxFile
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", tcell.ModCtrl))
	if a.modal != nil || !a.split || canonicalFolderPath(a.view().Doc.Path) != canonicalFolderPath(subFile) {
		t.Fatalf("Ctrl+O Ctrl+Enter on sub.txt failed to open split file: modal=%+v split=%v path=%q", a.modal, a.split, a.view().Doc.Path)
	}
}

func TestReadOnlyPolishSaveErrorsGitCommitNewFileAndNarrowBadge(t *testing.T) {
	parent := t.TempDir()
	projA := filepath.Join(parent, "projA")
	projB := filepath.Join(parent, "projB")
	writeOpenFixture(t, filepath.Join(projA, "a.txt"), "a\n")
	writeOpenFixture(t, filepath.Join(projB, "b.txt"), "b\n")

	a, mt := testAppAt(t, projA, "")
	// Point cfg.FilePath to an existing directory so SaveTrustedFolders returns an error.
	badCfgDir := t.TempDir()
	a.cfg.FilePath = badCfgDir

	if err := a.openWorkspaceFolder(projB); err != nil {
		t.Fatal(err)
	}
	a.modal.Selected = 0 // Trust & Edit
	a.modalAccept()
	if !strings.Contains(a.message, "session trust only") {
		t.Fatalf("trust save failure notice was overwritten: %q", a.message)
	}

	// Switch to Read-Only and verify Git commit click/commit, Ctrl+O non-existent file, and narrow READ-ONLY badge.
	a.setReadOnly(true)
	a.gitMessageRect = rect{X: 2, Y: 5, W: 20, H: 3}
	a.gitMessageMouse(4, 6, true)
	if a.focus == "gitMessage" {
		t.Fatal("Read-Only mode allowed focusing Git commit message box via mouse")
	}
	a.message = ""
	a.commit()
	if !strings.Contains(a.message, "Read-Only") {
		t.Fatalf("commit() in Read-Only mode returned wrong notice: %q", a.message)
	}

	// Ctrl+O in Read-Only must not synthesize "New file: ..." or create an unsaved buffer.
	a.fileOpen()
	waitPicker(t, a)
	openInput(a, "does-not-exist.txt")
	if len(a.modal.Visible) != 0 {
		t.Fatalf("Read-Only Ctrl+O offered New file item: %+v", a.modal.Visible)
	}
	a.modalAccept()
	if a.modal == nil {
		t.Fatal("Read-Only Ctrl+O closed and created a non-existent file")
	}
	a.key(tcell.NewEventKey(tcell.KeyEsc, "", 0))

	// Narrow 80-col terminal + long branch name must still display clickable READ-ONLY badge.
	mt.SetSize(vt.Coord{X: 80, Y: 24})
	a.screen.Sync()
	a.git.Branch = "feat/very-long-branch-name-that-would-otherwise-overflow-status-bar"
	a.draw()
	statusLine := trustModalScreenRow(a, 23)
	if !strings.Contains(statusLine, "READ-ONLY") {
		t.Fatalf("READ-ONLY badge hidden on narrow terminal with long branch: %q", statusLine)
	}
	foundBadge := false
	for _, b := range a.buttons {
		if b.Command == "workspace.trust" {
			foundBadge = true
			break
		}
	}
	if !foundBadge {
		t.Fatal("READ-ONLY status button missing on narrow terminal")
	}
}
