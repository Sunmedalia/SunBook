package syntax

import (
	"fmt"
	"strings"
	"testing"
)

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
	for _, path := range []string{"main.go", "script.py", "mod.rs", "app.tsx", "main.c", "run.sh", "App.java", "Main.kt"} {
		if kws := KeywordsForPath(path); len(kws) == 0 {
			t.Errorf("expected non-empty keywords for %s", path)
		}
	}
}

func TestCompletionSymbolsGoFieldsInterfacesAndLargeFile(t *testing.T) {
	var sb strings.Builder
	sb.WriteString("package main\n\n")
	sb.WriteString("// 注释里的中文词和 CommentNoiseWord 不应被提取\n")
	sb.WriteString("type BaseMeta struct { CreatedAt int64 }\n")
	sb.WriteString("type ServerConfig struct {\n\tBaseMeta\n\tHost, Port string\n}\n")
	sb.WriteString("type Runner interface {\n\tStart() error\n\tShutdown() error\n}\n")
	sb.WriteString("var GlobalAlpha, GlobalBeta = 1, 2\n")
	// Add >300 filler functions (~10000+ AST nodes) to ensure large files do not
	// truncate trailing structs, fields, or methods.
	for i := 0; i < 320; i++ {
		fmt.Fprintf(&sb, "func fillerFunc%d(arg int) int {\n\tx := arg + 1 + 2 + 3\n\ty := x * 2\n\treturn y + arg\n}\n", i)
	}
	sb.WriteString("func (cfg *ServerConfig) ComputeEndpoint() string {\n\t_ = \"StringLiteralNoiseWord\"\n\treturn cfg.Host + cfg.RemoteAddr()\n}\n")

	doc := Open("large_server.go", []byte(sb.String()))
	if doc == nil {
		t.Fatal("failed to open large Go syntax doc")
	}
	defer doc.Close()

	syms := doc.CompletionSymbols()
	byName := make(map[string]CompletionSymbol, len(syms))
	for _, s := range syms {
		byName[s.Name] = s
	}

	for _, want := range []string{"Host", "Port", "BaseMeta", "Start", "Shutdown", "GlobalAlpha", "GlobalBeta", "ComputeEndpoint", "RemoteAddr"} {
		sym, ok := byName[want]
		if !ok {
			t.Errorf("missing expected Go symbol %q in large file", want)
			continue
		}
		if want != "GlobalAlpha" && want != "GlobalBeta" && !sym.IsMember {
			t.Errorf("expected symbol %q to be marked IsMember=true", want)
		}
	}
	if !byName["Host"].HasOwner("ServerConfig") || !byName["Host"].HasOwner("cfg") {
		t.Errorf("expected Host to have ServerConfig and propagated receiver cfg owners, got %+v", byName["Host"])
	}
	if !byName["ComputeEndpoint"].HasOwner("ServerConfig") || !byName["ComputeEndpoint"].HasOwner("cfg") {
		t.Errorf("expected ComputeEndpoint to have ServerConfig and cfg owners, got %+v", byName["ComputeEndpoint"])
	}
	if byName["RemoteAddr"].Kind != kindMethod {
		t.Errorf("expected cfg.RemoteAddr() selector call to be kindMethod, got %d", byName["RemoteAddr"].Kind)
	}
	if _, bad := byName["CommentNoiseWord"]; bad {
		t.Error("comment word leaked into AST CompletionSymbols")
	}
	if _, bad := byName["StringLiteralNoiseWord"]; bad {
		t.Error("string literal word leaked into AST CompletionSymbols")
	}
}

