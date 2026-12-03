package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/config"
	"sunbook/internal/text"
)

func TestSettingsSwitchIconsPersistsAndPreservesEditorState(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(a.cfg.FilePath, []byte(`{"tabSize":2,"theme":{"name":"nord"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	a.typeInput("draft 👩‍💻")
	doc, head := a.view().Doc, a.view().Head()
	clickCommand(t, a, "app.settings")
	if a.modal == nil || a.modal.Title != "Settings" {
		t.Fatal("activity gear did not open Settings")
	}
	a.modal.Selected = 1
	a.modalAccept()
	if a.modal == nil || a.modal.Title != "File Icon Theme" {
		t.Fatal("Settings did not open file icons")
	}
	// File Icon Theme choices: 0=Auto, 1=Nerd Font, 2=Expressive, 3=Classic.
	a.key(tcell.NewEventKey(tcell.KeyDown, "", 0))
	a.key(tcell.NewEventKey(tcell.KeyDown, "", 0))
	a.key(tcell.NewEventKey(tcell.KeyDown, "", 0))
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	if a.cfg.FileIcons != "classic" || a.modal != nil {
		t.Fatal("Classic selection did not apply", a.cfg.FileIcons)
	}
	cfg, err := config.Load(a.cfg.FilePath)
	if err != nil || cfg.FileIcons != "classic" || cfg.ActivityIcons != a.cfg.ActivityIcons || cfg.Theme.Name != "nord" || cfg.TabSize != 2 {
		t.Fatal("icon settings did not persist or overwrote theme/editor settings", cfg, err)
	}
	if mark, _ := a.fileIcon("main.py", false, false); mark != "Py" {
		t.Fatal("Classic no longer contains the original Python icon", mark)
	}
	clickCommand(t, a, "app.settings")
	a.modal.Selected = 2
	a.modalAccept()
	// Button & Sidebar Icons choices: 0=Auto, 1=Nerd Font, 2=Unicode, 3=ASCII.
	a.key(tcell.NewEventKey(tcell.KeyDown, "", 0))
	a.key(tcell.NewEventKey(tcell.KeyDown, "", 0))
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	cfg, err = config.Load(a.cfg.FilePath)
	if err != nil || cfg.FileIcons != "classic" || cfg.ActivityIcons != "unicode" || a.actionIcon("app.settings", "Settings") != "⚙" {
		t.Fatal("action icons cannot be saved independently", cfg, err)
	}
	a.execute("view.fileIcons")
	// Currently selected is 3 (Classic); move up once to 2 (Expressive).
	a.key(tcell.NewEventKey(tcell.KeyUp, "", 0))
	a.modalAccept()
	if a.cfg.FileIcons != "expressive" || a.cfg.ActivityIcons != "unicode" {
		t.Fatal("changing file icons changed button icons", a.cfg.FileIcons, a.cfg.ActivityIcons)
	}
	if a.view().Doc != doc || a.view().Head() != head || doc.Buffer.String() != "draft 👩‍💻" || !doc.Dirty() {
		t.Fatal("switching icon settings changed the editor")
	}
	a.execute("view.fileIcons")
	a.key(tcell.NewEventKey(tcell.KeyDown, "", 0))
	a.key(tcell.NewEventKey(tcell.KeyEsc, "", 0))
	if a.cfg.FileIcons != "expressive" {
		t.Fatal("cancelling icon picker applied an unconfirmed selection")
	}
}

func TestSettingsThemeEntryShowsCurrentThemeAndPersistsSelection(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = filepath.Join(t.TempDir(), "config.json")
	a.typeInput("keep my draft")
	doc := a.view().Doc
	clickCommand(t, a, "app.settings")
	if a.modal.Visible[0].Label != "Theme…" || a.modal.Visible[0].Detail != "SunBook" {
		t.Fatal("Settings must expose the current theme as its first entry", a.modal.Visible)
	}
	a.key(tcell.NewEventKey(tcell.KeyEnter, "", 0))
	if a.modal == nil || a.modal.Title != "Color Theme" {
		t.Fatal("Theme in Settings did not open the theme picker")
	}
	a.paste("GitHub Light")
	a.modalAccept()
	cfg, err := config.Load(a.cfg.FilePath)
	if err != nil || cfg.Theme.Name != "github-light" || a.view().Doc != doc || doc.Buffer.String() != "keep my draft" {
		t.Fatal("Settings did not save the chosen theme or changed the document", err)
	}
	clickCommand(t, a, "app.settings")
	if a.modal.Visible[0].Detail != "GitHub Light" {
		t.Fatal("Settings did not refresh the current theme name")
	}
	a.modalAccept()
	for _, name := range []string{"Auto", "Terminal Default"} {
		found := false
		for _, choice := range a.modal.Visible {
			if strings.HasPrefix(choice.Label, name) {
				found = true
			}
		}
		if !found {
			t.Fatal("Settings theme picker is missing a terminal theme", name)
		}
	}
}

func TestFileIconThemesKeepOriginalAndRenderDistinctMeasuredMascots(t *testing.T) {
	a, _ := testApp(t)
	cases := []struct{ path, classic, expressive, nerd string }{
		{"main.PY", "Py", "🐍", "\ue73c"}, {"stub.pyi", "Py", "🐍", "\ue73c"}, {"main.rs", "Rs", "🦀", "\ue7a8"},
		{"app.go", "Go", "🐹", "\ue627"}, {"App.java", "Jav", "☕", "\ue738"}, {"app.rb", "Rb", "💎", "\ue739"},
		{"app.php", "PHP", "🐘", "\ue73d"}, {"App.swift", "Sw", "🐦", "\ue755"}, {"Dockerfile", "Dkr", "🐳", "\uf308"},
		{"Cargo.toml", "Tom", "🦀", "\ue7a8"}, {"pyproject.toml", "Tom", "🐍", "\ue73c"},
		{"README.md", "Md", "📖", "\uf02d"}, {"package.json", "{}", "📦", "\ue71e"}, {"package-lock.json", "{}", "🔒", "\uf023"},
		{"index.ts", "TS", "🔷", "\ue628"}, {"index.tsx", "TSX", "🌊", "\ue628"}, {"types.d.ts", "dTS", "📐", "\ue628"},
		{"data.sqlite", "DB", "💾", "\uf1c0"}, {"report.csv", "CSV", "📊", "\uf1c3"}, {"unknown.bin", "▤", "📄", "\uf15b"},
	}
	for _, tc := range cases {
		for _, theme := range []string{"classic", "expressive", "nerd"} {
			a.cfg.FileIcons = theme
			mark, _ := a.fileIcon(tc.path, false, false)
			want := tc.classic
			if theme == "expressive" {
				want = tc.expressive
			} else if theme == "nerd" {
				want = tc.nerd
			}
			wantSpan := text.Width(mark, 4) + 1
			if theme == "nerd" {
				wantSpan = 3
			}
			if mark != want || a.fileIconSpan(tc.path, false, false) != wantSpan || text.Width(mark, 4) > fileIconWidth-1 {
				t.Fatal("icon theme lost a file mapping or overlaps its filename", tc.path, theme, mark, want)
			}
		}
	}
	for _, mark := range expressiveLanguageMarks {
		if strings.ContainsRune(mark, '\ufe0f') || text.Width(mark, 4) != 2 {
			t.Fatal("expressive language icon must be pure width-2 without FE0F", mark)
		}
	}
}

func TestIconSettingsSaveFailureStillAppliesForSession(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(a.cfg.FilePath, []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	a.chooseFileIcons()
	a.modal.Selected = 3
	a.modalAccept()
	if a.cfg.FileIcons != "classic" || !strings.Contains(a.message, "could not save") {
		t.Fatal("save failure lost the chosen icons or did not report persistence failure")
	}
	data, _ := os.ReadFile(a.cfg.FilePath)
	if string(data) != "invalid" {
		t.Fatal("icon picker overwrote an invalid config")
	}
}
