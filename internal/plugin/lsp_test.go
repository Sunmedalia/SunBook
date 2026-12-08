package plugin

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func writeDeclarativePlugin(t *testing.T, root, id, manifestJSON string) string {
	t.Helper()
	dir := filepath.Join(root, id)
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(manifestJSON), 0644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestOfficialDeclarativeLSPPluginsPassManifestAndCheck(t *testing.T) {
	pluginsRoot, err := filepath.Abs("../../plugins")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"lsp-rust", "lsp-clangd", "lsp-java"} {
		dir := filepath.Join(pluginsRoot, id)
		entry, err := ReadManifest(dir)
		if err != nil {
			t.Fatalf("ReadManifest(%s) failed: %v", id, err)
		}
		if !entry.Manifest.IsDeclarative() || !entry.Manifest.HasLanguageServers() || !entry.Manifest.Allows(LSPServer) {
			t.Fatalf("%s expected declarative lsp.server manifest, got %+v", id, entry.Manifest)
		}
		if err := Check(context.Background(), dir); err != nil {
			t.Fatalf("Check(%s) failed: %v", id, err)
		}
		if desc := IsolationDescription(entry.Manifest); !strings.Contains(desc, "user permissions in trusted workspaces") {
			t.Fatalf("unexpected IsolationDescription(%s): %q", id, desc)
		}
	}
}

func TestDeclarativeLSPManifestValidationAndSecurityRejections(t *testing.T) {
	cases := []struct {
		name    string
		id      string
		json    string
		wantErr string
	}{
		{
			name:    "missing lsp.server permission",
			id:      "lsp-noperm",
			json:    `{"id":"lsp-noperm","name":"No Perm","version":"1.0.0","apiVersion":1,"runtime":"declarative","permissions":[],"languageServers":[{"id":"rust","command":"rust-analyzer","extensions":[".rs"],"languageId":"rust"}]}`,
			wantErr: "lsp.server",
		},
		{
			name:    "declarative with network permission",
			id:      "lsp-net",
			json:    `{"id":"lsp-net","name":"Net","version":"1.0.0","apiVersion":1,"runtime":"declarative","permissions":["lsp.server","network"],"languageServers":[{"id":"rust","command":"rust-analyzer","extensions":[".rs"],"languageId":"rust"}]}`,
			wantErr: "declarative plugins do not support",
		},
		{
			name:    "declarative with command array",
			id:      "lsp-cmd",
			json:    `{"id":"lsp-cmd","name":"Cmd","version":"1.0.0","apiVersion":1,"runtime":"declarative","command":["./helper"],"permissions":["lsp.server"],"languageServers":[{"id":"rust","command":"rust-analyzer","extensions":[".rs"],"languageId":"rust"}]}`,
			wantErr: "must not declare command",
		},
		{
			name:    "declarative with commands",
			id:      "lsp-cmds",
			json:    `{"id":"lsp-cmds","name":"Cmds","version":"1.0.0","apiVersion":1,"runtime":"declarative","permissions":["lsp.server"],"commands":[{"id":"a","title":"A"}],"languageServers":[{"id":"rust","command":"rust-analyzer","extensions":[".rs"],"languageId":"rust"}]}`,
			wantErr: "must not declare commands",
		},
		{
			name:    "declarative without languageServers",
			id:      "lsp-empty",
			json:    `{"id":"lsp-empty","name":"Empty","version":"1.0.0","apiVersion":1,"runtime":"declarative","permissions":["lsp.server"]}`,
			wantErr: "at least one languageServer",
		},
		{
			name:    "invalid extension without leading dot",
			id:      "lsp-badext",
			json:    `{"id":"lsp-badext","name":"Bad Ext","version":"1.0.0","apiVersion":1,"runtime":"declarative","permissions":["lsp.server"],"languageServers":[{"id":"rust","command":"rust-analyzer","extensions":["rs"],"languageId":"rust"}]}`,
			wantErr: "invalid extension",
		},
		{
			name:    "unsupported arg template placeholder",
			id:      "lsp-badtmpl",
			json:    `{"id":"lsp-badtmpl","name":"Bad Tmpl","version":"1.0.0","apiVersion":1,"runtime":"declarative","permissions":["lsp.server"],"languageServers":[{"id":"java","command":"jdtls","args":["-data","${HOME}"],"extensions":[".java"],"languageId":"java"}]}`,
			wantErr: "unsupported template placeholder",
		},
		{
			name:    "unclosed arg template placeholder",
			id:      "lsp-unclosed",
			json:    `{"id":"lsp-unclosed","name":"Unclosed","version":"1.0.0","apiVersion":1,"runtime":"declarative","permissions":["lsp.server"],"languageServers":[{"id":"java","command":"jdtls","args":["-data","${cacheDir"],"extensions":[".java"],"languageId":"java"}]}`,
			wantErr: "unclosed template placeholder",
		},
		{
			name:    "relative binary path escape",
			id:      "lsp-escape",
			json:    `{"id":"lsp-escape","name":"Escape","version":"1.0.0","apiVersion":1,"runtime":"declarative","permissions":["lsp.server"],"languageServers":[{"id":"rust","command":"./../evil","extensions":[".rs"],"languageId":"rust"}]}`,
			wantErr: "must stay inside the plugin directory",
		},
		{
			name:    "missing languageId for extension",
			id:      "lsp-nolang",
			json:    `{"id":"lsp-nolang","name":"No Lang","version":"1.0.0","apiVersion":1,"runtime":"declarative","permissions":["lsp.server"],"languageServers":[{"id":"c","command":"clangd","extensions":[".c",".cpp"],"languageIds":{".c":"c"}}]}`,
			wantErr: "missing languageId",
		},
		{
			name:    "commandSetting references non-string setting",
			id:      "lsp-badset",
			json:    `{"id":"lsp-badset","name":"Bad Set","version":"1.0.0","apiVersion":1,"runtime":"declarative","permissions":["lsp.server"],"languageServers":[{"id":"rust","command":"rust-analyzer","commandSetting":"flag","extensions":[".rs"],"languageId":"rust"}],"settings":[{"id":"flag","title":"Flag","type":"boolean","default":true}]}`,
			wantErr: "declared string setting",
		},
		{
			name:    "settingBindings references undeclared setting",
			id:      "lsp-badbind",
			json:    `{"id":"lsp-badbind","name":"Bad Bind","version":"1.0.0","apiVersion":1,"runtime":"declarative","permissions":["lsp.server"],"languageServers":[{"id":"rust","command":"rust-analyzer","extensions":[".rs"],"languageId":"rust","settingBindings":{"rust-analyzer.checkOnSave":"missing"}}]}`,
			wantErr: "undeclared setting",
		},
	}

	root := t.TempDir()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := writeDeclarativePlugin(t, root, tc.id, tc.json)
			_, err := ReadManifest(dir)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("got error %q, want substring %q", err.Error(), tc.wantErr)
			}
		})
	}
}

