package ui

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gdamore/tcell/v3"
	"sunbook/internal/config"
	"sunbook/internal/lsp"
	"sunbook/internal/plugin"
	"sunbook/internal/text"
)

func TestInlineGhostTextSingleLineShiftAndAcceptUndo(t *testing.T) {
	a, _ := testApp(t)
	insertSource(a, "fmt.Sprintf()\n")
	// Place cursor inside parentheses: fmt.Sprintf(|)
	a.view().Set(12, false)
	d := a.view().Doc
	// Attach an inline diagnostic on row 0 to ensure ghost text suppresses overlap.
	a.diagnostics[lsp.URI(d.Path)] = lsp.Diagnostics{
		URI: lsp.URI(d.Path),
		Diagnostics: []lsp.Diagnostic{{
			Range:    lsp.Range{Start: lsp.Position{Line: 0, Character: 0}, End: lsp.Position{Line: 0, Character: 12}},
			Severity: 1,
			Message:  "missing format args",
		}},
	}
	a.inlineCompletion = &inlineCompletionState{
		Doc:     d,
		Version: d.Buffer.Version,
		Head:    12,
		Items:   []string{`"%s", name`},
	}
	a.draw()

	row0 := screenRowText(a, a.rects[a.active].Y)
	if !strings.Contains(row0, `fmt.Sprintf("%s", name)`) {
		t.Fatalf("expected inline ghost text shifted before closing ')', got row %q", strings.TrimSpace(row0))
	}
	if strings.Contains(row0, "missing format args") {
		t.Fatalf("expected inline diagnostic to yield while ghost text is active, got row %q", strings.TrimSpace(row0))
	}

	// Tab accepts full ghost text atomically.
	a.key(tcell.NewEventKey(tcell.KeyTab, "", tcell.ModNone))
	if a.inlineCompletion != nil {
		t.Fatal("expected ghost text cleared after Tab accept")
	}
	if got := d.Buffer.String(); got != "fmt.Sprintf(\"%s\", name)\n" {
		t.Fatalf("unexpected buffer after Tab accept: %q", got)
	}
	// Single-step undo restores exact original buffer.
	a.execute("edit.undo")
	if got := d.Buffer.String(); got != "fmt.Sprintf()\n" {
		t.Fatalf("unexpected buffer after undo: %q", got)
	}
}

func TestInlineGhostTextMultiLineVirtualRowsAndMouseMapping(t *testing.T) {
	for _, wrap := range []string{"off", "on"} {
		t.Run("wrap_"+wrap, func(t *testing.T) {
			a, _ := testApp(t)
			a.cfg.WordWrap = wrap
			insertSource(a, "if err != nil {\nnextLine()\n")
			a.view().Set(15, false)
			d := a.view().Doc
			a.inlineCompletion = &inlineCompletionState{
				Doc:     d,
				Version: d.Buffer.Version,
				Head:    15,
				Items:   []string{"\n\treturn err\n}"},
			}
			a.draw()

			r := a.rects[a.active]
			if a.ghostVirtual[a.active].Count != 2 {
				t.Fatalf("expected 2 virtual ghost rows, got %+v", a.ghostVirtual[a.active])
			}
			line1 := screenRowText(a, r.Y+1)
			line2 := screenRowText(a, r.Y+2)
			line3 := screenRowText(a, r.Y+3)
			if !strings.Contains(line1, "┆") || !strings.Contains(line1, "return err") {
				t.Fatalf("expected virtual ghost row 1 with ┆ and 'return err', got %q", strings.TrimSpace(line1))
			}
			if !strings.Contains(line2, "┆") || !strings.Contains(line2, "}") {
				t.Fatalf("expected virtual ghost row 2 with ┆ and '}', got %q", strings.TrimSpace(line2))
			}
			if !strings.Contains(line3, "nextLine()") {
				t.Fatalf("expected real row 1 shifted to screen row 3, got %q", strings.TrimSpace(line3))
			}

			// Clicking on screen row 3 (where real line "nextLine()" is drawn) must map to logical row 1!
			off := a.offsetAt(a.active, r.X+a.gutter(a.view())+2, r.Y+3)
			row, _ := d.Buffer.Position(off)
			if row != 1 {
				t.Fatalf("expected click below virtual ghost block to map to logical row 1, got row %d", row)
			}
			// Clicking on virtual ghost row 1 itself must land on the caret offset (15).
			ghostOff := a.offsetAt(a.active, r.X+a.gutter(a.view())+4, r.Y+1)
			if ghostOff != 15 {
				t.Fatalf("expected click on virtual ghost line to land on caret 15, got %d", ghostOff)
			}
		})
	}
}

