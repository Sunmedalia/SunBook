package lsp

import (
	"encoding/json"
	"testing"
)

func TestParseCodeActionsHandlesActionsCommandsAndNull(t *testing.T) {
	if got, err := ParseCodeActions(json.RawMessage("null")); err != nil || len(got) != 0 {
		t.Fatalf("null = %v, %v", got, err)
	}
	raw := json.RawMessage(`[
		{"title":"Fix import","kind":"quickfix","isPreferred":true,"edit":{"changes":{"file:///a.go":[{"range":{"start":{"line":0,"character":0},"end":{"line":0,"character":0}},"newText":"import \"fmt\"\n"}]}}},
		{"title":"Organize imports","kind":"source.organizeImports","data":{"uri":"file:///a.go"}},
		{"title":"Run server command","command":"gopls.tidy","arguments":["file:///a.go"]}
	]`)
	actions, err := ParseCodeActions(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(actions) != 3 {
		t.Fatalf("got %d actions, want 3", len(actions))
	}
	if !actions[0].IsPreferred || actions[0].Edit == nil || actions[0].Kind != "quickfix" {
		t.Fatalf("unexpected first action: %+v", actions[0])
	}
	if actions[1].Edit != nil || len(actions[1].Data) == 0 {
		t.Fatalf("unexpected lazy action: %+v", actions[1])
	}
	if actions[2].Command == nil || actions[2].Command.Command != "gopls.tidy" || actions[2].Title != "Run server command" {
		t.Fatalf("unexpected command action: %+v", actions[2])
	}
}

func TestParseDocumentSymbolsHierarchicalAndFlat(t *testing.T) {
	hier := json.RawMessage(`[
		{
			"name":"App",
			"kind":23,
			"range":{"start":{"line":1,"character":0},"end":{"line":20,"character":1}},
			"selectionRange":{"start":{"line":1,"character":5},"end":{"line":1,"character":8}},
			"children":[
				{
					"name":"Run",
					"detail":"() error",
					"kind":6,
					"range":{"start":{"line":5,"character":0},"end":{"line":10,"character":1}},
					"selectionRange":{"start":{"line":5,"character":14},"end":{"line":5,"character":17}}
				}
			]
		}
	]`)
	syms, err := ParseDocumentSymbols(hier)
	if err != nil {
		t.Fatal(err)
	}
	if len(syms) != 2 {
		t.Fatalf("got %d symbols, want 2", len(syms))
	}
	if syms[0].Name != "App" || syms[0].Container != "" || syms[0].Range.Start != (Position{1, 5}) || SymbolKindName(syms[0].Kind) != "Struct" {
		t.Fatalf("unexpected parent symbol: %+v", syms[0])
	}
	if syms[1].Name != "Run" || syms[1].Container != "App" || syms[1].Detail != "() error" || SymbolKindName(syms[1].Kind) != "Method" {
		t.Fatalf("unexpected child symbol: %+v", syms[1])
	}

	flat := json.RawMessage(`[
		{"name":"main","kind":12,"containerName":"pkg","location":{"uri":"file:///a.go","range":{"start":{"line":3,"character":5},"end":{"line":3,"character":9}}}}
	]`)
	flatSyms, err := ParseDocumentSymbols(flat)
	if err != nil || len(flatSyms) != 1 || flatSyms[0].Container != "pkg" || flatSyms[0].Range.Start != (Position{3, 5}) {
		t.Fatalf("unexpected flat symbols: %+v err=%v", flatSyms, err)
	}
}

func TestSupportsCodeActionResolve(t *testing.T) {
	c := &Client{Capabilities: map[string]json.RawMessage{"codeActionProvider": json.RawMessage(`true`)}}
	if c.SupportsCodeActionResolve() {
		t.Fatal("boolean capability should not advertise resolve")
	}
	c.Capabilities["codeActionProvider"] = json.RawMessage(`{"resolveProvider":true}`)
	if !c.SupportsCodeActionResolve() {
		t.Fatal("resolveProvider:true should be detected")
	}
}