func TestCompletionSymbolsPythonTypeScriptRustAndC(t *testing.T) {
	pySrc := `# CommentNoisePy
class ConnectionPool:
    max_idle = 10
    def __init__(self, host):
        """DocstringNoiseWord"""
        self.endpoint_host = host
    def acquire_conn(self):
        return self.endpoint_host.strip()
`
	pyDoc := Open("pool.py", []byte(pySrc))
	if pyDoc == nil {
		t.Fatal("failed to open Python doc")
	}
	defer pyDoc.Close()
	pyMap := map[string]CompletionSymbol{}
	for _, s := range pyDoc.CompletionSymbols() {
		pyMap[s.Name] = s
	}
	for _, want := range []string{"ConnectionPool", "max_idle", "endpoint_host", "acquire_conn", "strip"} {
		if _, ok := pyMap[want]; !ok {
			t.Errorf("missing Python symbol %q in %+v", want, pyMap)
		}
	}
	if !pyMap["endpoint_host"].IsMember || !pyMap["endpoint_host"].HasOwner("self") || !pyMap["endpoint_host"].HasOwner("ConnectionPool") {
		t.Errorf("unexpected Python self attribute metadata: %+v", pyMap["endpoint_host"])
	}
	if pyMap["acquire_conn"].Kind != kindMethod || !pyMap["acquire_conn"].IsMember {
		t.Errorf("expected acquire_conn to be method member, got %+v", pyMap["acquire_conn"])
	}
	if _, bad := pyMap["DocstringNoiseWord"]; bad {
		t.Error("Python docstring word leaked into AST symbols")
	}

	tsSrc := `interface UserStore {
  readonly userName: string;
  findById(id: string): Promise<string>;
}
enum StatusCode {
  Ready = 1,
}
class MemoryStore {
  cacheSize = 64;
  loadEntry(key: string) {
    this.dynamicField = key;
    return this.findById(key);
  }
}
`
	tsDoc := Open("store.ts", []byte(tsSrc))
	if tsDoc == nil {
		t.Fatal("failed to open TS doc")
	}
	defer tsDoc.Close()
	tsMap := map[string]CompletionSymbol{}
	for _, s := range tsDoc.CompletionSymbols() {
		tsMap[s.Name] = s
	}
	for _, want := range []string{"UserStore", "userName", "findById", "StatusCode", "Ready", "MemoryStore", "cacheSize", "loadEntry", "dynamicField"} {
		if _, ok := tsMap[want]; !ok {
			t.Errorf("missing TypeScript symbol %q", want)
		}
	}
	if !tsMap["findById"].IsMember || tsMap["findById"].Kind != kindMethod {
		t.Errorf("expected TS interface method_signature findById as method member, got %+v", tsMap["findById"])
	}

	rsSrc := `trait Executor {
    fn execute_plan(&self);
}
enum JobState {
    Queued,
    Running,
}
struct Worker {
    worker_id: u64,
}
impl Worker {
    fn drain_queue(&self) {
        self.worker_id.to_string();
    }
}
`
	rsDoc := Open("worker.rs", []byte(rsSrc))
	if rsDoc == nil {
		t.Fatal("failed to open Rust doc")
	}
	defer rsDoc.Close()
	rsMap := map[string]CompletionSymbol{}
	for _, s := range rsDoc.CompletionSymbols() {
		rsMap[s.Name] = s
	}
	for _, want := range []string{"Executor", "execute_plan", "JobState", "Queued", "Running", "Worker", "worker_id", "drain_queue", "to_string"} {
		if _, ok := rsMap[want]; !ok {
			t.Errorf("missing Rust symbol %q", want)
		}
	}
	if !rsMap["execute_plan"].IsMember || rsMap["execute_plan"].Kind != kindMethod {
		t.Errorf("expected Rust trait method execute_plan as method member, got %+v", rsMap["execute_plan"])
	}
	if !rsMap["drain_queue"].HasOwner("Worker") || !rsMap["drain_queue"].HasOwner("self") {
		t.Errorf("expected Rust impl method owners Worker/self, got %+v", rsMap["drain_queue"])
	}

	cSrc := `typedef struct Node {
    int *value_ptr;
    char label_buf[32];
} Node;
void destroy_node(Node *node);
void touch(Node *node) {
    node->value_ptr = 0;
}
`
	cDoc := Open("node.c", []byte(cSrc))
	if cDoc == nil {
		t.Fatal("failed to open C doc")
	}
	defer cDoc.Close()
	cMap := map[string]CompletionSymbol{}
	for _, s := range cDoc.CompletionSymbols() {
		cMap[s.Name] = s
	}
	for _, want := range []string{"Node", "value_ptr", "label_buf", "destroy_node"} {
		if _, ok := cMap[want]; !ok {
			t.Errorf("missing C symbol %q in %+v", want, cMap)
		}
	}
	if !cMap["value_ptr"].IsMember || !cMap["label_buf"].IsMember {
		t.Errorf("expected C struct pointer/array fields to be IsMember=true: %+v / %+v", cMap["value_ptr"], cMap["label_buf"])
	}
}