func TestInlineGhostTextSingleLineClickGhostAndShiftedSuffix(t *testing.T) {
	for _, wrap := range []string{"off", "on"} {
		t.Run("wrap_"+wrap, func(t *testing.T) {
			a, _ := testApp(t)
			a.cfg.WordWrap = wrap
			insertSource(a, "abCDxy")
			// Caret at byte 2: "ab|CDxy", suggestion "123" renders as "ab123CDxy".
			a.view().Set(2, false)
			d := a.view().Doc
			a.inlineCompletion = &inlineCompletionState{
				Doc:     d,
				Version: d.Buffer.Version,
				Head:    2,
				Items:   []string{"123"},
			}
			a.draw()

			r := a.rects[a.active]
			baseX := r.X + a.gutter(a.view())
			checks := []struct {
				name string
				col  int
				want int
			}{
				{"before_a", 0, 0},
				{"before_b", 1, 1},
				{"ghost_1", 2, 2},
				{"ghost_2", 3, 2},
				{"ghost_3", 4, 2},
				{"shifted_C", 5, 2},
				{"shifted_D", 6, 3},
				{"shifted_x", 7, 4},
				{"shifted_y", 8, 5},
				{"after_end", 12, 6},
			}
			for _, tc := range checks {
				if got := a.offsetAt(a.active, baseX+tc.col, r.Y); got != tc.want {
					t.Errorf("%s (col %d): offsetAt = %d, want %d", tc.name, tc.col, got, tc.want)
				}
			}
		})
	}
}

func TestInlineGhostTextMultiLineDeferredTailClickMapping(t *testing.T) {
	a, _ := testApp(t)
	insertSource(a, "abCDxy\nnext\n")
	a.view().Set(2, false)
	d := a.view().Doc
	// Multi-line ghost "12\n34" renders row 0: "ab12", row 1: "34CDxy", row 2: "next".
	a.inlineCompletion = &inlineCompletionState{
		Doc:     d,
		Version: d.Buffer.Version,
		Head:    2,
		Items:   []string{"12\n34"},
	}
	a.draw()
	r := a.rects[a.active]
	baseX := r.X + a.gutter(a.view())
	// Click ghost '1' on row 0 -> caret (2).
	if got := a.offsetAt(a.active, baseX+2, r.Y); got != 2 {
		t.Fatalf("row0 ghost click = %d, want 2", got)
	}
	// Click ghost '3' on virtual row 1 -> caret (2).
	if got := a.offsetAt(a.active, baseX+0, r.Y+1); got != 2 {
		t.Fatalf("row1 ghost click = %d, want 2", got)
	}
	// Click deferred tail 'C' (col 2), 'D' (col 3), 'x' (col 4) on virtual row 1 -> offsets 2, 3, 4.
	if got := a.offsetAt(a.active, baseX+2, r.Y+1); got != 2 {
		t.Fatalf("row1 tail 'C' click = %d, want 2", got)
	}
	if got := a.offsetAt(a.active, baseX+3, r.Y+1); got != 3 {
		t.Fatalf("row1 tail 'D' click = %d, want 3", got)
	}
	if got := a.offsetAt(a.active, baseX+4, r.Y+1); got != 4 {
		t.Fatalf("row1 tail 'x' click = %d, want 4", got)
	}
}

