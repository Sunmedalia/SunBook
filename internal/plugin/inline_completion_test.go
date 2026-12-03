package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestInlineCompletionManifestValidation(t *testing.T) {
	writeManifest := func(t *testing.T, id string, body map[string]any) string {
		t.Helper()
		dir := filepath.Join(t.TempDir(), id)
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "plugin.json"), raw, 0644); err != nil {
			t.Fatal(err)
		}
		return dir
	}

	valid := map[string]any{
		"id":          "ai-test",
		"name":        "AI Test",
		"version":     "1.0.0",
		"apiVersion":  1,
		"command":     []string{"python3", "main.py"},
		"permissions": []string{"completion.inline", "network"},
		"commands":    []map[string]any{{"id": "complete", "title": "Complete"}},
		"inlineCompletion": map[string]any{
			"command":        "complete",
			"debounceMs":     350,
			"maxPrefixBytes": 8192,
			"maxSuffixBytes": 2048,
			"languages":      []string{"go", "python"},
		},
	}
	entry, err := ReadManifest(writeManifest(t, "ai-test", valid))
	if err != nil {
		t.Fatalf("expected valid inlineCompletion manifest, got: %v", err)
	}
	if !entry.Manifest.Allows(InlineCompletion) || !entry.Manifest.IsInlineCompletionCommand("complete") {
		t.Fatalf("manifest helper mismatch: %+v", entry.Manifest)
	}
	if entry.Manifest.InlineCompletion.EffectiveDebounce() != 350*time.Millisecond {
		t.Fatalf("unexpected debounce: %v", entry.Manifest.InlineCompletion.EffectiveDebounce())
	}
	if !entry.Manifest.InlineCompletion.SupportsLanguage("go") || entry.Manifest.InlineCompletion.SupportsLanguage("rust") {
		t.Fatal("SupportsLanguage mismatch")
	}

	// Missing completion.inline permission must be rejected.
	missingPerm := map[string]any{
		"id":               "no-perm",
		"name":             "No Perm",
		"version":          "1.0.0",
		"apiVersion":       1,
		"command":          []string{"python3", "main.py"},
		"permissions":      []string{"document.read"},
		"commands":         []map[string]any{{"id": "complete", "title": "Complete"}},
		"inlineCompletion": map[string]any{"command": "complete"},
	}
	if _, err := ReadManifest(writeManifest(t, "no-perm", missingPerm)); err == nil || !strings.Contains(err.Error(), "completion.inline") {
		t.Fatalf("expected missing permission error, got: %v", err)
	}

	// Undeclared command must be rejected.
	badCmd := map[string]any{
		"id":               "bad-cmd",
		"name":             "Bad Cmd",
		"version":          "1.0.0",
		"apiVersion":       1,
		"command":          []string{"python3", "main.py"},
		"permissions":      []string{"completion.inline"},
		"commands":         []map[string]any{{"id": "other", "title": "Other"}},
		"inlineCompletion": map[string]any{"command": "complete"},
	}
	if _, err := ReadManifest(writeManifest(t, "bad-cmd", badCmd)); err == nil {
		t.Fatal("expected undeclared command error")
	}

	// Out-of-bounds debounceMs must be rejected.
	badDebounce := map[string]any{
		"id":               "bad-debounce",
		"name":             "Bad Debounce",
		"version":          "1.0.0",
		"apiVersion":       1,
		"command":          []string{"python3", "main.py"},
		"permissions":      []string{"completion.inline"},
		"commands":         []map[string]any{{"id": "complete", "title": "Complete"}},
		"inlineCompletion": map[string]any{"command": "complete", "debounceMs": 50},
	}
	if _, err := ReadManifest(writeManifest(t, "bad-debounce", badDebounce)); err == nil {
		t.Fatal("expected out-of-range debounce error")
	}

	// Toolbar button on inlineCompletion command must be rejected.
	withToolbar := map[string]any{
		"id":          "with-toolbar",
		"name":        "With Toolbar",
		"version":     "1.0.0",
		"apiVersion":  1,
		"command":     []string{"python3", "main.py"},
		"permissions": []string{"completion.inline"},
		"commands": []map[string]any{{
			"id":      "complete",
			"title":   "Complete",
			"toolbar": map[string]any{"location": "editor", "label": "AI"},
		}},
		"inlineCompletion": map[string]any{"command": "complete"},
	}
	if _, err := ReadManifest(writeManifest(t, "with-toolbar", withToolbar)); err == nil {
		t.Fatal("expected toolbar button rejection on inlineCompletion command")
	}
}

func TestValidateInlineCompletionResult(t *testing.T) {
	okRes := &InlineCompletionResult{Items: []InlineCompletionItem{{Text: "return err\r\n}"}}}
	if err := validateInlineCompletionResult(okRes); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if okRes.Items[0].Text != "return err\n}" {
		t.Fatalf("expected CRLF normalized to LF, got %q", okRes.Items[0].Text)
	}

	cases := []*InlineCompletionResult{
		{Items: []InlineCompletionItem{{Text: "1"}, {Text: "2"}, {Text: "3"}, {Text: "4"}}},
		{Items: []InlineCompletionItem{{Text: "bad\x1b[31m"}}},
		{Items: []InlineCompletionItem{{Text: "bad\x00nul"}}},
		{Items: []InlineCompletionItem{{Text: "bad\u200bzwsp"}}},
		{Items: []InlineCompletionItem{{Text: strings.Repeat("a", MaxInlineCompletionText+1)}}},
		{Items: []InlineCompletionItem{{Text: strings.Repeat("line\n", MaxInlineCompletionLines)}}},
	}
	for i, tc := range cases {
		if err := validateInlineCompletionResult(tc); err == nil {
			t.Errorf("case %d: expected validation error", i)
		}
	}
}

