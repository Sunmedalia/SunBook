package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPopoverJSONAndValidation(t *testing.T) {
	for _, raw := range []string{
		`{"popover":{"tabs":[{"id":"a","title":"A"}]}}`,
		`{"popover":{"tabs":[{"id":"a","text":"hi"}]}}`,
		`{"popover":{"tabs":[{"title":"A","text":"hi"}]}}`,
	} {
		var res Result
		if err := json.Unmarshal([]byte(raw), &res); err == nil {
			t.Fatalf("expected invalid popover tab JSON to fail: %s", raw)
		}
	}

	valid := &Popover{
		Anchor:         "statusBar",
		Title:          "System Monitor",
		Subtitle:       "local · 10:00:00",
		Width:          62,
		MaxHeight:      21,
		RefreshSeconds: 2,
		ActiveTab:      "overview",
		Tabs: []PopoverTab{
			{ID: "overview", Title: "Overview", Kind: "markdown", Text: "| Metric | Usage |\n| --- | ---: |\n| CPU | 10% |"},
			{ID: "top", Title: "Top 3", Kind: "markdown", Text: "### Top 3 CPU"},
		},
	}
	if err := validatePopoverResult(valid); err != nil {
		t.Fatalf("expected valid popover, got %v", err)
	}

	cases := []struct {
		name string
		pop  *Popover
	}{
		{"bad-anchor", &Popover{Anchor: "center", Text: "hi"}},
		{"title-control", &Popover{Title: "bad\ntitle", Text: "hi"}},
		{"subtitle-control", &Popover{Subtitle: "bad\x1bsub", Text: "hi"}},
		{"width-range", &Popover{Width: 121, Text: "hi"}},
		{"height-range", &Popover{MaxHeight: 61, Text: "hi"}},
		{"refresh-range", &Popover{RefreshSeconds: 301, Text: "hi"}},
		{"duplicate-tab-id", &Popover{Tabs: []PopoverTab{{ID: "a", Title: "A", Text: "1"}, {ID: "a", Title: "B", Text: "2"}}}},
		{"empty-tab-title", &Popover{Tabs: []PopoverTab{{ID: "a", Title: "  ", Text: "1"}}}},
		{"bad-tab-kind", &Popover{Tabs: []PopoverTab{{ID: "a", Title: "A", Kind: "html", Text: "1"}}}},
		{"nul-tab-text", &Popover{Tabs: []PopoverTab{{ID: "a", Title: "A", Text: "a\x00b"}}}},
		{"unknown-active-tab", &Popover{Tabs: []PopoverTab{{ID: "a", Title: "A", Text: "1"}}, ActiveTab: "other"}},
		{"active-tab-without-tabs", &Popover{Text: "hi", ActiveTab: "a"}},
		{"too-many-tabs", func() *Popover {
			tabs := make([]PopoverTab, MaxPopoverTabs+1)
			for i := range tabs {
				tabs[i] = PopoverTab{ID: string(rune('a' + i)), Title: "T", Text: "x"}
			}
			return &Popover{Tabs: tabs}
		}()},
		{"oversize-text", &Popover{Text: strings.Repeat("x", MaxPopoverTextBytes+1)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := validatePopoverResult(tc.pop); err == nil {
				t.Fatalf("case %s unexpectedly accepted", tc.name)
			}
		})
	}
}

func TestInvokePopoverRefreshValidationAndBusySkipping(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed")
	}
	dir := filepath.Join(t.TempDir(), "pop-worker")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	sdkBytes, err := os.ReadFile("../../sdk/python/sunbook_plugin.py")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sunbook_plugin.py"), sdkBytes, 0600); err != nil {
		t.Fatal(err)
	}
	script := `import time
from sunbook_plugin import Plugin

count = 0
p = None

def details(doc):
    global count
    count += 1
    mode = p.settings.get("mode", "ok")
    if mode == "preview":
        return {"preview": {"kind": "markdown", "mode": "static", "text": "# no"}}
    return {
        "popover": {
            "anchor": "statusBar",
            "title": "Monitor",
            "refreshSeconds": 2,
            "tabs": [
                {"id": "overview", "title": "Overview", "kind": "markdown", "text": f"Tick #{count}"},
                {"id": "top", "title": "Top 3", "kind": "markdown", "text": "Top processes"},
            ],
        },
        "statusBar": {"text": f"CPU {count}%"},
    }

def slow(doc):
    time.sleep(0.4)
    return {"message": "slow done"}

p = Plugin({"details": details, "slow": slow})
p.run()
`
	if err := os.WriteFile(filepath.Join(dir, "main.py"), []byte(script), 0600); err != nil {
		t.Fatal(err)
	}
	manifest := Manifest{
		ID:         "pop-worker",
		Name:       "Pop Worker",
		Version:    "1.0.0",
		APIVersion: 1,
		Command:    []string{python, "-B", "main.py"},
		Commands: []Command{
			{ID: "details", Title: "Details"},
			{ID: "slow", Title: "Slow"},
		},
		Settings: []Setting{{ID: "mode", Title: "Mode", Type: "string", Default: "ok"}},
	}
	raw, _ := json.Marshal(manifest)
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	entry, err := ReadManifest(dir)
	if err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(context.Background(), filepath.Dir(dir))
	defer mgr.Close()
	enable(t, mgr, entry)

	for {
		select {
		case <-mgr.Changes:
		default:
			goto drained
		}
	}
drained:

	res, err := mgr.InvokePopoverRefreshWithContext(context.Background(), "pop-worker", Invocation{Command: "details"})
	if err != nil {
		t.Fatalf("InvokePopoverRefreshWithContext failed: %v", err)
	}
	if res.Popover == nil || len(res.Popover.Tabs) != 2 || res.Popover.Tabs[0].Text != "Tick #1" || res.StatusBar == nil {
		t.Fatalf("unexpected popover refresh result: %+v", res)
	}
	// Quiet refresh must not flip Ready -> Busy -> Ready.
	select {
	case <-mgr.Changes:
		t.Fatal("popover refresh unexpectedly emitted state change notification")
	case <-time.After(50 * time.Millisecond):
	}

	// Returning preview during popover refresh must fail as application error without crashing worker.
	if _, err := mgr.InvokePopoverRefreshWithContext(context.Background(), "pop-worker", Invocation{
		Command:  "details",
		Settings: map[string]any{"mode": "preview"},
	}); err == nil {
		t.Fatal("expected preview response during popover refresh to be rejected")
	}

	// Foreground slow command makes worker Busy -> popover refresh skips immediately with ErrPluginBusy.
	doneSlow := make(chan error, 1)
	go func() {
		_, e := mgr.Invoke(context.Background(), "pop-worker", Invocation{Command: "slow"})
		doneSlow <- e
	}()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		snap := mgr.Snapshot()
		if len(snap) == 1 && snap[0].State == Busy {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if _, err := mgr.InvokePopoverRefreshWithContext(context.Background(), "pop-worker", Invocation{Command: "details"}); !errors.Is(err, ErrPluginBusy) {
		t.Fatalf("expected ErrPluginBusy during slow command, got %v", err)
	}
	if err := <-doneSlow; err != nil {
		t.Fatalf("slow command failed: %v", err)
	}
}