func TestScanCodeIdentifiersDeclarationsAndLanguageFamilies(t *testing.T) {
	if !SameLanguageFamily("a.ts", "b.tsx") || !SameLanguageFamily("a.c", "b.hpp") {
		t.Fatal("expected compatible TS/JS and C/C++ language families")
	}
	if SameLanguageFamily("main.go", "README.md") || SameLanguageFamily("main.go", "config.json") || SameLanguageFamily("main.go", "app.py") {
		t.Fatal("unrelated/prose files must not share a language family with code files")
	}
	if IsCodeLanguage("README.md") || IsCodeLanguage("config.json") || IsCodeLanguage("notes.txt") {
		t.Fatal("markdown/json/txt must not be classified as cross-file code languages")
	}

	javaSrc := `// 这是中文注释 IgnoreLineCommentWord
/* IgnoreBlockCommentWord */
public class OrderService {
    private String orderCode;
    public String fetchOrder() {
        String msg = "IgnoreStringLiteralWord";
        return this.orderCode.trim();
    }
}
`
	seen := map[string]bool{}
	members := map[string]bool{}
	ScanCodeIdentifiers("OrderService.java", javaSrc, 0, -1, -1, func(word string, _ int, isMember, _ bool, _ string) {
		seen[word] = true
		if isMember {
			members[word] = true
		}
	})
	for _, forbidden := range []string{"IgnoreLineCommentWord", "IgnoreBlockCommentWord", "IgnoreStringLiteralWord", "这是中文注释"} {
		if seen[forbidden] {
			t.Errorf("forbidden comment/string/CJK token %q leaked from ScanCodeIdentifiers", forbidden)
		}
	}
	if !members["orderCode"] || !members["trim"] {
		t.Errorf("expected Java member accesses orderCode and trim, got %+v", members)
	}

	decls := ScanCodeDeclarations("OrderService.java", []byte(javaSrc))
	declMap := map[string]CompletionSymbol{}
	for _, d := range decls {
		declMap[d.Name] = d
	}
	for _, want := range []string{"OrderService", "orderCode", "fetchOrder", "trim"} {
		if _, ok := declMap[want]; !ok {
			t.Errorf("missing Java declaration/member %q in %+v", want, decls)
		}
	}
}