func TestInlineGhostTextTypeThroughTrimsAllCandidatesAndPreservesSelection(t *testing.T) {
	// Reviewer repro: buffer "f", candidates ["oo", "or"], type 'o', switch to 2nd, Tab -> "for".
	a, _ := testApp(t)
	insertSource(a, "f")
	a.view().Set(1, false)
	d := a.view().Doc
	a.inlineCompletion = &inlineCompletionState{
		Doc:     d,
		Version: d.Buffer.Version,
		Head:    1,
		Items:   []string{"oo", "or"},
		Index:   0,
	}

	a.key(tcell.NewEventKey(tcell.KeyRune, "o", tcell.ModNone))
	if a.inlineCompletion == nil || len(a.inlineCompletion.Items) != 2 || a.inlineCompletion.Items[0] != "o" || a.inlineCompletion.Items[1] != "r" {
		t.Fatalf("expected all matching candidates trimmed to [o r], got %+v", a.inlineCompletion)
	}
	a.key(tcell.NewEventKey(tcell.KeyRune, "n", tcell.ModAlt))
	a.key(tcell.NewEventKey(tcell.KeyTab, "", tcell.ModNone))
	if got := d.Buffer.String(); got != "for" {
		t.Fatalf("expected 'for' after type-through + cycle + Tab, got %q", got)
	}

	// Non-matching candidates are dropped while preserving selected item index.
	a2, _ := testApp(t)
	insertSource(a2, "f")
	a2.view().Set(1, false)
	d2 := a2.view().Doc
	a2.inlineCompletion = &inlineCompletionState{
		Doc:     d2,
		Version: d2.Buffer.Version,
		Head:    1,
		Items:   []string{"oo", "ar", "or"},
		Index:   2, // "or" selected
	}
	a2.key(tcell.NewEventKey(tcell.KeyRune, "o", tcell.ModNone))
	if a2.inlineCompletion == nil || len(a2.inlineCompletion.Items) != 2 || a2.inlineCompletion.Items[0] != "o" || a2.inlineCompletion.Items[1] != "r" || a2.inlineCompletion.Index != 1 {
		t.Fatalf("expected [o r] with selected Index=1 preserved, got %+v", a2.inlineCompletion)
	}

	// Word-accept also trims all shared-prefix candidates cleanly.
	a3, _ := testApp(t)
	insertSource(a3, "")
	a3.view().Set(0, false)
	d3 := a3.view().Doc
	a3.inlineCompletion = &inlineCompletionState{
		Doc:     d3,
		Version: d3.Buffer.Version,
		Head:    0,
		Items:   []string{"computeValue(x)", "computeValue(y)"},
		Index:   0,
	}
	a3.key(tcell.NewEventKey(tcell.KeyRight, "", tcell.ModCtrl))
	if a3.inlineCompletion == nil || len(a3.inlineCompletion.Items) != 2 || a3.inlineCompletion.Items[0] != "(x)" || a3.inlineCompletion.Items[1] != "(y)" {
		t.Fatalf("expected word-accept to preserve trimmed sibling candidates [(x) (y)], got %+v", a3.inlineCompletion)
	}
	a3.key(tcell.NewEventKey(tcell.KeyRune, "n", tcell.ModAlt))
	a3.key(tcell.NewEventKey(tcell.KeyTab, "", tcell.ModNone))
	if got := d3.Buffer.String(); got != "computeValue(y)" {
		t.Fatalf("expected 'computeValue(y)', got %q", got)
	}
}

func TestInlineGhostTextWordAcceptTypeThroughCycleAndEsc(t *testing.T) {
	a, _ := testApp(t)
	insertSource(a, "res := ")
	a.view().Set(7, false)
	d := a.view().Doc
	a.inlineCompletion = &inlineCompletionState{
		Doc:     d,
		Version: d.Buffer.Version,
		Head:    7,
		Items:   []string{"computeValue(x, y)", "fallbackValue(z)"},
		Index:   0,
	}

	// Alt+N cycles to second suggestion; Alt+P cycles back.
	a.key(tcell.NewEventKey(tcell.KeyRune, "n", tcell.ModAlt))
	if a.inlineCompletion.Index != 1 {
		t.Fatalf("expected Index=1 after Alt+N, got %d", a.inlineCompletion.Index)
	}
	a.key(tcell.NewEventKey(tcell.KeyRune, "p", tcell.ModAlt))
	if a.inlineCompletion.Index != 0 {
		t.Fatalf("expected Index=0 after Alt+P, got %d", a.inlineCompletion.Index)
	}

	// Type-through matching characters 'c', 'o' advances ghost text in place!
	a.key(tcell.NewEventKey(tcell.KeyRune, "c", tcell.ModNone))
	a.key(tcell.NewEventKey(tcell.KeyRune, "o", tcell.ModNone))
	if a.inlineCompletion == nil || a.inlineCompletion.currentText() != "mputeValue(x, y)" {
		t.Fatalf("expected type-through ghost text 'mputeValue(x, y)', got %+v", a.inlineCompletion)
	}

	// Ctrl+Right accepts next word chunk ("mputeValue").
	a.key(tcell.NewEventKey(tcell.KeyRight, "", tcell.ModCtrl))
	if got := d.Buffer.String(); got != "res := computeValue" {
		t.Fatalf("expected word-accepted buffer 'res := computeValue', got %q", got)
	}
	if a.inlineCompletion == nil || a.inlineCompletion.currentText() != "(x, y)" {
		t.Fatalf("expected remaining ghost text '(x, y)', got %+v", a.inlineCompletion)
	}

	// Esc dismisses remaining ghost text.
	a.key(tcell.NewEventKey(tcell.KeyEsc, "", tcell.ModNone))
	if a.inlineCompletion != nil {
		t.Fatal("expected Esc to dismiss ghost text")
	}
}