func TestDeclarativeManagerLifecycleNoWorker(t *testing.T) {
	dir := t.TempDir()
	srcRoot := t.TempDir()
	src := writeDeclarativePlugin(t, srcRoot, "lsp-demo", `{
		"id": "lsp-demo",
		"name": "Demo LSP",
		"version": "1.0.0",
		"apiVersion": 1,
		"runtime": "declarative",
		"permissions": ["lsp.server"],
		"languageServers": [
			{"id": "demo", "command": "demo-lsp", "extensions": [".demo"], "languageId": "demo"}
		]
	}`)

	mgr := NewManager(context.Background(), dir)
	defer mgr.Close()

	id, err := mgr.Install(src)
	if err != nil || id != "lsp-demo" {
		t.Fatalf("Install failed: id=%q err=%v", id, err)
	}
	if err := mgr.Refresh(nil); err != nil {
		t.Fatal(err)
	}
	snaps := mgr.Snapshot()
	if len(snaps) != 1 || snaps[0].State != Disabled {
		t.Fatalf("expected Disabled after install, got %+v", snaps)
	}

	// Enable with matching fingerprint -> immediately Ready with no runtime worker.
	prefs := map[string]Preference{
		"lsp-demo": {Enabled: true, Fingerprint: snaps[0].Entry.Fingerprint},
	}
	if err := mgr.Refresh(prefs); err != nil {
		t.Fatal(err)
	}
	snaps = mgr.Snapshot()
	if len(snaps) != 1 || snaps[0].State != Ready {
		t.Fatalf("expected Ready for enabled declarative plugin, got %+v", snaps)
	}
	if err := mgr.Restart("lsp-demo"); err != nil {
		t.Fatalf("Restart declarative plugin failed: %v", err)
	}
	if err := mgr.Remove("lsp-demo"); err == nil {
		t.Fatal("expected Remove to fail while declarative plugin is Ready")
	}

	// Disable -> Remove succeeds.
	prefs["lsp-demo"] = Preference{Enabled: false, Fingerprint: snaps[0].Entry.Fingerprint}
	if err := mgr.Refresh(prefs); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Remove("lsp-demo"); err != nil {
		t.Fatalf("Remove disabled declarative plugin failed: %v", err)
	}
}

