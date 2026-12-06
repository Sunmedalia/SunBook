package lsp

import (
	"encoding/json"
	"testing"
)

func TestParseInlayHintsStringAndLabelParts(t *testing.T) {
	raw := json.RawMessage(`[
		{
			"position": {"line": 2, "character": 8},
			"label": "x:",
			"kind": 2,
			"paddingRight": true
		},
		{
			"position": {"line": 5, "character": 12},
			"label": [{"value": ": "}, {"value": "int"}],
			"kind": 1,
			"paddingLeft": true,
			"tooltip": {"kind": "markdown", "value": "inferred type"}
		},
		{
			"position": {"line": 6, "character": 0},
			"label": ""
		}
	]`)
	hints, err := ParseInlayHints(raw)
	if err != nil {
		t.Fatalf("ParseInlayHints: %v", err)
	}
	if len(hints) != 2 {
		t.Fatalf("got %d hints, want 2: %+v", len(hints), hints)
	}
	if hints[0].Label != "x:" || hints[0].Kind != InlayHintKindParameter || !hints[0].PaddingRight || hints[0].Position != (Position{Line: 2, Character: 8}) {
		t.Fatalf("unexpected hint[0]: %+v", hints[0])
	}
	if hints[1].Label != ": int" || hints[1].Kind != InlayHintKindType || !hints[1].PaddingLeft || hints[1].Tooltip != "inferred type" {
		t.Fatalf("unexpected hint[1]: %+v", hints[1])
	}

	empty, err := ParseInlayHints(json.RawMessage(`null`))
	if err != nil || len(empty) != 0 {
		t.Fatalf("null inlayHints: %+v err=%v", empty, err)
	}
}

func TestDynamicWatchedFilesRegistrationAndGlobMatching(t *testing.T) {
	c := &Client{root: "/repo"}
	reg := json.RawMessage(`{
		"registrations": [{
			"id": "watch-go",
			"method": "workspace/didChangeWatchedFiles",
			"registerOptions": {
				"watchers": [
					{"globPattern": "**/*.{go,mod}", "kind": 7},
					{"globPattern": {"baseUri": "file:///repo/sub", "pattern": "*.toml"}, "kind": 2}
				]
			}
		}]
	}`)
	c.registerCapability(reg)
	if !c.HasWatchedFiles() {
		t.Fatal("expected registered watched files")
	}
	if !c.MatchesWatchedFile("/repo/pkg/main.go", FileChangeCreated) {
		t.Fatal("expected **/*.{go,mod} to match /repo/pkg/main.go")
	}
	if !c.MatchesWatchedFile("/repo/go.mod", FileChangeChanged) {
		t.Fatal("expected **/*.{go,mod} to match /repo/go.mod")
	}
	if c.MatchesWatchedFile("/repo/README.md", FileChangeChanged) {
		t.Fatal("unexpected match on /repo/README.md")
	}
	if !c.MatchesWatchedFile("/repo/sub/Cargo.toml", FileChangeChanged) {
		t.Fatal("expected RelativePattern *.toml to match on Change")
	}
	if c.MatchesWatchedFile("/repo/sub/Cargo.toml", FileChangeDeleted) {
		t.Fatal("kind=2 (Change only) should not match Delete")
	}

	c.unregisterCapability(json.RawMessage(`{"unregisterations": [{"id": "watch-go", "method": "workspace/didChangeWatchedFiles"}]}`))
	if c.HasWatchedFiles() {
		t.Fatal("expected watchers cleared after unregisterCapability")
	}
}