func TestInlineGhostTextHiddenWhenPopupActiveAndExcludedFiles(t *testing.T) {
	a, _ := testApp(t)
	insertSource(a, "fmt.")
	a.view().Set(4, false)
	d := a.view().Doc
	a.inlineCompletion = &inlineCompletionState{
		Doc:     d,
		Version: d.Buffer.Version,
		Head:    4,
		Items:   []string{"Println()"},
	}
	if !a.inlineCompletionActive() {
		t.Fatal("expected ghost text active when no popup is open")
	}
	a.completion = &completionState{
		Doc:     d,
		Version: d.Buffer.Version,
		Head:    4,
		Items:   []lsp.Completion{{Label: "Printf"}},
	}
	if a.inlineCompletionActive() {
		t.Fatal("expected ghost text suppressed while popup completion is open")
	}

	// Secret/sensitive file exclusions.
	for _, secret := range []string{"/proj/.env", "/proj/.env.production", "/proj/server.key", "/proj/cert.pem", "/proj/id_rsa", "/proj/my_secret.json", "/proj/config.json.plugin-settings.json"} {
		if !isInlineCompletionExcluded(secret, nil) {
			t.Errorf("expected %s to be excluded by default", secret)
		}
	}
	if isInlineCompletionExcluded("/proj/main.go", nil) {
		t.Error("expected main.go not to be excluded by default")
	}
	if !isInlineCompletionExcluded("/proj/private.go", []string{"private.*"}) {
		t.Error("expected custom exclude glob to match private.go")
	}
}

func TestInlineCompletionReviewNoticeAndReadOnlyProtection(t *testing.T) {
	a, _ := testApp(t)
	status := plugin.Status{
		Entry: plugin.Entry{
			Manifest: plugin.Manifest{
				ID:          "ai-complete",
				Name:        "AI Complete",
				Version:     "1.0.0",
				APIVersion:  1,
				Permissions: []string{plugin.InlineCompletion, plugin.Network},
				Commands: []plugin.Command{
					{ID: "inline-complete", Title: "Inline Complete"},
					{ID: "test-connection", Title: "Test Connection", SettingsTest: true},
				},
				InlineCompletion: &plugin.InlineCompletionConfig{Command: "inline-complete"},
			},
		},
		State: plugin.Disabled,
	}
	// inline-complete should be hidden from runnable F1 commands, while test-connection remains.
	runnable := pluginRunnableCommands(status.Entry.Manifest)
	if len(runnable) != 1 || runnable[0].ID != "test-connection" {
		t.Fatalf("expected inline-complete hidden from runnable commands, got %+v", runnable)
	}
	if sum := pluginPermissionSummary(status.Entry.Manifest); !strings.Contains(sum, "inline-complete") {
		t.Fatalf("expected inline-complete in permission summary, got %q", sum)
	}

	a.reviewPlugin(status)
	joined := strings.Join(a.modal.Body, "\n")
	if !strings.Contains(joined, "Inline Completion:") || !strings.Contains(joined, "network enabled") {
		t.Fatalf("expected explicit inline completion & network privacy notice in review modal, got:\n%s", joined)
	}
	a.modal = nil

	// Read-only mode blocks and clears inline completion.
	d := a.view().Doc
	d.Path = filepath.Join(a.root, "main.go")
	d.Buffer = text.New("package main\n")
	a.view().Set(12, false)
	a.inlineCompletion = &inlineCompletionState{Doc: d, Version: d.Buffer.Version, Head: 12, Items: []string{"func main() {}"}}
	a.setReadOnly(true)
	if a.inlineCompletion != nil {
		t.Fatal("expected setReadOnly(true) to clear active inline completion")
	}
	if !readOnlyBlockedCommand("inlineCompletion.trigger") || !readOnlyBlockedCommand("inlineCompletion.accept") {
		t.Fatal("expected inline completion commands blocked in read-only mode")
	}
}

