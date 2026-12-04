package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Sunmedalia/SunBook/sdk/go/sunbookplugin"
)

func execTextTools(t *testing.T, p *sunbookplugin.Plugin, command string, doc *sunbookplugin.Document) (sunbookplugin.Result, *sunbookplugin.Error) {
	t.Helper()
	payload := map[string]any{"command": command}
	if doc != nil {
		payload["document"] = doc
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	got, rpcErr := p.Dispatch("execute", raw)
	if rpcErr != nil {
		return sunbookplugin.Result{}, rpcErr
	}
	return got.(sunbookplugin.Result), nil
}

func TestWordCountAndUppercaseUnicodeSelections(t *testing.T) {
	p := newPlugin()
	initRaw, _ := json.Marshal(map[string]any{"protocolVersion": 1})
	if _, err := p.Dispatch("initialize", initRaw); err != nil {
		t.Fatalf("initialize failed: %v", err)
	}

	if _, err := execTextTools(t, p, "word-count", nil); err == nil {
		t.Fatal("expected error when no document is open")
	}

	doc := &sunbookplugin.Document{
		Path:    "/tmp/note.txt",
		Version: 1,
		Text:    "中 hello\nworld 👩‍💻",
		Selections: []sunbookplugin.Position{
			{Anchor: 9, Head: 4},   // reversed selection over "hello"
			{Anchor: 10, Head: 15}, // "world"
		},
	}

	wc, err := execTextTools(t, p, "word-count", doc)
	if err != nil {
		t.Fatalf("word-count failed: %v", err)
	}
	for _, want := range []string{"Words: 4", "Lines: 2", "UTF-8 bytes: 27"} {
		if !strings.Contains(wc.Body, want) {
			t.Fatalf("word-count body missing %q:\n%s", want, wc.Body)
		}
	}

	up, err := execTextTools(t, p, "uppercase-selection", doc)
	if err != nil {
		t.Fatalf("uppercase-selection failed: %v", err)
	}
	if len(up.Edits) != 2 || up.Edits[0] != (sunbookplugin.Edit{Start: 4, End: 9, Text: "HELLO"}) || up.Edits[1] != (sunbookplugin.Edit{Start: 10, End: 15, Text: "WORLD"}) {
		t.Fatalf("unexpected edits: %+v", up.Edits)
	}

	emptySel := &sunbookplugin.Document{Text: "hello", Selections: []sunbookplugin.Position{{Anchor: 2, Head: 2}}}
	msgRes, err := execTextTools(t, p, "uppercase-selection", emptySel)
	if err != nil || len(msgRes.Edits) != 0 || !strings.Contains(msgRes.Message, "Select text") {
		t.Fatalf("unexpected empty-selection result: %+v err=%v", msgRes, err)
	}
}

func TestFullUnicodeUppercaseExpansions(t *testing.T) {
	p := newPlugin()
	initRaw, _ := json.Marshal(map[string]any{"protocolVersion": 1})
	if _, err := p.Dispatch("initialize", initRaw); err != nil {
		t.Fatalf("initialize failed: %v", err)
	}

	// Verify German sharp s (ß -> SS), typographic ligatures (ﬃ -> FFI, ﬀ -> FF, ﬆ -> ST),
	// Armenian ligature (և -> ԵՒ), and original UTF-8 byte range preservation.
	prefix := "中 "
	target := "Straße ﬃ ﬀ ﬁ ﬂ ﬄ ﬅ ﬆ և"
	suffix := " 👩‍💻"
	fullText := prefix + target + suffix
	start := len(prefix)
	end := start + len(target)

	res, err := execTextTools(t, p, "uppercase-selection", &sunbookplugin.Document{
		Path:       "/tmp/unicode.txt",
		Version:    2,
		Text:       fullText,
		Selections: []sunbookplugin.Position{{Anchor: end, Head: start}},
	})
	if err != nil {
		t.Fatalf("uppercase-selection failed: %v", err)
	}
	wantText := "STRASSE FFI FF FI FL FFL ST ST ԵՒ"
	if len(res.Edits) != 1 || res.Edits[0] != (sunbookplugin.Edit{Start: start, End: end, Text: wantText}) {
		t.Fatalf("unexpected full-unicode edit: got %+v, want {Start:%d End:%d Text:%q}", res.Edits, start, end, wantText)
	}
}