func TestSplitArgsAndBooleanSettingsAndLSPResolve(t *testing.T) {
	got, err := SplitArgs(`--compile-commands-dir="my build" --query-driver='/usr/bin/c++' -j 4`)
	if err != nil {
		t.Fatalf("SplitArgs failed: %v", err)
	}
	want := []string{"--compile-commands-dir=my build", "--query-driver=/usr/bin/c++", "-j", "4"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("SplitArgs = %#v, want %#v", got, want)
	}
	if _, err := SplitArgs(`--unclosed "quote`); err == nil {
		t.Fatal("expected error for unclosed quote")
	}

	bSetting := Setting{ID: "check", Title: "Check", Type: "boolean", Default: true}
	if v, err := bSetting.Parse("false"); err != nil || v != false {
		t.Fatalf("Parse(false) = %v, %v", v, err)
	}
	if v, err := bSetting.Parse("on"); err != nil || v != true {
		t.Fatalf("Parse(on) = %v, %v", v, err)
	}
	if _, err := bSetting.Parse("maybe"); err == nil {
		t.Fatal("expected error for invalid boolean")
	}

	root := t.TempDir()
	dir := writeDeclarativePlugin(t, root, "lsp-custom", `{
		"id": "lsp-custom",
		"name": "Custom LSP",
		"version": "1.0.0",
		"apiVersion": 1,
		"runtime": "declarative",
		"permissions": ["lsp.server"],
		"languageServers": [{
			"id": "custom",
			"command": "./bin-lsp",
			"args": ["--stdio"],
			"commandSetting": "cmd",
			"argsSetting": "extra",
			"extensions": [".foo", ".bar"],
			"fileNames": ["Foofile"],
			"languageId": "foo",
			"languageIds": {".bar": "bar"},
			"commentPrefix": "#",
			"initTimeoutSeconds": 45,
			"settings": {"base": {"keep": true}},
			"settingBindings": {
				"base.check": "check",
				"init.nested.flag": "check"
			}
		}],
		"settings": [
			{"id": "cmd", "title": "Command", "type": "string", "default": ""},
			{"id": "extra", "title": "Extra", "type": "string", "default": ""},
			{"id": "check", "title": "Check", "type": "boolean", "default": true}
		]
	}`)
	if err := os.WriteFile(filepath.Join(dir, "bin-lsp"), []byte("#!/bin/sh\n"), 0755); err != nil {
		t.Fatal(err)
	}
	entry, err := ReadManifest(dir)
	if err != nil {
		t.Fatalf("ReadManifest failed: %v", err)
	}
	ls := entry.Manifest.LanguageServers[0]

	// Default resolution keeps ./bin-lsp relative flag.
	res1, err := ls.Resolve(entry.Directory, nil, entry.Manifest)
	if err != nil {
		t.Fatalf("Resolve(default) failed: %v", err)
	}
	if !res1.IsPluginRelativeCmd || res1.Command != filepath.Join(entry.Directory, "bin-lsp") {
		t.Fatalf("unexpected relative resolution: %+v", res1)
	}
	if lid, ok := res1.MatchesPath("demo.BAR"); !ok || lid != "bar" {
		t.Fatalf("MatchesPath(.BAR) = %q, %v", lid, ok)
	}
	if lid, ok := res1.MatchesPath("/tmp/foofile"); !ok || lid != "foo" {
		t.Fatalf("MatchesPath(foofile) = %q, %v", lid, ok)
	}

	// Custom settings override command, append args, and bind settings & init options.
	res2, err := ls.Resolve(entry.Directory, map[string]any{
		"cmd":   "/usr/local/bin/custom-lsp",
		"extra": `--flag "two words" -data ${cacheDir}`,
		"check": false,
	}, entry.Manifest)
	if err != nil {
		t.Fatalf("Resolve(custom) failed: %v", err)
	}
	if res2.IsPluginRelativeCmd || res2.Command != "/usr/local/bin/custom-lsp" {
		t.Fatalf("unexpected custom command: %+v", res2)
	}
	wantArgs := []string{"--stdio", "--flag", "two words", "-data", "${cacheDir}"}
	if !reflect.DeepEqual(res2.Args, wantArgs) {
		t.Fatalf("Args = %#v, want %#v", res2.Args, wantArgs)
	}
	baseMap := res2.Settings["base"].(map[string]any)
	if baseMap["keep"] != true || baseMap["check"] != false {
		t.Fatalf("unexpected bound settings: %#v", res2.Settings)
	}
	nestedInit := res2.InitializationOptions["nested"].(map[string]any)
	if nestedInit["flag"] != false {
		t.Fatalf("unexpected bound initOptions: %#v", res2.InitializationOptions)
	}
}