func TestScanCodeLexStateAndNonCodeRangesAcrossBoundary(t *testing.T) {
	// Block comment crossing a window boundary in Go.
	prefix := "package main\n/* " + strings.Repeat("pad ", 40) + "\n"
	window := "ReviewLeakIdentifier still inside comment */\nfunc RealVisibleFunc() {}\n"
	st := ScanCodeLexState("main.go", prefix)
	if st.Kind != LexStateBlockComment {
		t.Fatalf("expected LexStateBlockComment, got %+v", st)
	}
	seen := map[string]bool{}
	ScanCodeIdentifiersWithState("main.go", window, st, len(prefix), -1, -1, func(word string, _ int, _, _ bool, _ string) {
		seen[word] = true
	})
	if seen["ReviewLeakIdentifier"] {
		t.Fatal("block comment token crossing window boundary leaked into identifiers")
	}
	if !seen["RealVisibleFunc"] {
		t.Fatal("expected RealVisibleFunc after closing block comment")
	}

	// Go raw backtick string crossing a window boundary.
	rawPrefix := "package main\nvar s = `\n"
	rawWin := "RawStringLeakToken\n`\nvar RealAfterRaw = 1\n"
	rawSt := ScanCodeLexState("main.go", rawPrefix)
	if rawSt.Kind != LexStateBacktickString {
		t.Fatalf("expected LexStateBacktickString, got %+v", rawSt)
	}
	rawSeen := map[string]bool{}
	ScanCodeIdentifiersWithState("main.go", rawWin, rawSt, len(rawPrefix), -1, -1, func(word string, _ int, _, _ bool, _ string) {
		rawSeen[word] = true
	})
	if rawSeen["RawStringLeakToken"] || !rawSeen["RealAfterRaw"] {
		t.Fatalf("unexpected raw-string boundary scan result: %+v", rawSeen)
	}

	// Python triple-quoted docstring crossing a window boundary.
	pyPrefix := "def f():\n    \"\"\"doc start\n"
	pyWin := "    DocstringLeakToken\n    \"\"\"\n    real_py_var = 1\n"
	pySt := ScanCodeLexState("mod.py", pyPrefix)
	if pySt.Kind != LexStateTripleDoubleString {
		t.Fatalf("expected LexStateTripleDoubleString, got %+v", pySt)
	}
	pySeen := map[string]bool{}
	ScanCodeIdentifiersWithState("mod.py", pyWin, pySt, len(pyPrefix), -1, -1, func(word string, _ int, _, _ bool, _ string) {
		pySeen[word] = true
	})
	if pySeen["DocstringLeakToken"] || !pySeen["real_py_var"] {
		t.Fatalf("unexpected Python docstring boundary scan result: %+v", pySeen)
	}

	// Rust nested block comments crossing a window boundary.
	rsPrefix := "/* outer /* inner\n"
	rsWin := "stillInner */ StillOuterLeak */\nfn real_rust_fn() {}\n"
	rsSt := ScanCodeLexState("lib.rs", rsPrefix)
	if rsSt.Kind != LexStateBlockComment || rsSt.BlockCommentDepth != 2 {
		t.Fatalf("expected Rust nested block comment depth 2, got %+v", rsSt)
	}
	rsSeen := map[string]bool{}
	ScanCodeIdentifiersWithState("lib.rs", rsWin, rsSt, len(rsPrefix), -1, -1, func(word string, _ int, _, _ bool, _ string) {
		rsSeen[word] = true
	})
	if rsSeen["StillOuterLeak"] || !rsSeen["real_rust_fn"] {
		t.Fatalf("unexpected Rust nested block comment scan result: %+v", rsSeen)
	}

	// Tree-sitter NonCodeRanges excludes template literal text while keeping ${expr} as code.
	jsSrc := "const msg = `TemplateTextNoise ${realExprVar} MoreNoise`;\n"
	jsDoc := Open("app.js", []byte(jsSrc))
	if jsDoc == nil {
		t.Fatal("failed to open JS doc")
	}
	defer jsDoc.Close()
	ranges := jsDoc.NonCodeRanges(0, len(jsSrc))
	inRanges := func(substr string) bool {
		idx := strings.Index(jsSrc, substr)
		if idx < 0 {
			t.Fatalf("missing %q", substr)
		}
		for _, r := range ranges {
			if idx >= r.Start && idx < r.End {
				return true
			}
		}
		return false
	}
	if !inRanges("TemplateTextNoise") || !inRanges("MoreNoise") {
		t.Fatalf("expected template literal text inside NonCodeRanges, got %+v", ranges)
	}
	if inRanges("realExprVar") {
		t.Fatalf("expected template interpolation expression realExprVar outside NonCodeRanges, got %+v", ranges)
	}
}

func TestCompletionSymbolsGoSharedFieldMultiOwnerAndCMultiDeclarator(t *testing.T) {
	goSrc := `package demo

type Request struct {
	ID string
}

type Response struct {
	ID string
}

func (req *Request) Validate() error { return nil }
func (resp *Response) Send() error { return nil }
`
	goDoc := Open("models.go", []byte(goSrc))
	if goDoc == nil {
		t.Fatal("failed to open Go doc")
	}
	defer goDoc.Close()
	goMap := map[string]CompletionSymbol{}
	for _, s := range goDoc.CompletionSymbols() {
		goMap[s.Name] = s
	}
	idSym, ok := goMap["ID"]
	if !ok {
		t.Fatal("missing shared field ID")
	}
	if !idSym.HasOwner("Request") || !idSym.HasOwner("Response") || !idSym.HasOwner("req") || !idSym.HasOwner("resp") {
		t.Fatalf("expected shared field ID to propagate receivers from ALL owning types, got %+v", idSym)
	}

	cSrc := `struct Pair {
	int plain, *prev, *next, items[8];
};
`
	cDoc := Open("pair.c", []byte(cSrc))
	if cDoc == nil {
		t.Fatal("failed to open C doc")
	}
	defer cDoc.Close()
	cMap := map[string]CompletionSymbol{}
	for _, s := range cDoc.CompletionSymbols() {
		cMap[s.Name] = s
	}
	for _, want := range []string{"plain", "prev", "next", "items"} {
		sym, ok := cMap[want]
		if !ok || !sym.IsMember {
			t.Fatalf("expected C struct field %q as IsMember=true, got %+v (all=%+v)", want, sym, cMap)
		}
	}
}

