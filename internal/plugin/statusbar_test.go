package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"
	"time"
)

func TestManifestStatusBarValidation(t *testing.T) {
	writeManifest := func(t *testing.T, id string, m Manifest) (Entry, error) {
		t.Helper()
		dir := filepath.Join(t.TempDir(), id)
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "plugin.json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
		return ReadManifest(dir)
	}

	valid := Manifest{
		ID:         "sb-ok",
		Name:       "Status Bar OK",
		Version:    "1.0.0",
		APIVersion: 1,
		Command:    []string{"/bin/true"},
		Commands: []Command{
			{ID: "poll", Title: "Poll"},
			{ID: "open", Title: "Open"},
		},
		StatusBar: []StatusBarItem{
			{ID: "cpu", Command: "poll", OnClick: "open", IntervalSeconds: 2, Placeholder: "CPU …", Priority: 10},
			{ID: "mem", Command: "poll", IntervalSeconds: 5, Priority: -5},
		},
	}
	entry, err := writeManifest(t, "sb-ok", valid)
	if err != nil {
		t.Fatalf("expected valid statusBar manifest, got %v", err)
	}
	if !entry.Manifest.IsStatusBarCommand("poll") || entry.Manifest.IsStatusBarCommand("open") {
		t.Fatalf("unexpected IsStatusBarCommand results")
	}
	if entry.Manifest.StatusBar[0].EffectiveInterval() != 2*time.Second {
		t.Fatalf("unexpected effective interval: %v", entry.Manifest.StatusBar[0].EffectiveInterval())
	}

	cases := []struct {
		name string
		sb   []StatusBarItem
		cmds []Command
		sets []Setting
		stc  string
	}{
		{
			name: "too-many-items",
			sb: []StatusBarItem{
				{ID: "a", Command: "poll"},
				{ID: "b", Command: "poll"},
				{ID: "c", Command: "poll"},
			},
		},
		{
			name: "duplicate-id",
			sb: []StatusBarItem{
				{ID: "dup", Command: "poll"},
				{ID: "dup", Command: "poll"},
			},
		},
		{
			name: "invalid-id",
			sb:   []StatusBarItem{{ID: "Bad/ID", Command: "poll"}},
		},
		{
			name: "undeclared-command",
			sb:   []StatusBarItem{{ID: "a", Command: "missing"}},
		},
		{
			name: "undeclared-onclick",
			sb:   []StatusBarItem{{ID: "a", Command: "poll", OnClick: "missing"}},
		},
		{
			name: "command-is-settings-test",
			cmds: []Command{{ID: "poll", Title: "Poll"}, {ID: "diag", Title: "Diag", SettingsTest: true}},
			sets: []Setting{{ID: "k", Title: "K", Type: "string", Default: ""}},
			sb:   []StatusBarItem{{ID: "a", Command: "diag"}},
		},
		{
			name: "onclick-is-settings-test-command",
			cmds: []Command{{ID: "poll", Title: "Poll"}, {ID: "diag", Title: "Diag"}},
			sets: []Setting{{ID: "k", Title: "K", Type: "string", Default: ""}},
			stc:  "diag",
			sb:   []StatusBarItem{{ID: "a", Command: "poll", OnClick: "diag"}},
		},
		{
			name: "interval-negative",
			sb:   []StatusBarItem{{ID: "a", Command: "poll", IntervalSeconds: -1}},
		},
		{
			name: "interval-too-large",
			sb:   []StatusBarItem{{ID: "a", Command: "poll", IntervalSeconds: 301}},
		},
		{
			name: "priority-out-of-range",
			sb:   []StatusBarItem{{ID: "a", Command: "poll", Priority: 101}},
		},
		{
			name: "placeholder-control-char",
			sb:   []StatusBarItem{{ID: "a", Command: "poll", Placeholder: "CPU\n10%"}},
		},
		{
			name: "placeholder-zero-width-cf",
			sb:   []StatusBarItem{{ID: "a", Command: "poll", Placeholder: "CPU\u200b10%"}},
		},
		{
			name: "placeholder-too-wide",
			sb:   []StatusBarItem{{ID: "a", Command: "poll", Placeholder: strings.Repeat("x", 41)}},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cmds := tc.cmds
			if len(cmds) == 0 {
				cmds = []Command{{ID: "poll", Title: "Poll"}, {ID: "open", Title: "Open"}}
			}
			m := Manifest{
				ID:                  "sb-bad",
				Name:                "Bad",
				Version:             "1.0.0",
				APIVersion:          1,
				Command:             []string{"/bin/true"},
				Commands:            cmds,
				Settings:            tc.sets,
				SettingsTestCommand: tc.stc,
				StatusBar:           tc.sb,
			}
			if _, err := writeManifest(t, "sb-bad", m); err == nil {
				t.Fatalf("case %s unexpectedly accepted", tc.name)
			}
		})
	}
}