func TestValidateRelativePluginBinaryPrefersWindowsExecExt(t *testing.T) {
	dir := t.TempDir()
	unixPath := filepath.Join(dir, "srv")
	winExePath := filepath.Join(dir, "srv.exe")
	if err := os.WriteFile(unixPath, []byte("#!/bin/sh\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(winExePath, []byte("MZ"), 0755); err != nil {
		t.Fatal(err)
	}
	gotWin, err := validateRelativePluginBinaryForOS("windows", dir, "./srv", openPluginFile)
	if err != nil || gotWin != winExePath {
		t.Fatalf("windows relative LSP binary = (%q, %v), want %q", gotWin, err, winExePath)
	}
	gotUnix, err := validateRelativePluginBinaryForOS("linux", dir, "./srv", openPluginFile)
	if err != nil || gotUnix != unixPath {
		t.Fatalf("linux relative LSP binary = (%q, %v), want %q", gotUnix, err, unixPath)
	}

	// Must never auto-resolve an extensionless relative LSP command to .cmd/.bat.
	batOnly := filepath.Join(dir, "batchonly.bat")
	if err := os.WriteFile(batOnly, []byte("@echo off\r\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if got, err := validateRelativePluginBinaryForOS("windows", dir, "./batchonly", openPluginFile); err == nil {
		t.Fatalf("windows must not auto-resolve relative LSP command to .bat, got %q", got)
	}
}

func TestMultiLSPManifestSharedExtensionsAndMetadata(t *testing.T) {
	root := t.TempDir()
	// Two servers in the same plugin may share .py for parallel Multi-LSP collaboration.
	dir := writeDeclarativePlugin(t, root, "lsp-py-suite", `{
		"id": "lsp-py-suite",
		"name": "Python Suite",
		"version": "1.0.0",
		"apiVersion": 1,
		"runtime": "declarative",
		"permissions": ["lsp.server"],
		"languageServers": [
			{
				"id": "pyright",
				"command": "pyright-langserver",
				"args": ["--stdio"],
				"extensions": [".py"],
				"languageId": "python",
				"priority": 20
			},
			{
				"id": "ruff",
				"command": "ruff",
				"args": ["server"],
				"extensions": [".py"],
				"languageId": "python",
				"priority": 10,
				"exclusive": true,
				"disabledCapabilities": ["hoverProvider", "documentFormattingProvider"]
			}
		]
	}`)
	entry, err := ReadManifest(dir)
	if err != nil {
		t.Fatalf("expected collaborating servers sharing .py to be valid, got: %v", err)
	}
	res0, err := entry.Manifest.LanguageServers[0].Resolve(entry.Directory, nil, entry.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	res1, err := entry.Manifest.LanguageServers[1].Resolve(entry.Directory, nil, entry.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	if res0.Priority != 20 || res0.Exclusive || len(res0.DisabledCapabilities) != 0 {
		t.Fatalf("unexpected res0 metadata: %+v", res0)
	}
	if res1.Priority != 10 || !res1.Exclusive || !reflect.DeepEqual(res1.DisabledCapabilities, []string{"hoverProvider", "documentFormattingProvider"}) {
		t.Fatalf("unexpected res1 metadata: %+v", res1)
	}

	// Duplicate extension within the SAME server must still be rejected.
	dupDir := writeDeclarativePlugin(t, root, "lsp-dup-self", `{
		"id": "lsp-dup-self",
		"name": "Dup Self",
		"version": "1.0.0",
		"apiVersion": 1,
		"runtime": "declarative",
		"permissions": ["lsp.server"],
		"languageServers": [{
			"id": "a",
			"command": "a-lsp",
			"extensions": [".py", ".py"],
			"languageId": "python"
		}]
	}`)
	if _, err := ReadManifest(dupDir); err == nil || !strings.Contains(err.Error(), "duplicate extension") {
		t.Fatalf("expected duplicate extension within same server to fail, got: %v", err)
	}

	// Invalid disabledCapabilities entry must be rejected.
	badCapDir := writeDeclarativePlugin(t, root, "lsp-bad-cap", `{
		"id": "lsp-bad-cap",
		"name": "Bad Cap",
		"version": "1.0.0",
		"apiVersion": 1,
		"runtime": "declarative",
		"permissions": ["lsp.server"],
		"languageServers": [{
			"id": "a",
			"command": "a-lsp",
			"extensions": [".py"],
			"languageId": "python",
			"disabledCapabilities": [""]
		}]
	}`)
	if _, err := ReadManifest(badCapDir); err == nil || !strings.Contains(err.Error(), "disabledCapabilities") {
		t.Fatalf("expected invalid disabledCapabilities to fail, got: %v", err)
	}
}