func TestCodeCompletionSettingsMenuAndToggles(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.FilePath = filepath.Join(t.TempDir(), "config.json")
	a.completionSettingsMenu()
	if a.modal == nil || a.modal.Title != "Code Completion Settings" || len(a.modal.Items) != 4 {
		t.Fatalf("unexpected Code Completion Settings modal: %+v", a.modal)
	}

	a.toggleAutoTriggerCompletion()
	a.toggleLocalCompletionFallback()
	a.toggleInlineCompletion()

	loaded, err := config.Load(a.cfg.FilePath)
	if err != nil {
		t.Fatalf("config.Load failed: %v", err)
	}
	if loaded.AutoTriggerCompletion() || loaded.LocalCompletionFallback() || loaded.InlineCompletionEnabled() {
		t.Fatalf("expected all three completion toggles persisted as false, got auto=%v local=%v inline=%v",
			loaded.AutoTriggerCompletion(), loaded.LocalCompletionFallback(), loaded.InlineCompletionEnabled())
	}
}

func TestAICompletePluginEndToEndGhostText(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer test-complete-key" {
			t.Errorf("missing bearer key header: %q", r.Header.Get("Authorization"))
		}
		var payload struct {
			Prompt string `json:"prompt"`
			Suffix string `json:"suffix"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, "bad json", 400)
			return
		}
		if !strings.Contains(payload.Prompt, "func add(a, b int) int") {
			t.Errorf("unexpected FIM prompt: %q", payload.Prompt)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"choices":[{"text":"a + b"}]}`)
	}))
	defer server.Close()

	a := examplePluginApp(t, "ai-complete")
	status := a.pluginStatuses[0]
	if !status.Entry.Manifest.Allows(plugin.InlineCompletion) || !status.Entry.Manifest.Allows(plugin.Network) || status.Entry.Manifest.Allows(plugin.EditDocument) {
		t.Fatalf("unexpected ai-complete permissions: %+v", status.Entry.Manifest.Permissions)
	}
	if err := a.savePluginSetting(status.Entry.Manifest, "endpoint", server.URL+"/v1/completions"); err != nil {
		t.Fatal(err)
	}
	if err := a.savePluginSetting(status.Entry.Manifest, "api-mode", "fim"); err != nil {
		t.Fatal(err)
	}
	if err := a.savePluginSetting(status.Entry.Manifest, "model", "test-fim"); err != nil {
		t.Fatal(err)
	}
	if err := a.savePluginSetting(status.Entry.Manifest, "api-key", "test-complete-key"); err != nil {
		t.Fatal(err)
	}
	a.setPluginEnabled(plugin.Status{Entry: status.Entry}, true)
	waitPluginUI(t, a, func() bool { return !a.pluginRefreshing && a.pluginStatuses[0].State == plugin.Ready })

	d := a.view().Doc
	d.Path = filepath.Join(a.root, "math.go")
	src := "package main\nfunc add(a, b int) int {\n\treturn \n}\n"
	d.Buffer = text.New(src)
	pos := strings.Index(src, "\treturn ") + len("\treturn ")
	a.view().Set(pos, false)

	a.triggerInlineCompletion(true)
	waitPluginUI(t, a, func() bool {
		a.runScheduledInlineCompletion(time.Now().Add(time.Second))
		return a.inlineCompletionActive()
	})
	if got := a.inlineCompletion.currentText(); got != "a + b" {
		t.Fatalf("expected ghost text 'a + b', got %q", got)
	}
	if calls.Load() != 1 {
		t.Fatalf("expected 1 FIM HTTP call, got %d", calls.Load())
	}

	// Tab accepts the suggestion cleanly.
	a.key(tcell.NewEventKey(tcell.KeyTab, "", tcell.ModNone))
	if !strings.Contains(d.Buffer.String(), "\treturn a + b\n}") {
		t.Fatalf("unexpected buffer after Tab accept: %q", d.Buffer.String())
	}
}

