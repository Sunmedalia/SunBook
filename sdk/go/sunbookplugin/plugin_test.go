package sunbookplugin

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func mustRaw(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestHandshakeHealthAndCommandErrors(t *testing.T) {
	p := New(map[string]Handler{
		"count": func(ctx *CallContext) (Result, error) {
			return Result{Message: strings.Repeat("a", len([]rune(ctx.Document.Text)))}, nil
		},
	})
	if _, err := p.Dispatch("execute", mustRaw(t, map[string]any{"command": "count"})); err == nil || err.Code != -32002 {
		t.Fatalf("expected uninitialized error, got %v", err)
	}
	if _, err := p.Dispatch("initialize", mustRaw(t, map[string]any{"protocolVersion": 2})); err == nil || err.Code != -32602 {
		t.Fatalf("expected protocol mismatch error, got %v", err)
	}
	initRes, err := p.Dispatch("initialize", mustRaw(t, map[string]any{"protocolVersion": 1}))
	if err != nil {
		t.Fatalf("initialize failed: %v", err)
	}
	if m, ok := initRes.(map[string]any); !ok || m["protocolVersion"] != 1 {
		t.Fatalf("unexpected initialize result: %#v", initRes)
	}
	if _, err := p.Dispatch("ping", mustRaw(t, map[string]any{})); err != nil {
		t.Fatalf("ping failed: %v", err)
	}
	res, err := p.Dispatch("execute", mustRaw(t, map[string]any{
		"command":  "count",
		"document": map[string]any{"text": "中hello"},
	}))
	if err != nil {
		t.Fatalf("execute failed: %v", err)
	}
	if r := res.(Result); len(r.Message) != 6 {
		t.Fatalf("unexpected count result: %+v", r)
	}
	if _, err := p.Dispatch("execute", mustRaw(t, map[string]any{"command": "unknown"})); err == nil || err.Code != -32601 {
		t.Fatalf("expected unknown command error, got %v", err)
	}
}

func TestUTF8ByteOffsets(t *testing.T) {
	doc := &Document{Text: "中hello👩‍💻"}
	got, start, end, err := SelectedText(doc, Position{Anchor: 8, Head: 3})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "hello" || start != 3 || end != 8 {
		t.Fatalf("got (%q, %d, %d), want (\"hello\", 3, 8)", got, start, end)
	}
	if _, _, _, err := SelectedText(&Document{Text: "中hello"}, Position{Anchor: 1, Head: 4}); err == nil {
		t.Fatal("expected UTF-8 boundary error")
	}
	if _, _, _, err := SelectedText(&Document{Text: "abc"}, Position{Anchor: -1, Head: 2}); err == nil {
		t.Fatal("expected out-of-range error")
	}
}

func TestMarkdownPreviewValidation(t *testing.T) {
	preview := &Preview{Kind: "markdown", Text: "# 中文"}
	p := New(map[string]Handler{
		"preview": func(ctx *CallContext) (Result, error) {
			return Result{Preview: preview}, nil
		},
	})
	_, _ = p.Dispatch("initialize", mustRaw(t, map[string]any{"protocolVersion": 1}))
	if _, err := p.Dispatch("execute", mustRaw(t, map[string]any{"command": "preview"})); err == nil {
		t.Fatal("expected missing preview.markdown capability error")
	}
	_, _ = p.Dispatch("initialize", mustRaw(t, map[string]any{"protocolVersion": 1, "capabilities": []string{"preview.markdown"}}))
	res, err := p.Dispatch("execute", mustRaw(t, map[string]any{"command": "preview"}))
	if err != nil || res.(Result).Preview.Text != "# 中文" {
		t.Fatalf("expected valid preview, got %+v err=%v", res, err)
	}
	for _, bad := range []*Preview{
		{Kind: "html", Text: "<script>"},
		{Kind: "markdown", Text: "bad\x00text"},
		{Kind: "markdown", Text: strings.Repeat("x", MaxPreviewBytes+1)},
	} {
		preview = bad
		if _, err := p.Dispatch("execute", mustRaw(t, map[string]any{"command": "preview"})); err == nil {
			t.Fatalf("expected rejection for bad preview %+v", bad)
		}
	}
	if _, err := p.Dispatch("ping", mustRaw(t, map[string]any{})); err != nil {
		t.Fatalf("ping failed after errors: %v", err)
	}
}

func TestStaticPreviewRequiresCapabilityAndRejectsEdits(t *testing.T) {
	var res Result
	p := New(map[string]Handler{
		"explain": func(ctx *CallContext) (Result, error) { return res, nil },
	})
	res = Result{Preview: &Preview{Kind: "markdown", Mode: "static", Text: "AI 解释"}}
	_, _ = p.Dispatch("initialize", mustRaw(t, map[string]any{"protocolVersion": 1, "capabilities": []string{"preview.markdown"}}))
	if _, err := p.Dispatch("execute", mustRaw(t, map[string]any{"command": "explain"})); err == nil {
		t.Fatal("expected missing preview.markdown.static error")
	}
	_, _ = p.Dispatch("initialize", mustRaw(t, map[string]any{
		"protocolVersion": 1,
		"capabilities":    []string{"preview.markdown", "preview.markdown.static"},
	}))
	if _, err := p.Dispatch("execute", mustRaw(t, map[string]any{"command": "explain"})); err != nil {
		t.Fatalf("expected static preview to pass, got %v", err)
	}
	res.Edits = []Edit{{Start: 0, End: 0, Text: "patch"}}
	if _, err := p.Dispatch("execute", mustRaw(t, map[string]any{"command": "explain"})); err == nil {
		t.Fatal("expected static preview + edits rejection")
	}
}

func TestSettingsAndPerInvocationIsolation(t *testing.T) {
	p := New(map[string]Handler{
		"settings": func(ctx *CallContext) (Result, error) {
			model, ok := ctx.StringSetting("model", "default")
			if !ok {
				return Result{}, NewError("bad model")
			}
			limit, ok := ctx.IntSetting("limit", 42)
			if !ok {
				return Result{}, NewError("bad limit")
			}
			return Result{Message: model + ":" + strings.Repeat("x", limit%5)}, nil
		},
	})
	_, _ = p.Dispatch("initialize", mustRaw(t, map[string]any{"protocolVersion": 1}))
	res, err := p.Dispatch("execute", mustRaw(t, map[string]any{
		"command":  "settings",
		"settings": map[string]any{"model": "custom", "limit": 43},
	}))
	if err != nil || res.(Result).Message != "custom:xxx" {
		t.Fatalf("unexpected settings result: %+v err=%v", res, err)
	}
	res, err = p.Dispatch("execute", mustRaw(t, map[string]any{"command": "settings"}))
	if err != nil || res.(Result).Message != "default:xx" {
		t.Fatalf("settings leaked across calls: %+v err=%v", res, err)
	}
	if _, err := p.Dispatch("execute", mustRaw(t, map[string]any{"command": "settings", "settings": []any{}})); err == nil {
		t.Fatal("expected array settings rejection")
	}
}

func TestTerminalStatusBarAndInlineCompletionValidation(t *testing.T) {
	t.Run("terminal", func(t *testing.T) {
		var action *TerminalAction
		var edits []Edit
		p := New(map[string]Handler{
			"send": func(ctx *CallContext) (Result, error) {
				return Result{Terminal: action, Edits: edits}, nil
			},
		})
		action = &TerminalAction{Text: "echo hi", Focus: true}
		_, _ = p.Dispatch("initialize", mustRaw(t, map[string]any{"protocolVersion": 1}))
		if _, err := p.Dispatch("execute", mustRaw(t, map[string]any{"command": "send"})); err == nil {
			t.Fatal("expected missing terminal.write.v1 error")
		}
		_, _ = p.Dispatch("initialize", mustRaw(t, map[string]any{"protocolVersion": 1, "capabilities": []string{"terminal.write.v1"}}))
		if _, err := p.Dispatch("execute", mustRaw(t, map[string]any{
			"command":   "send",
			"terminals": []map[string]any{{"id": 2, "active": true, "agent": "claude"}},
		})); err != nil {
			t.Fatalf("valid terminal action rejected: %v", err)
		}
		for _, bad := range []*TerminalAction{
			{Text: ""},
			{Text: "bad\x00text"},
			{Text: strings.Repeat("x", MaxTerminalText+1)},
			{Text: "ok", TerminalID: -1},
			{Text: "ok", AgentTerminalIDs: []int{0}},
			{Text: "ok", ShellTexts: map[string]string{"unknown": "x"}},
			{Text: "ok", ShellTexts: map[string]string{"posix": ""}},
			{Text: "ok", ShellTexts: map[string]string{"posix": "bad\x00text"}},
			{Text: "ok", ShellErrors: map[string]string{"unknown": "err"}},
			{Text: "ok", ShellErrors: map[string]string{"cmd": ""}},
			{Text: "ok", ShellErrors: map[string]string{"cmd": "bad\nerr"}},
			{Text: "ok", TargetMode: "bogus"},
		} {
			action = bad
			if _, err := p.Dispatch("execute", mustRaw(t, map[string]any{"command": "send"})); err == nil {
				t.Fatalf("expected bad terminal rejection for %+v", bad)
			}
		}
		action = &TerminalAction{Text: "ok"}
		edits = []Edit{{Start: 0, End: 0, Text: "x"}}
		if _, err := p.Dispatch("execute", mustRaw(t, map[string]any{"command": "send"})); err == nil {
			t.Fatal("expected terminal + edits rejection")
		}
	})

	t.Run("statusBar", func(t *testing.T) {
		var sb *StatusBarResult
		p := New(map[string]Handler{
			"status": func(ctx *CallContext) (Result, error) { return Result{StatusBar: sb}, nil },
		})
		sb = &StatusBarResult{Text: "CPU 12% · MEM 48%", ShortText: "C:12%", Tone: "normal", IntervalSeconds: 2}
		_, _ = p.Dispatch("initialize", mustRaw(t, map[string]any{"protocolVersion": 1}))
		if _, err := p.Dispatch("execute", mustRaw(t, map[string]any{"command": "status"})); err == nil {
			t.Fatal("expected missing statusbar.v1 error")
		}
		_, _ = p.Dispatch("initialize", mustRaw(t, map[string]any{"protocolVersion": 1, "capabilities": []string{"statusbar.v1"}}))
		if _, err := p.Dispatch("execute", mustRaw(t, map[string]any{"command": "status"})); err != nil {
			t.Fatalf("valid statusBar failed: %v", err)
		}
		for _, bad := range []*StatusBarResult{
			{Text: "line1\nline2"},
			{Text: "bad\u200bzwsp"},
			{Text: strings.Repeat("x", 161)},
			{Text: "ok", Tone: "neon"},
			{Text: "ok", IntervalSeconds: 301},
		} {
			sb = bad
			if _, err := p.Dispatch("execute", mustRaw(t, map[string]any{"command": "status"})); err == nil {
				t.Fatalf("expected statusBar rejection for %+v", bad)
			}
		}
		sb = &StatusBarResult{Text: ""}
		if _, err := p.Dispatch("execute", mustRaw(t, map[string]any{"command": "status"})); err != nil {
			t.Fatalf("empty statusBar text should be allowed to hide item: %v", err)
		}
	})

	t.Run("inlineCompletion", func(t *testing.T) {
		var ic *InlineCompletionResult
		p := New(map[string]Handler{
			"complete": func(ctx *CallContext) (Result, error) { return Result{InlineCompletion: ic}, nil },
		})
		ic = &InlineCompletionResult{Items: []InlineCompletionItem{{Text: "return err\r\n}"}}}
		_, _ = p.Dispatch("initialize", mustRaw(t, map[string]any{"protocolVersion": 1}))
		if _, err := p.Dispatch("execute", mustRaw(t, map[string]any{"command": "complete"})); err == nil {
			t.Fatal("expected missing completion.inline.v1 error")
		}
		_, _ = p.Dispatch("initialize", mustRaw(t, map[string]any{"protocolVersion": 1, "capabilities": []string{"completion.inline.v1"}}))
		got, err := p.Dispatch("execute", mustRaw(t, map[string]any{
			"command":          "complete",
			"inlineCompletion": map[string]any{"path": "/a.go", "language": "go", "prefix": "if err != nil {\n\t", "requestId": 7},
		}))
		if err != nil {
			t.Fatalf("valid inlineCompletion failed: %v", err)
		}
		if got.(Result).InlineCompletion.Items[0].Text != "return err\n}" {
			t.Fatalf("CRLF not normalized: %+v", got)
		}
		for _, bad := range []*InlineCompletionResult{
			{Items: []InlineCompletionItem{{Text: "a"}, {Text: "b"}, {Text: "c"}, {Text: "d"}}},
			{Items: []InlineCompletionItem{{Text: "bad\x1b[31m"}}},
			{Items: []InlineCompletionItem{{Text: "bad\x00nul"}}},
			{Items: []InlineCompletionItem{{Text: strings.Repeat("x", MaxInlineCompletionText+1)}}},
			{Items: []InlineCompletionItem{{Text: strings.Repeat("x\n", 33)}}},
		} {
			ic = bad
			if _, err := p.Dispatch("execute", mustRaw(t, map[string]any{"command": "complete"})); err == nil {
				t.Fatalf("expected inlineCompletion rejection for %+v", bad)
			}
		}
	})
}

func TestServeRecoversPanicAndStaysAlive(t *testing.T) {
	p := New(map[string]Handler{
		"boom": func(ctx *CallContext) (Result, error) {
			panic("unexpected crash")
		},
		"oversize": func(ctx *CallContext) (Result, error) {
			return Result{Body: strings.Repeat("中", 300000)}, nil
		},
	})
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}`,
		`{"jsonrpc":"2.0","id":2,"method":"execute","params":{"command":"boom"}}`,
		`{"jsonrpc":"2.0","id":3,"method":"execute","params":{"command":"oversize"}}`,
		`{"jsonrpc":"2.0","id":4,"method":"ping","params":{}}`,
	}, "\n") + "\n"
	var out, errBuf bytes.Buffer
	if err := p.Serve(strings.NewReader(input), &out, &errBuf); err != nil {
		t.Fatalf("Serve returned error: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 4 {
		t.Fatalf("expected 4 JSON-RPC responses, got %d:\n%s", len(lines), out.String())
	}
	for i, wantErr := range []bool{false, true, true, false} {
		var r map[string]any
		if err := json.Unmarshal([]byte(lines[i]), &r); err != nil {
			t.Fatalf("line %d invalid JSON: %v", i, err)
		}
		_, hasErr := r["error"]
		if hasErr != wantErr {
			t.Fatalf("line %d hasErr=%v want %v: %s", i, hasErr, wantErr, lines[i])
		}
	}
	if !strings.Contains(errBuf.String(), "unexpected crash") {
		t.Fatalf("expected panic logged to stderr, got %q", errBuf.String())
	}
}

func TestDispatchWorkspaceHostMetricsAndNetworkProxy(t *testing.T) {
	var gotCtx *CallContext
	p := New(map[string]Handler{
		"inspect": func(ctx *CallContext) (Result, error) {
			gotCtx = ctx
			return Result{Message: "ok"}, nil
		},
	})
	if _, err := p.Dispatch("initialize", mustRaw(t, map[string]any{
		"protocolVersion": 1,
		"capabilities":    []string{"host.metrics.v1", "workspace.context.v1", "network.proxy.v1"},
	})); err != nil {
		t.Fatalf("initialize failed: %v", err)
	}

	cpuPct := 42.5
	_, rpcErr := p.Dispatch("execute", mustRaw(t, map[string]any{
		"command": "inspect",
		"workspace": map[string]any{
			"isRemote": true,
			"host":     "dev@gpu-01",
			"os":       "linux",
			"arch":     "amd64",
			"root":     "/srv/app",
		},
		"hostMetrics": map[string]any{
			"timestamp": "2026-12-06 18:00:00",
			"platform":  "linux/amd64",
			"hostname":  "gpu-01",
			"target":    "dev@gpu-01",
			"remote":    true,
			"cpu": map[string]any{
				"percent":      cpuPct,
				"logicalCores": 16,
			},
			"memory": map[string]any{
				"totalBytes":     16000000000,
				"usedBytes":      8000000000,
				"availableBytes": 8000000000,
				"percent":        50.0,
			},
			"disks": []map[string]any{
				{"path": "/data", "totalBytes": 1000, "usedBytes": 600, "availableBytes": 400, "percent": 60.0},
			},
		},
		"hostMetricsError": "",
		"networkProxy":     "http://sunbook:tok123@127.0.0.1:43210",
		"manualRefresh":    true,
	}))
	if rpcErr != nil {
		t.Fatalf("execute failed: %v", rpcErr)
	}
	if gotCtx == nil || gotCtx.Workspace == nil || !gotCtx.Workspace.IsRemote || gotCtx.Workspace.Host != "dev@gpu-01" {
		t.Fatalf("unexpected workspace context: %+v", gotCtx)
	}
	if !gotCtx.ManualRefresh {
		t.Fatal("expected ManualRefresh=true")
	}
	if gotCtx.HostMetrics == nil || !gotCtx.HostMetrics.Remote || gotCtx.HostMetrics.CPU.Percent == nil || *gotCtx.HostMetrics.CPU.Percent != 42.5 {
		t.Fatalf("unexpected hostMetrics: %+v", gotCtx.HostMetrics)
	}
	if len(gotCtx.HostMetrics.Disks) != 1 || gotCtx.HostMetrics.Disks[0].Path != "/data" {
		t.Fatalf("unexpected hostMetrics disks: %+v", gotCtx.HostMetrics.Disks)
	}
	if gotCtx.NetworkProxy != "http://sunbook:tok123@127.0.0.1:43210" {
		t.Fatalf("unexpected networkProxy: %q", gotCtx.NetworkProxy)
	}

	// Wrong types must fail with -32602.
	for _, bad := range []map[string]any{
		{"command": "inspect", "workspace": "bad"},
		{"command": "inspect", "hostMetrics": []int{1, 2}},
		{"command": "inspect", "hostMetricsError": 123},
		{"command": "inspect", "networkProxy": true},
		{"command": "inspect", "manualRefresh": "yes"},
	} {
		if _, err := p.Dispatch("execute", mustRaw(t, bad)); err == nil || err.Code != -32602 {
			t.Fatalf("expected -32602 for %+v, got %v", bad, err)
		}
	}
}

func TestPopoverValidationAndCapabilityGating(t *testing.T) {
	pop := &Popover{
		Anchor:         "statusBar",
		Title:          "System Monitor",
		Subtitle:       "local · 10:00:00",
		Width:          62,
		MaxHeight:      20,
		RefreshSeconds: 2,
		ActiveTab:      "overview",
		Tabs: []PopoverTab{
			{ID: "overview", Title: "Overview", Kind: "markdown", Text: "CPU 10%"},
			{ID: "top", Title: "Top 3", Kind: "markdown", Text: "Top 3 CPU"},
		},
	}
	p := New(map[string]Handler{
		"pop": func(_ *CallContext) (Result, error) {
			return Result{Popover: pop}, nil
		},
	})
	if _, err := p.Dispatch("initialize", mustRaw(t, map[string]any{"protocolVersion": 1})); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Dispatch("execute", mustRaw(t, map[string]any{"command": "pop"})); err == nil {
		t.Fatal("expected popover to fail without popover.v1 capability")
	}
	if _, err := p.Dispatch("initialize", mustRaw(t, map[string]any{"protocolVersion": 1, "capabilities": []string{"popover.v1"}})); err != nil {
		t.Fatal(err)
	}
	got, err := p.Dispatch("execute", mustRaw(t, map[string]any{"command": "pop"}))
	if err != nil {
		t.Fatalf("valid popover rejected: %v", err)
	}
	res := got.(Result)
	if res.Popover == nil || len(res.Popover.Tabs) != 2 || res.Popover.Tabs[1].ID != "top" {
		t.Fatalf("unexpected popover result: %+v", res.Popover)
	}
	// 24-column boundaries (ASCII, CJK wide, fullwidth, emoji, VS16/VS15, flags, skin tones, combining marks) must succeed.
	for _, title := range []string{
		strings.Repeat("a", 24),
		"系统监控概览详情指标面板",
		"ＡＢＣＤＥＦＧＨＩＪＫＬ",
		strings.Repeat("🔥", 12),
		strings.Repeat("❤️", 12),
		strings.Repeat("❤\ufe0e", 13),
		strings.Repeat("☀️", 12),
		strings.Repeat("🔥\ufe0e", 12),
		strings.Repeat("🇺🇸", 12),
		strings.Repeat("👍🏽", 12),
		strings.Repeat("e\u0301", 24),
	} {
		pop = &Popover{Tabs: []PopoverTab{{ID: "t", Title: title, Kind: "markdown", Text: "ok"}}}
		if _, err := p.Dispatch("execute", mustRaw(t, map[string]any{"command": "pop"})); err != nil {
			t.Fatalf("expected 24-column title %q (width=%d) to pass, got %v", title, displayWidth(title), err)
		}
	}

	if got := displayWidth(strings.Repeat("❤️", 12)); got != 24 {
		t.Fatalf("expected 12x ❤️ width=24, got %d", got)
	}
	if got := displayWidth(strings.Repeat("❤️", 13)); got != 26 {
		t.Fatalf("expected 13x ❤️ width=26, got %d", got)
	}
	if got := displayWidth("🇺🇸"); got != 2 {
		t.Fatalf("expected flag pair width=2, got %d", got)
	}
	if got := displayWidth("👍🏽"); got != 2 {
		t.Fatalf("expected skin-tone emoji width=2, got %d", got)
	}
	if got := displayWidth("\u1100\u1161\u11A8"); got != 2 {
		t.Fatalf("expected Hangul Jamo L+V+T width=2, got %d", got)
	}
	if got := displayWidth(strings.Repeat("a", 24) + "\u0897"); got != 25 {
		t.Fatalf("expected 24x a + U+0897 width=25 (Unicode 15.0 host parity), got %d", got)
	}

	for _, bad := range []*Popover{
		{Anchor: "topLeft", Text: "x"},
		{Title: "bad\ntitle", Text: "x"},
		{Title: strings.Repeat("x", 81), Text: "x"},
		{Subtitle: strings.Repeat("x", 121), Text: "x"},
		{Footer: strings.Repeat("x", 121), Text: "x"},
		{Width: 121, Text: "x"},
		{MaxHeight: 61, Text: "x"},
		{RefreshSeconds: 301, Text: "x"},
		{ActiveTab: "missing", Text: "x"},
		{Tabs: []PopoverTab{{ID: "a", Title: "A", Text: "1"}, {ID: "a", Title: "B", Text: "2"}}},
		{Tabs: []PopoverTab{{ID: "a", Title: strings.Repeat("a", 25), Text: "1"}}},
		{Tabs: []PopoverTab{{ID: "a", Title: "系统监控概览详情指标面板!", Text: "1"}}},
		{Tabs: []PopoverTab{{ID: "a", Title: "系统监控概览详情指标面板项", Text: "1"}}},
		{Tabs: []PopoverTab{{ID: "a", Title: "ＡＢＣＤＥＦＧＨＩＪＫＬa", Text: "1"}}},
		{Tabs: []PopoverTab{{ID: "a", Title: strings.Repeat("🔥", 13), Text: "1"}}},
		{Tabs: []PopoverTab{{ID: "a", Title: strings.Repeat("❤️", 13), Text: "1"}}},
		{Tabs: []PopoverTab{{ID: "a", Title: strings.Repeat("☀️", 13), Text: "1"}}},
		{Tabs: []PopoverTab{{ID: "a", Title: strings.Repeat("🇺🇸", 12) + "a", Text: "1"}}},
		{Tabs: []PopoverTab{{ID: "a", Title: strings.Repeat("👍🏽", 13), Text: "1"}}},
		{Tabs: []PopoverTab{{ID: "a", Title: strings.Repeat("a", 24) + "\u0897", Text: "1"}}},
		{Tabs: []PopoverTab{{ID: "a", Title: strings.Repeat("e\u0301", 25), Text: "1"}}},
		{Tabs: []PopoverTab{{ID: "a", Title: "A", Kind: "html", Text: "1"}}},
		{Tabs: []PopoverTab{{ID: "a", Title: "A", Text: "bad\x00nul"}}},
		{Tabs: []PopoverTab{{ID: "a", Title: "A", Text: "1"}}, ActiveTab: "missing"},
	} {
		pop = bad
		if _, err := p.Dispatch("execute", mustRaw(t, map[string]any{"command": "pop"})); err == nil {
			t.Fatalf("expected invalid popover rejection for %+v", bad)
		}
	}
}
