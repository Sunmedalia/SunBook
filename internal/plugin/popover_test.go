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

	"github.com/rivo/uniseg"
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

	// Verify exact 24-column boundaries (ASCII, CJK wide, fullwidth, emoji, VS16/VS15, RI flags, skin tones, combining marks).
	for _, tc := range []struct {
		name  string
		title string
	}{
		{"ascii-24", strings.Repeat("a", 24)},
		{"cjk-12-24cols", "系统监控概览详情指标面板"},
		{"fullwidth-12-24cols", "ＡＢＣＤＥＦＧＨＩＪＫＬ"},
		{"emoji-12-24cols", strings.Repeat("🔥", 12)},
		{"vs16-heart-12-24cols", strings.Repeat("❤️", 12)},
		{"vs15-heart-13-13cols", strings.Repeat("❤\ufe0e", 13)},
		{"vs16-sun-12-24cols", strings.Repeat("☀️", 12)},
		{"vs15-fire-12-12cols", strings.Repeat("🔥\ufe0e", 12)},
		{"flag-12-24cols", strings.Repeat("🇺🇸", 12)},
		{"skintone-12-24cols", strings.Repeat("👍🏽", 12)},
		{"combining-24cols", strings.Repeat("e\u0301", 24)},
	} {
		t.Run("valid-"+tc.name, func(t *testing.T) {
			pop := &Popover{Tabs: []PopoverTab{{ID: "t", Title: tc.title, Text: "ok"}}}
			if err := validatePopoverResult(pop); err != nil {
				t.Fatalf("expected valid tab title %q (%s, uniseg=%d), got %v", tc.title, tc.name, uniseg.StringWidth(tc.title), err)
			}
		})
	}

	cases := []struct {
		name string
		pop  *Popover
	}{
		{"bad-anchor", &Popover{Anchor: "center", Text: "hi"}},
		{"title-control", &Popover{Title: "bad\ntitle", Text: "hi"}},
		{"title-81cols", &Popover{Title: strings.Repeat("x", 81), Text: "hi"}},
		{"subtitle-control", &Popover{Subtitle: "bad\x1bsub", Text: "hi"}},
		{"subtitle-121cols", &Popover{Subtitle: strings.Repeat("x", 121), Text: "hi"}},
		{"footer-121cols", &Popover{Footer: strings.Repeat("x", 121), Text: "hi"}},
		{"width-range", &Popover{Width: 121, Text: "hi"}},
		{"height-range", &Popover{MaxHeight: 61, Text: "hi"}},
		{"refresh-range", &Popover{RefreshSeconds: 301, Text: "hi"}},
		{"duplicate-tab-id", &Popover{Tabs: []PopoverTab{{ID: "a", Title: "A", Text: "1"}, {ID: "a", Title: "B", Text: "2"}}}},
		{"empty-tab-title", &Popover{Tabs: []PopoverTab{{ID: "a", Title: "  ", Text: "1"}}}},
		{"tab-title-ascii-25cols", &Popover{Tabs: []PopoverTab{{ID: "a", Title: strings.Repeat("a", 25), Text: "1"}}}},
		{"tab-title-cjk-25cols", &Popover{Tabs: []PopoverTab{{ID: "a", Title: "系统监控概览详情指标面板!", Text: "1"}}}},
		{"tab-title-cjk-26cols", &Popover{Tabs: []PopoverTab{{ID: "a", Title: "系统监控概览详情指标面板项", Text: "1"}}}},
		{"tab-title-fullwidth-25cols", &Popover{Tabs: []PopoverTab{{ID: "a", Title: "ＡＢＣＤＥＦＧＨＩＪＫＬa", Text: "1"}}}},
		{"tab-title-emoji-26cols", &Popover{Tabs: []PopoverTab{{ID: "a", Title: strings.Repeat("🔥", 13), Text: "1"}}}},
		{"tab-title-vs16-heart-13-26cols", &Popover{Tabs: []PopoverTab{{ID: "a", Title: strings.Repeat("❤️", 13), Text: "1"}}}},
		{"tab-title-vs16-sun-13-26cols", &Popover{Tabs: []PopoverTab{{ID: "a", Title: strings.Repeat("☀️", 13), Text: "1"}}}},
		{"tab-title-flag-12-plus-a-25cols", &Popover{Tabs: []PopoverTab{{ID: "a", Title: strings.Repeat("🇺🇸", 12) + "a", Text: "1"}}}},
		{"tab-title-skintone-13-26cols", &Popover{Tabs: []PopoverTab{{ID: "a", Title: strings.Repeat("👍🏽", 13), Text: "1"}}}},
		{"tab-title-unicode16-u0897-25cols", &Popover{Tabs: []PopoverTab{{ID: "a", Title: strings.Repeat("a", 24) + "\u0897", Text: "1"}}}},
		{"tab-title-combining-25cols", &Popover{Tabs: []PopoverTab{{ID: "a", Title: strings.Repeat("e\u0301", 25), Text: "1"}}}},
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
			err := validatePopoverResult(tc.pop)
			if err == nil {
				t.Fatalf("case %s unexpectedly accepted", tc.name)
			}
			var rpcErr *RPCError
			if !errors.As(err, &rpcErr) || rpcErr.Code != -32602 {
				t.Fatalf("case %s should return RPCError(-32602), got %T: %v", tc.name, err, err)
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

func TestPopoverValidationErrorDoesNotRestartPlugin(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed")
	}
	dir := filepath.Join(t.TempDir(), "pop-raw-invalid")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	// Raw JSON-RPC worker bypassing SDK validation to test host-side command error handling.
	script := `import json, sys

for line in sys.stdin:
    req = json.loads(line)
    rid = req.get("id")
    method = req.get("method")
    if method == "initialize":
        res = {"protocolVersion": 1}
    elif method == "ping":
        res = {}
    elif method == "execute":
        mode = (req.get("params") or {}).get("settings", {}).get("mode", "ok")
        if mode == "ascii25":
            title = "a" * 25
        elif mode == "wide25":
            title = "系统监控概览详情指标面板!"
        elif mode == "wide24":
            title = "系统监控概览详情指标面板"
        else:
            title = "a" * 24
        res = {
            "popover": {
                "anchor": "statusBar",
                "title": "Monitor",
                "tabs": [{"id": "t1", "title": title, "kind": "markdown", "text": "body"}],
            }
        }
    else:
        res = {}
    sys.stdout.write(json.dumps({"jsonrpc": "2.0", "id": rid, "result": res}) + "\n")
    sys.stdout.flush()
`
	if err := os.WriteFile(filepath.Join(dir, "main.py"), []byte(script), 0600); err != nil {
		t.Fatal(err)
	}
	manifest := Manifest{
		ID:         "pop-raw-invalid",
		Name:       "Pop Raw Invalid",
		Version:    "1.0.0",
		APIVersion: 1,
		Command:    []string{python, "-B", "main.py"},
		Commands:   []Command{{ID: "show", Title: "Show"}},
		Settings:   []Setting{{ID: "mode", Title: "Mode", Type: "string", Default: "ok"}},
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

	// Invalid 25-column ASCII and wide-char titles must return command RPCError without faulting/restarting the worker.
	for _, mode := range []string{"ascii25", "wide25"} {
		_, err := mgr.Invoke(context.Background(), "pop-raw-invalid", Invocation{
			Command:  "show",
			Settings: map[string]any{"mode": mode},
		})
		var rpcErr *RPCError
		if !errors.As(err, &rpcErr) || rpcErr.Code != -32602 {
			t.Fatalf("mode %s: expected command RPCError(-32602), got %T: %v", mode, err, err)
		}
		snap := mgr.Snapshot()
		if len(snap) != 1 || snap[0].State != Ready || snap[0].Failures != 0 {
			t.Fatalf("mode %s triggered fault/restart: %+v", mode, snap)
		}
		_, err = mgr.InvokePopoverRefreshWithContext(context.Background(), "pop-raw-invalid", Invocation{
			Command:  "show",
			Settings: map[string]any{"mode": mode},
		})
		if !errors.As(err, &rpcErr) || rpcErr.Code != -32602 {
			t.Fatalf("refresh mode %s: expected command RPCError(-32602), got %T: %v", mode, err, err)
		}
		snap = mgr.Snapshot()
		if len(snap) != 1 || snap[0].State != Ready || snap[0].Failures != 0 {
			t.Fatalf("refresh mode %s triggered fault/restart: %+v", mode, snap)
		}
	}

	// Exact 24-column ASCII and CJK wide titles succeed immediately on the same live worker.
	for _, mode := range []string{"ok", "wide24"} {
		res, err := mgr.Invoke(context.Background(), "pop-raw-invalid", Invocation{
			Command:  "show",
			Settings: map[string]any{"mode": mode},
		})
		if err != nil {
			t.Fatalf("valid mode %s failed: %v", mode, err)
		}
		if res.Popover == nil || len(res.Popover.Tabs) != 1 {
			t.Fatalf("unexpected result for mode %s: %+v", mode, res)
		}
	}
}

func TestPopoverDisplayWidthConsistencyWithPythonSDK(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not installed")
	}
	samples := []string{
		strings.Repeat("a", 24),
		strings.Repeat("a", 25),
		"系统监控概览详情指标面板",
		"系统监控概览详情指标面板!",
		"ＡＢＣＤＥＦＧＨＩＪＫＬ",
		strings.Repeat("🔥", 12),
		strings.Repeat("🔥", 13),
		strings.Repeat("❤️", 12),
		strings.Repeat("❤️", 13),
		strings.Repeat("❤\ufe0e", 13),
		strings.Repeat("☀️", 12),
		strings.Repeat("☀️", 13),
		strings.Repeat("🔥\ufe0e", 12),
		strings.Repeat("🇺🇸", 12),
		strings.Repeat("🇺🇸", 12) + "a",
		strings.Repeat("👍🏽", 12),
		strings.Repeat("👍🏽", 13),
		strings.Repeat("e\u0301", 24),
		strings.Repeat("e\u0301", 25),
		strings.Repeat("a", 24) + "\u0897",
		strings.Repeat("a", 24) + "\U00010D69",
		"\u1100\u1161\u11A8",
		"#\ufe0f\u20e3",
		"⸺⸻",
	}
	payload, err := json.Marshal(samples)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(python, "-c", `
import importlib.util, json, sys
spec = importlib.util.spec_from_file_location("sunbook_plugin", "../../sdk/python/sunbook_plugin.py")
mod = importlib.util.module_from_spec(spec)
spec.loader.exec_module(mod)
samples = json.loads(sys.stdin.read())
print(json.dumps([mod._display_width(s) for s in samples]))
`)
	cmd.Stdin = strings.NewReader(string(payload))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("python width check failed: %v\n%s", err, out)
	}
	var pyWidths []int
	if err := json.Unmarshal(out, &pyWidths); err != nil {
		t.Fatalf("decode python widths: %v\n%s", err, out)
	}
	if len(pyWidths) != len(samples) {
		t.Fatalf("length mismatch: got %d want %d", len(pyWidths), len(samples))
	}
	for i, s := range samples {
		hostW := uniseg.StringWidth(s)
		if pyWidths[i] != hostW {
			t.Errorf("sample[%d] %q: python SDK width=%d != host uniseg width=%d", i, s, pyWidths[i], hostW)
		}
	}
}