func TestInlineCompletionWaitBudgetAndPendingStatusHint(t *testing.T) {
	undeclared := plugin.Manifest{ID: "local-complete"}
	if got := inlineCompletionWaitBudget(undeclared, map[string]any{"timeout-seconds": 45}); got != inlineCompletionMaxWait {
		t.Fatalf("undeclared timeout-seconds should stay at default %v, got %v", inlineCompletionMaxWait, got)
	}
	wrongType := plugin.Manifest{
		ID:       "string-timeout",
		Settings: []plugin.Setting{{ID: "timeout-seconds", Title: "Timeout", Type: "string", Default: "30"}},
	}
	if got := inlineCompletionWaitBudget(wrongType, map[string]any{"timeout-seconds": 45}); got != inlineCompletionMaxWait {
		t.Fatalf("non-integer timeout-seconds should stay at default %v, got %v", inlineCompletionMaxWait, got)
	}
	declared := plugin.Manifest{
		ID: "ai-complete",
		Settings: []plugin.Setting{
			{ID: "timeout-seconds", Title: "Request Timeout (seconds)", Type: "integer", Default: 10, Minimum: 2, Maximum: 60},
		},
	}
	if got := inlineCompletionWaitBudget(declared, nil); got != inlineCompletionMaxWait {
		t.Fatalf("default declared wait budget = %v, want %v", got, inlineCompletionMaxWait)
	}
	if got := inlineCompletionWaitBudget(declared, map[string]any{"timeout-seconds": 5}); got != inlineCompletionMaxWait {
		t.Fatalf("short timeout budget = %v, want floor %v", got, inlineCompletionMaxWait)
	}
	if got := inlineCompletionWaitBudget(declared, map[string]any{"timeout-seconds": 25}); got != 27*time.Second {
		t.Fatalf("25s timeout budget = %v, want 27s", got)
	}
	if got := inlineCompletionWaitBudget(declared, map[string]any{"timeout-seconds": 60}); got != inlineCompletionMaxWaitLimit {
		t.Fatalf("60s timeout budget = %v, want %v", got, inlineCompletionMaxWaitLimit)
	}
	// Out-of-bounds stored value falls back safely to manifest default (10s -> 12s floor).
	if got := inlineCompletionWaitBudget(declared, map[string]any{"timeout-seconds": 999}); got != inlineCompletionMaxWait {
		t.Fatalf("out-of-range timeout budget = %v, want %v", got, inlineCompletionMaxWait)
	}

	a, _ := testApp(t)
	insertSource(a, "func main() {\n\t")
	d := a.view().Doc
	a.view().Set(d.Buffer.Len(), false)
	head := a.view().Head()
	a.inlineCompletionPending = &inlineCompletionPending{
		PluginID: "ai-complete",
		Doc:      d,
		Version:  d.Buffer.Version,
		Head:     head,
	}
	if got := a.inlineCompletionStatusHint(); got != "Completing…" {
		t.Fatalf("expected pending status hint 'Completing…', got %q", got)
	}
	// Narrow terminal must keep cursor position visible and drop the pending hint cleanly.
	a.screen.SetSize(36, 12)
	a.draw()
	statusRow := screenRowText(a, 11)
	if !strings.Contains(statusRow, "Ln 2, Col ") || strings.Contains(statusRow, "Completing…") {
		t.Fatalf("narrow status row should preserve cursor position and drop pending hint, got %q", statusRow)
	}
	a.clearInlineCompletion()
	if got := a.inlineCompletionStatusHint(); got != "" {
		t.Fatalf("expected cleared status hint '', got %q", got)
	}
}