func TestScanCodeMultiLanguageLexRulesAndDeclarations(t *testing.T) {
	// Lua: // is floor division (NOT a line comment), while --[[ ... ]] is a block comment.
	luaSrc := "--[[ LuaBlockCommentNoise ]]\nlocal mid = (leftVal + rightVal) // divisorVal\n-- LuaLineNoise\n"
	luaSeen := map[string]bool{}
	ScanCodeIdentifiers("math.lua", luaSrc, 0, -1, -1, func(word string, _ int, _, _ bool, _ string) {
		luaSeen[word] = true
	})
	if luaSeen["LuaBlockCommentNoise"] || luaSeen["LuaLineNoise"] {
		t.Fatalf("Lua comment leaked: %+v", luaSeen)
	}
	if !luaSeen["divisorVal"] || !luaSeen["leftVal"] || !luaSeen["rightVal"] {
		t.Fatalf("Lua // floor division must not swallow trailing code: %+v", luaSeen)
	}

	// Java 15+ text block """...""" across window boundary must not leak.
	javaPrefix := "class Sql {\n  String q = \"\"\"\n    PrefixBlockNoise\n"
	javaWin := "    JavaTextBlockLeakToken\n  \"\"\";\n  int realJavaField = 1;\n}\n"
	javaSt := ScanCodeLexState("Sql.java", javaPrefix)
	if javaSt.Kind != LexStateTripleDoubleString {
		t.Fatalf("expected LexStateTripleDoubleString for Java text block, got %+v", javaSt)
	}
	javaSeen := map[string]bool{}
	ScanCodeIdentifiersWithState("Sql.java", javaWin, javaSt, len(javaPrefix), -1, -1, func(word string, _ int, _, _ bool, _ string) {
		javaSeen[word] = true
	})
	if javaSeen["JavaTextBlockLeakToken"] || !javaSeen["realJavaField"] {
		t.Fatalf("unexpected Java text-block boundary scan: %+v", javaSeen)
	}

	// JS/TS nested template literals inside ${...} must not invert lexical state.
	jsSrc := "const msg = `OuterNoise ${wrap(`InnerNoise`)} ${realInterpVar} TrailingNoise`;\nconst realAfterTemplate = 1;\n"
	jsSeen := map[string]bool{}
	ScanCodeIdentifiers("app.ts", jsSrc, 0, -1, -1, func(word string, _ int, _, _ bool, _ string) {
		jsSeen[word] = true
	})
	for _, bad := range []string{"OuterNoise", "InnerNoise", "TrailingNoise"} {
		if jsSeen[bad] {
			t.Fatalf("JS template literal noise %q leaked: %+v", bad, jsSeen)
		}
	}
	for _, good := range []string{"wrap", "realInterpVar", "realAfterTemplate"} {
		if !jsSeen[good] {
			t.Fatalf("expected JS identifier %q outside/inside interpolation, got %+v", good, jsSeen)
		}
	}

	// Continued single-line double-quoted string with trailing backslash across window boundary.
	cPrefix := "const char *s = \"line1 \\\n"
	cWin := "ContinuedStringLeak\";\nint realAfterContinue = 1;\n"
	cSt := ScanCodeLexState("str.c", cPrefix)
	if cSt.Kind != LexStateDoubleString {
		t.Fatalf("expected LexStateDoubleString for continued string, got %+v", cSt)
	}
	cSeen := map[string]bool{}
	ScanCodeIdentifiersWithState("str.c", cWin, cSt, len(cPrefix), -1, -1, func(word string, _ int, _, _ bool, _ string) {
		cSeen[word] = true
	})
	if cSeen["ContinuedStringLeak"] || !cSeen["realAfterContinue"] {
		t.Fatalf("unexpected continued-string boundary scan: %+v", cSeen)
	}

	// ScanCodeDeclarations must NOT mark Java local variables, RHS values, or plain calls as IsMember.
	javaDeclSrc := `public class OrderService {
    private String orderCode;
    public String fetchOrder(int paramId) {
        int localCount = 0;
        localCount = rhsValue;
        helperCall(innerCall(localCount));
        return this.orderCode.trim();
    }
}
`
	decls := ScanCodeDeclarations("OrderService.java", []byte(javaDeclSrc))
	declMap := map[string]CompletionSymbol{}
	for _, d := range decls {
		declMap[d.Name] = d
	}
	if !declMap["orderCode"].IsMember || !declMap["orderCode"].HasOwner("OrderService") {
		t.Fatalf("expected orderCode to be member of OrderService, got %+v", declMap["orderCode"])
	}
	if !declMap["fetchOrder"].IsMember || !declMap["fetchOrder"].HasOwner("OrderService") {
		t.Fatalf("expected fetchOrder to be member of OrderService, got %+v", declMap["fetchOrder"])
	}
	for _, nonMember := range []string{"localCount", "rhsValue", "paramId", "helperCall", "innerCall"} {
		if sym, ok := declMap[nonMember]; ok && sym.IsMember {
			t.Fatalf("non-member %q must not be marked IsMember=true: %+v", nonMember, sym)
		}
	}

	// TSX NonCodeRanges excludes jsx_text prose while keeping {expr} as code.
	tsxSrc := "export const View = () => <div>JSXProseNoise {realJSXVar}</div>;\n"
	tsxDoc := Open("View.tsx", []byte(tsxSrc))
	if tsxDoc == nil {
		t.Fatal("failed to open TSX doc")
	}
	defer tsxDoc.Close()
	tsxRanges := tsxDoc.NonCodeRanges(0, len(tsxSrc))
	inTSX := func(sub string) bool {
		idx := strings.Index(tsxSrc, sub)
		if idx < 0 {
			t.Fatalf("missing %q", sub)
		}
		for _, r := range tsxRanges {
			if idx >= r.Start && idx < r.End {
				return true
			}
		}
		return false
	}
	if !inTSX("JSXProseNoise") {
		t.Fatalf("expected JSXProseNoise inside TSX NonCodeRanges, got %+v", tsxRanges)
	}
	if inTSX("realJSXVar") {
		t.Fatalf("expected realJSXVar outside TSX NonCodeRanges, got %+v", tsxRanges)
	}
}

