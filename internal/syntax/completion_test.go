package syntax

import "testing"

func TestCompletionSymbolsGo(t *testing.T) {
	src := `package main

const DefaultTimeout = 30

type ServerConfig struct {
	Host string
	Port int
}

type Runner interface {
	Start() error
}

func (s *ServerConfig) Address() string {
	resultAddr := s.Host
	return resultAddr
}

func buildServer(cfg ServerConfig) error {
	return nil
}
`
	doc := Open("server.go", []byte(src))
	if doc == nil {
		t.Fatal("failed to open Go syntax doc")
	}
	defer doc.Close()

	syms := doc.CompletionSymbols()
	byName := map[string]CompletionSymbol{}
	for _, s := range syms {
		byName[s.Name] = s
	}
	checks := map[string]int{
		"DefaultTimeout": kindConstant,
		"ServerConfig":   kindStruct,
		"Runner":         kindInterface,
		"Address":        kindMethod,
		"buildServer":    kindFunction,
		"resultAddr":     kindVariable,
	}
	for name, wantKind := range checks {
		got, ok := byName[name]
		if !ok {
			t.Errorf("missing expected Go symbol %q in %+v", name, syms)
			continue
		}
		if got.Kind != wantKind {
			t.Errorf("symbol %q kind = %d, want %d", name, got.Kind, wantKind)
		}
	}
}

func TestCompletionSymbolsPythonAndRust(t *testing.T) {
	pySrc := `class WorkerPool:
    def dispatch_task(self, payload):
        active_count = 1
        return active_count
`
	pyDoc := Open("pool.py", []byte(pySrc))
	if pyDoc == nil {
		t.Fatal("failed to open Python syntax doc")
	}
	defer pyDoc.Close()
	pyNames := map[string]bool{}
	for _, s := range pyDoc.CompletionSymbols() {
		pyNames[s.Name] = true
	}
	for _, want := range []string{"WorkerPool", "dispatch_task", "active_count"} {
		if !pyNames[want] {
			t.Errorf("missing Python symbol %q", want)
		}
	}

	rsSrc := `struct CacheEntry {
    key: String,
}
fn lookup_entry(name: &str) -> bool {
    let matched = true;
    matched
}
`
	rsDoc := Open("cache.rs", []byte(rsSrc))
	if rsDoc == nil {
		t.Fatal("failed to open Rust syntax doc")
	}
	defer rsDoc.Close()
	rsNames := map[string]bool{}
	for _, s := range rsDoc.CompletionSymbols() {
		rsNames[s.Name] = true
	}
	for _, want := range []string{"CacheEntry", "lookup_entry", "matched"} {
		if !rsNames[want] {
			t.Errorf("missing Rust symbol %q", want)
		}
	}
}

func TestKeywordsAndLanguageID(t *testing.T) {
	if got := LanguageID("app.tsx"); got != "tsx" {
		t.Fatalf("LanguageID(app.tsx) = %q, want tsx", got)
	}
	if got := LanguageID("Makefile"); got != "makefile" {
		t.Fatalf("LanguageID(Makefile) = %q, want makefile", got)
	}
	for _, path := range []string{"main.go", "script.py", "mod.rs", "app.tsx", "main.c", "run.sh"} {
		if kws := KeywordsForPath(path); len(kws) == 0 {
			t.Errorf("expected non-empty keywords for %s", path)
		}
	}
}
