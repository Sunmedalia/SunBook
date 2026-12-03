package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/config"
)

type mouseRecordingScreen struct {
	tcell.Screen
	enabled  int
	disabled int
}

func (s *mouseRecordingScreen) EnableMouse(flags ...tcell.MouseFlags) {
	s.enabled++
	s.Screen.EnableMouse(flags...)
}

func (s *mouseRecordingScreen) DisableMouse() {
	s.disabled++
	s.Screen.DisableMouse()
}

func TestMouseCaptureSettingTogglesPersistsAndShowsStatus(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(a.cfg.FilePath, []byte(`{"tabSize":2}`), 0600); err != nil {
		t.Fatal(err)
	}
	rec := &mouseRecordingScreen{Screen: a.screen}
	a.screen = rec
	if !a.cfg.MouseCapture {
		t.Fatal("mouse capture must default to on")
	}

	a.settings()
	found := false
	for i, it := range a.modal.Items {
		if it.Label == "Mouse Capture" {
			if it.Detail != "On" {
				t.Fatalf("Settings shows %q for default mouse capture", it.Detail)
			}
			a.modal.Selected = i
			found = true
		}
	}
	if !found {
		t.Fatal("Settings has no Mouse Capture entry")
	}
	a.modalAccept()
	if a.cfg.MouseCapture || rec.disabled != 1 {
		t.Fatalf("Settings did not turn mouse capture off: capture=%v disabled=%d", a.cfg.MouseCapture, rec.disabled)
	}
	if !strings.Contains(a.message, "alt+m") {
		t.Fatalf("notice should say how to turn capture back on, got %q", a.message)
	}
	cfg, err := config.Load(a.cfg.FilePath)
	if err != nil || cfg.MouseCapture || cfg.TabSize != 2 {
		t.Fatal("mouse capture did not persist or overwrote other settings", cfg.MouseCapture, cfg.TabSize, err)
	}
	a.draw()
	if !strings.Contains(statusBarRowText(a), "MOUSE OFF") {
		t.Fatal("status bar does not show that mouse capture is off")
	}

	// The shortcut must work even while the terminal has focus, because the
	// mouse can no longer be used to leave it.
	a.focus = "terminal"
	a.key(tcell.NewEventKey(tcell.KeyRune, "m", tcell.ModAlt))
	if !a.cfg.MouseCapture || rec.enabled != 1 {
		t.Fatalf("Alt+M did not re-enable mouse capture from the terminal: capture=%v enabled=%d", a.cfg.MouseCapture, rec.enabled)
	}
	cfg, _ = config.Load(a.cfg.FilePath)
	if !cfg.MouseCapture {
		t.Fatal("re-enabled mouse capture did not persist")
	}
}

func TestMouseCaptureOffIsAppliedOnStartup(t *testing.T) {
	data := []byte(`{"mouseCapture": false}`)
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil || cfg.MouseCapture {
		t.Fatal("mouseCapture=false not loaded", err)
	}
	a, _ := testApp(t)
	a.cfg.MouseCapture = cfg.MouseCapture
	rec := &mouseRecordingScreen{Screen: a.screen}
	a.screen = rec
	a.applyMouseCapture()
	if rec.disabled != 1 || rec.enabled != 0 {
		t.Fatalf("startup with capture off enabled the mouse: enabled=%d disabled=%d", rec.enabled, rec.disabled)
	}
}