func TestRuntimeInvokeInlineCompletionAndPendingPoll(t *testing.T) {
	// Drive the runtime loop directly with a scripted fake worker so this test
	// runs fast and reliably inside any sandbox.
	var gotCaps []string
	var gotInv Invocation
	calls := 0
	worker := &fakeInlineWorker{
		onCall: func(method string, params any, out any) error {
			switch method {
			case "initialize":
				m := params.(map[string]any)
				for _, c := range m["capabilities"].([]string) {
					gotCaps = append(gotCaps, c)
				}
				raw, _ := json.Marshal(map[string]any{"protocolVersion": ProtocolVersion})
				return json.Unmarshal(raw, out)
			case "execute":
				calls++
				gotInv = params.(Invocation)
				var res map[string]any
				if calls == 1 {
					res = map[string]any{"pending": true}
				} else {
					res = map[string]any{"inlineCompletion": map[string]any{"items": []map[string]any{{"text": "fmt.Println(x)"}}}}
				}
				raw, _ := json.Marshal(res)
				return json.Unmarshal(raw, out)
			}
			return nil
		},
	}

	r := &runtime{
		entry: Entry{
			Manifest: Manifest{
				ID:          "fake-ic",
				Permissions: []string{InlineCompletion},
				Commands:    []Command{{ID: "complete", Title: "Complete"}},
				InlineCompletion: &InlineCompletionConfig{
					Command: "complete",
				},
			},
		},
		jobs:    make(chan callJob, 16),
		done:    make(chan struct{}),
		changed: func() {},
	}
	r.ctx, r.cancel = context.WithCancel(context.Background())
	defer r.cancel()
	r.status = Status{Entry: r.entry, State: Ready}

	// Simulate initialize check.
	var hello struct {
		ProtocolVersion int `json:"protocolVersion"`
	}
	if err := worker.call(context.Background(), "initialize", map[string]any{
		"protocolVersion": ProtocolVersion,
		"capabilities":    []string{"commands", "completion.inline.v1"},
	}, &hello); err != nil {
		t.Fatal(err)
	}
	if len(gotCaps) < 2 || gotCaps[1] != "completion.inline.v1" {
		t.Fatalf("unexpected capabilities: %+v", gotCaps)
	}

	// Verify busy rejection on invokeInlineCompletion.
	r.mu.Lock()
	r.status.State = Busy
	r.mu.Unlock()
	if _, err := r.invokeInlineCompletion(context.Background(), Invocation{Command: "complete"}); !errors.Is(err, ErrPluginBusy) {
		t.Fatalf("expected ErrPluginBusy when runtime busy, got %v", err)
	}

	// Verify two-step pending -> ready execution via worker.
	r.mu.Lock()
	r.status.State = Ready
	r.mu.Unlock()
	go func() {
		for job := range r.jobs {
			var res Result
			err := worker.call(job.ctx, "execute", job.invocation, &res)
			if err == nil && res.InlineCompletion != nil {
				err = validateInlineCompletionResult(res.InlineCompletion)
			}
			r.mu.Lock()
			r.inFlight--
			r.mu.Unlock()
			job.result <- callResult{result: res, err: err}
		}
	}()

	reqCtx := InlineCompletionContext{Path: "/app/main.go", Language: "go", Version: 3, Line: 10, Column: 4, Prefix: "func main() {\n\t", Suffix: "\n}", TriggerKind: "auto", RequestID: 9}
	res1, err := r.invokeInlineCompletion(context.Background(), Invocation{Command: "complete", InlineCompletion: &reqCtx})
	if err != nil || !res1.Pending {
		t.Fatalf("expected pending=true on first call, got res=%+v err=%v", res1, err)
	}
	if gotInv.Document != nil || gotInv.InlineCompletion == nil || gotInv.InlineCompletion.RequestID != 9 {
		t.Fatalf("expected bounded inlineCompletion context without full document, got %+v", gotInv)
	}
	res2, err := r.invokeInlineCompletion(context.Background(), Invocation{Command: "complete", InlineCompletion: &reqCtx})
	if err != nil || res2.Pending || res2.InlineCompletion == nil || len(res2.InlineCompletion.Items) != 1 || res2.InlineCompletion.Items[0].Text != "fmt.Println(x)" {
		t.Fatalf("unexpected second call result: res=%+v err=%v", res2, err)
	}
}

type fakeInlineWorker struct {
	onCall func(method string, params any, out any) error
}

func (f *fakeInlineWorker) call(_ context.Context, method string, params, out any) error {
	return f.onCall(method, params, out)
}
func (f *fakeInlineWorker) ping(context.Context) error { return nil }
func (f *fakeInlineWorker) stop()                      {}
func (f *fakeInlineWorker) doneChan() <-chan struct{}  { return nil }
func (f *fakeInlineWorker) faultChan() <-chan error    { return nil }
func (f *fakeInlineWorker) logString() string          { return "" }