func TestCompletionSymbolsScopeAndUnicodeIdentifiers(t *testing.T) {
	goSrc := `package demo

var GlobalRegistry = map[string]bool{}
var 客户Limit = 10

func helper(paramVal int) int {
	localOnly := paramVal + 客户Limit
	return localOnly
}
`
	doc := Open("registry.go", []byte(goSrc))
	if doc == nil {
		t.Fatal("failed to open Go doc")
	}
	defer doc.Close()

	symMap := map[string]CompletionSymbol{}
	for _, s := range doc.CompletionSymbols() {
		symMap[s.Name] = s
	}

	// Package-level var must have IsLocal=false; function local/param must have IsLocal=true.
	if sym, ok := symMap["GlobalRegistry"]; !ok || sym.IsLocal {
		t.Fatalf("expected package-level GlobalRegistry with IsLocal=false, got ok=%v sym=%+v", ok, sym)
	}
	if sym, ok := symMap["localOnly"]; !ok || !sym.IsLocal {
		t.Fatalf("expected function-local localOnly with IsLocal=true, got ok=%v sym=%+v", ok, sym)
	}
	if sym, ok := symMap["paramVal"]; !ok || !sym.IsLocal {
		t.Fatalf("expected parameter paramVal with IsLocal=true, got ok=%v sym=%+v", ok, sym)
	}

	// Valid Unicode identifier 客户Limit must be kept intact (never dropped or split into Limit).
	if sym, ok := symMap["客户Limit"]; !ok || sym.IsLocal {
		t.Fatalf("expected AST symbol 客户Limit with IsLocal=false, got ok=%v sym=%+v", ok, sym)
	}
	if _, split := symMap["Limit"]; split {
		t.Fatalf("Unicode identifier 客户Limit must not produce split AST symbol Limit: %+v", symMap)
	}

	lexSeen := map[string]bool{}
	ScanCodeIdentifiers("registry.go", goSrc, 0, -1, -1, func(word string, _ int, _, _ bool, _ string) {
		lexSeen[word] = true
	})
	if !lexSeen["客户Limit"] {
		t.Fatalf("expected lexical scanner to preserve full Unicode identifier 客户Limit, got %+v", lexSeen)
	}
	if lexSeen["Limit"] {
		t.Fatalf("lexical scanner must not split 客户Limit into undeclared Limit, got %+v", lexSeen)
	}
}
