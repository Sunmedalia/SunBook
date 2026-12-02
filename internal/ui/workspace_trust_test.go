package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v3"
	"github.com/gdamore/tcell/v3/vt"
	"sunbook/internal/config"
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
	click(a, a.modal.Open.UpRect.X+1, a.modal.Open.UpRect.Y)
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
	if canonicalFolderPath(a.modal.Open.Dir) != projBCanon {
		t.Fatalf("did not browse into projB: got %q, want %q", a.modal.Open.Dir, projBCanon)
	}

	// Click the [Open Folder] button in the Open navigation bar.
	if a.modal.Open.FolderRect.W == 0 {
		t.Fatal("Open Folder button not rendered in Open navigation bar")
	}
	click(a, a.modal.Open.FolderRect.X+1, a.modal.Open.FolderRect.Y)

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
	a.view().Doc.Buffer = a.view().Doc.Buffer // discard dirty before switch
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
	if a.modal == nil || a.modal.Title != "Open Folder" || !a.modal.Open.FolderOnly {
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
	if canonicalFolderPath(a.modal.Open.Dir) != canonicalFolderPath(projB) {
		t.Fatalf("Tab did not browse into projB: %q", a.modal.Open.Dir)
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
	s := a.modal.Open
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