func TestInvokeStatusBarIsolationValidationAndBusySkipping(t *testing.T) {
	python := requirePython3Executable(t)
	dir := filepath.Join(t.TempDir(), "sb-worker")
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

p = None

def poll(doc):
    assert doc is None, "statusBar poll must not receive document"
    assert not p.terminals, "statusBar poll must not receive terminals"
    mode = p.settings.get("mode", "ok")
    if mode == "edits":
        return {"edits": [{"start": 0, "end": 0, "text": "bad"}]}
    if mode == "preview":
        return {"preview": {"kind": "markdown", "mode": "static", "text": "# no"}}
    if mode == "bad-tone":
        return {"statusBar": {"text": "CPU 1%", "tone": "bogus"}}
    if mode == "slow-poll":
        time.sleep(0.45)
        return {"statusBar": {"text": "CPU 15% · MEM 50%", "tone": "normal"}}
    return {
        "statusBar": {
            "text": "CPU 12% · MEM 48%",
            "shortText": "C:12% M:48%",
            "tooltip": "Detailed tooltip",
            "tone": "success",
            "intervalSeconds": 3,
        }
    }

def slow(doc):
    time.sleep(0.45)
    return {"message": "slow done"}

p = Plugin({"poll": poll, "slow": slow})
p.run()
`
	if err := os.WriteFile(filepath.Join(dir, "main.py"), []byte(script), 0600); err != nil {
		t.Fatal(err)
	}
	manifest := Manifest{
		ID:          "sb-worker",
		Name:        "SB Worker",
		Version:     "1.0.0",
		APIVersion:  1,
		Command:     []string{python, "-B", "main.py"},
		Permissions: []string{ReadDocument, EditDocument},
		Commands: []Command{
			{ID: "poll", Title: "Poll"},
			{ID: "slow", Title: "Slow"},
		},
		StatusBar: []StatusBarItem{{ID: "usage", Command: "poll", IntervalSeconds: 2}},
		Settings:  []Setting{{ID: "mode", Title: "Mode", Type: "string", Default: "ok"}},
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

	// Drain initial change notification before polling.
	for {
		select {
		case <-mgr.Changes:
		default:
			goto drained
		}
	}
drained:

	res, err := mgr.InvokeStatusBar(context.Background(), "sb-worker", "poll", map[string]any{"mode": "ok"})
	if err != nil {
		t.Fatalf("InvokeStatusBar failed: %v", err)
	}
	if res.StatusBar == nil || res.StatusBar.Text != "CPU 12% · MEM 48%" || res.StatusBar.ShortText != "C:12% M:48%" || res.StatusBar.Tone != "success" || res.StatusBar.IntervalSeconds != 3 {
		t.Fatalf("unexpected status bar result: %+v", res.StatusBar)
	}
	// Status bar poll must NOT flip plugin state Ready -> Busy -> Ready.
	select {
	case <-mgr.Changes:
		t.Fatal("status bar poll unexpectedly emitted a state change notification")
	case <-time.After(50 * time.Millisecond):
	}

	// Undeclared statusBar command must be rejected.
	if _, err := mgr.InvokeStatusBar(context.Background(), "sb-worker", "slow", nil); err == nil {
		t.Fatal("expected undeclared statusBar command to be rejected")
	}

	// Poll returning edits or preview must be rejected as an application error without crashing the worker.
	for _, badMode := range []string{"edits", "preview"} {
		if _, err := mgr.InvokeStatusBar(context.Background(), "sb-worker", "poll", map[string]any{"mode": badMode}); err == nil {
			t.Fatalf("mode %s unexpectedly succeeded", badMode)
		}
	}
	// Worker must still be Ready and healthy after application errors.
	if res, err := mgr.InvokeStatusBar(context.Background(), "sb-worker", "poll", map[string]any{"mode": "ok"}); err != nil || res.StatusBar == nil {
		t.Fatalf("worker did not remain healthy after RPCError: res=%+v err=%v", res, err)
	}

	// When an explicit command makes the plugin Busy, InvokeStatusBar must skip immediately with ErrPluginBusy.
	doneSlow := make(chan error, 1)
	go func() {
		_, e := mgr.Invoke(context.Background(), "sb-worker", Invocation{Command: "slow"})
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
	if _, err := mgr.InvokeStatusBar(context.Background(), "sb-worker", "poll", map[string]any{"mode": "ok"}); !errors.Is(err, ErrPluginBusy) {
		t.Fatalf("expected ErrPluginBusy during active user command, got %v", err)
	}
	if err := <-doneSlow; err != nil {
		t.Fatalf("slow command failed: %v", err)
	}

	// Drain Ready notification from slow foreground command.
	for {
		select {
		case <-mgr.Changes:
		default:
			goto drainedAfterSlow
		}
	}
drainedAfterSlow:

	// Concurrent second background status bar poll while the first background poll
	// is already executing must return ErrPluginBusy immediately (not queue) while
	// keeping the plugin silently in Ready state.
	firstDone := make(chan error, 1)
	go func() {
		r, e := mgr.InvokeStatusBar(context.Background(), "sb-worker", "poll", map[string]any{"mode": "slow-poll"})
		if e == nil && (r.StatusBar == nil || r.StatusBar.Text != "CPU 15% · MEM 50%") {
			e = errors.New("unexpected first poll result")
		}
		firstDone <- e
	}()
	time.Sleep(80 * time.Millisecond)

	if snap := mgr.Snapshot(); len(snap) != 1 || snap[0].State != Ready {
		t.Fatalf("expected plugin to remain silently Ready during background poll, got %+v", snap)
	}
	select {
	case <-mgr.Changes:
		t.Fatal("background poll unexpectedly emitted state change notification")
	default:
	}

	start := time.Now()
	_, secondErr := mgr.InvokeStatusBar(context.Background(), "sb-worker", "poll", map[string]any{"mode": "ok"})
	elapsed := time.Since(start)
	if !errors.Is(secondErr, ErrPluginBusy) {
		t.Fatalf("expected concurrent status bar poll to return ErrPluginBusy, got %v", secondErr)
	}
	if elapsed > 100*time.Millisecond {
		t.Fatalf("concurrent status bar poll waited %v instead of failing fast with ErrPluginBusy", elapsed)
	}
	if err := <-firstDone; err != nil {
		t.Fatalf("first slow background poll failed: %v", err)
	}
	// Immediately after the first poll returns, a sequential poll must succeed.
	if res, err := mgr.InvokeStatusBar(context.Background(), "sb-worker", "poll", map[string]any{"mode": "ok"}); err != nil || res.StatusBar == nil {
		t.Fatalf("sequential poll after completion failed: res=%+v err=%v", res, err)
	}
}

func TestSystemMonitorExampleRunsInsidePlatformSandbox(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("examples/system-monitor Python script uses POSIX os.statvfs; native Go plugins/system-monitor is tested on Windows")
	}
	requirePython3CommandName(t)
	src, err := filepath.Abs("../../examples/system-monitor")
	if err != nil {
		t.Fatal(err)
	}
	if err := Check(context.Background(), src); err != nil {
		t.Fatalf("Check(examples/system-monitor) failed: %v", err)
	}
	mgr := NewManager(context.Background(), filepath.Join(t.TempDir(), "plugins"))
	defer mgr.Close()
	id, err := mgr.Install(src)
	if err != nil {
		t.Fatalf("Install failed: %v", err)
	}
	entry, err := ReadManifest(filepath.Join(mgr.Directory, id))
	if err != nil {
		t.Fatal(err)
	}
	if len(entry.Manifest.Permissions) != 1 || !entry.Manifest.Allows(SystemMetrics) {
		t.Fatalf("system-monitor should declare only system.metrics permission, got %v", entry.Manifest.Permissions)
	}
	enable(t, mgr, entry)

	res, err := mgr.InvokeStatusBar(context.Background(), id, "status-bar", nil)
	if err != nil {
		t.Fatalf("sandboxed status-bar failed: %v", err)
	}
	if res.StatusBar == nil || !strings.Contains(res.StatusBar.Text, "CPU ") || !strings.Contains(res.StatusBar.Text, "MEM ") || !strings.Contains(res.StatusBar.Text, "DISK ") {
		t.Fatalf("unexpected sandboxed status bar text: %+v", res.StatusBar)
	}

	dash, err := mgr.Invoke(context.Background(), id, Invocation{Command: "dashboard"})
	if err != nil {
		t.Fatalf("sandboxed dashboard failed: %v", err)
	}
	if dash.Popover == nil || len(dash.Popover.Tabs) != 2 || dash.Popover.Tabs[0].ID != "overview" || dash.Popover.Tabs[1].ID != "top" {
		t.Fatalf("unexpected dashboard popover output: %+v", dash.Popover)
	}
	if !strings.Contains(dash.Popover.Tabs[0].Text, "**CPU**") || !strings.Contains(dash.Popover.Tabs[0].Text, "**Memory**") || !strings.Contains(dash.Popover.Tabs[0].Text, "**Disk**") {
		t.Fatalf("unexpected overview tab output:\n%s", dash.Popover.Tabs[0].Text)
	}
	if !strings.Contains(dash.Popover.Tabs[1].Text, "### Top 3 CPU") || !strings.Contains(dash.Popover.Tabs[1].Text, "### Top 3 Memory") {
		t.Fatalf("unexpected top 3 tab output:\n%s", dash.Popover.Tabs[1].Text)
	}
}
