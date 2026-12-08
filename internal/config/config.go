package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sunbook/internal/plugin"
	"sunbook/internal/terminal"
)

func ValidFileIconMode(mode string) bool {
	switch mode {
	case "auto", "nerd", "expressive", "classic":
		return true
	}
	return false
}

func ValidActivityIconMode(mode string) bool {
	switch mode {
	case "auto", "nerd", "unicode", "ascii":
		return true
	}
	return false
}

func ResolveFileIcons(mode string, caps terminal.IconCapabilities) string {
	if caps.ExplicitOverride && (caps.FileIcons == "nerd" || caps.FileIcons == "expressive" || caps.FileIcons == "classic") {
		return caps.FileIcons
	}
	switch mode {
	case "nerd", "expressive", "classic":
		return mode
	}
	if caps.FileIcons == "nerd" || caps.FileIcons == "expressive" || caps.FileIcons == "classic" {
		return caps.FileIcons
	}
	return "classic"
}

func ResolveActivityIcons(mode string, caps terminal.IconCapabilities) string {
	if caps.ExplicitOverride && (caps.ActivityIcons == "nerd" || caps.ActivityIcons == "unicode" || caps.ActivityIcons == "ascii") {
		return caps.ActivityIcons
	}
	switch mode {
	case "nerd", "unicode", "ascii":
		return mode
	}
	if caps.ActivityIcons == "nerd" || caps.ActivityIcons == "unicode" || caps.ActivityIcons == "ascii" {
		return caps.ActivityIcons
	}
	return "unicode"
}

type Server struct {
	Command               string            `json:"command"`
	Args                  []string          `json:"args"`
	Settings              map[string]any    `json:"settings,omitempty"`
	InitializationOptions map[string]any    `json:"initializationOptions,omitempty"`
	InitTimeoutSec        int               `json:"initTimeoutSec,omitempty"`
	CacheKey              string            `json:"cacheKey,omitempty"`
	Extensions            []string          `json:"extensions,omitempty"`
	FileNames             []string          `json:"fileNames,omitempty"`
	LanguageID            string            `json:"languageId,omitempty"`
	LanguageIDs           map[string]string `json:"languageIds,omitempty"`
	CommentPrefix         string            `json:"commentPrefix,omitempty"`
	Priority              int               `json:"priority,omitempty"`
	Exclusive             bool              `json:"exclusive,omitempty"`
	DisabledCapabilities  []string          `json:"disabledCapabilities,omitempty"`
}

// HasPathMatchers reports whether the server declares explicit extensions or
// filenames for matching files independently of built-in language keys.
func (s Server) HasPathMatchers() bool {
	return len(s.Extensions) > 0 || len(s.FileNames) > 0
}

// MatchesPath returns the configured LSP languageId when path matches this
// server's explicit fileNames or extensions.
func (s Server) MatchesPath(path string) (string, bool) {
	if path == "" || !s.HasPathMatchers() {
		return "", false
	}
	base := filepath.Base(path)
	lowerBase := strings.ToLower(base)
	for _, fn := range s.FileNames {
		if fn == "" {
			continue
		}
		if base == fn || lowerBase == strings.ToLower(fn) {
			if id := s.LanguageIDs[fn]; id != "" {
				return id, true
			}
			return s.LanguageID, s.LanguageID != ""
		}
	}
	ext := strings.ToLower(filepath.Ext(path))
	if ext != "" {
		for _, allowed := range s.Extensions {
			if strings.ToLower(allowed) == ext {
				if id := s.LanguageIDs[allowed]; id != "" {
					return id, true
				}
				if id := s.LanguageIDs[ext]; id != "" {
					return id, true
				}
				return s.LanguageID, s.LanguageID != ""
			}
		}
	}
	return "", false
}

// ExpandServerTemplates expands ${workspaceRoot} and ${cacheDir} placeholders
// in s.Args without invoking a shell. When ${cacheDir} is referenced, the
// resolved per-workspace cache directory path is returned so the caller can
// ensure it exists on the execution host.
func ExpandServerTemplates(root string, s Server, cacheBaseDir string) (Server, string, error) {
	out := s
	if len(s.Args) == 0 {
		return out, "", nil
	}
	needsCache := false
	for _, arg := range s.Args {
		if strings.Contains(arg, "${cacheDir}") {
			needsCache = true
			break
		}
	}
	cacheDir := ""
	if needsCache {
		base := cacheBaseDir
		if base == "" {
			if ucd, err := os.UserCacheDir(); err == nil && ucd != "" {
				base = filepath.Join(ucd, "SunBook", "lsp")
			} else {
				base = filepath.Join(os.TempDir(), "sunbook-lsp-cache")
			}
		}
		key := sanitizeCacheKey(s.CacheKey)
		if key == "" {
			key = sanitizeCacheKey(filepath.Base(s.Command))
		}
		if key == "" {
			key = "default"
		}
		sum := sha256.Sum256([]byte(filepath.Clean(root)))
		cacheDir = filepath.Join(base, key, hex.EncodeToString(sum[:])[:12])
	}
	args := make([]string, len(s.Args))
	for i, arg := range s.Args {
		replaced := strings.ReplaceAll(arg, "${workspaceRoot}", root)
		if needsCache {
			replaced = strings.ReplaceAll(replaced, "${cacheDir}", cacheDir)
		}
		args[i] = replaced
	}
	out.Args = args
	return out, cacheDir, nil
}

func sanitizeCacheKey(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
		if b.Len() >= 48 {
			break
		}
	}
	res := strings.Trim(b.String(), "._")
	if res == "" || res == "." || res == ".." {
		return ""
	}
	return res
}

type Theme struct {
	Name       string `json:"name,omitempty"`
	Background string `json:"background"`
	Foreground string `json:"foreground"`
	Accent     string `json:"accent"`
	Syntax     string `json:"syntax,omitempty"`
}
type Config struct {
	PluginUseGHProxy           bool                                 `json:"pluginUseGHProxy,omitempty"`
	UpdateUseGHProxy           *bool                                `json:"updateUseGHProxy,omitempty"`
	PluginCatalogURL           string                               `json:"pluginCatalogURL,omitempty"`
	Plugins                    map[string]plugin.Preference         `json:"plugins,omitempty"`
	PluginSettings             map[string]map[string]any            `json:"-"`
	HostPluginSettings         map[string]map[string]map[string]any `json:"-"`
	FilePath                   string                               `json:"-"`
	ActivityIcons              string                               `json:"activityIcons"`
	FileIcons                  string                               `json:"fileIcons"`
	FontDisplay                string                               `json:"fontDisplay,omitempty"`
	WordWrap                   string                               `json:"wordWrap,omitempty"`
	AutoPairs                  bool                                 `json:"autoPairs"`
	RestoreSession             bool                                 `json:"restoreSession"`
	MouseCapture               bool                                 `json:"mouseCapture"`
	CompactUI                  bool                                 `json:"compactUI"`
	CompletionAutoTrigger      *bool                                `json:"completionAutoTrigger,omitempty"`
	CompletionLocalFallback    *bool                                `json:"completionLocalFallback,omitempty"`
	InlineCompletion           *bool                                `json:"inlineCompletion,omitempty"`
	InlineCompletionDebounceMs int                                  `json:"inlineCompletionDebounceMs,omitempty"`
	InlineCompletionExclude    []string                             `json:"inlineCompletionExclude,omitempty"`
	InlineCompletionPlugin     string                               `json:"inlineCompletionPlugin,omitempty"`
	InlayHints                 *bool                                `json:"inlayHints,omitempty"`
	MarkdownPreviewSyncScroll  *bool                                `json:"markdownPreviewSyncScroll,omitempty"`
	TrustedFolders             []string                             `json:"trustedFolders,omitempty"`
	TabSize                    int                                  `json:"tabSize"`
	InsertSpaces               bool                                 `json:"insertSpaces"`
	Shell                      string                               `json:"shell"`
	ShellArgs                  []string                             `json:"shellArgs,omitempty"`
	TerminalScrollback         int                                  `json:"terminalScrollback,omitempty"`
	PythonPath                 string                               `json:"pythonPath"`
	Theme                      Theme                                `json:"theme"`
	Keybindings                map[string]string                    `json:"keybindings"`
	Servers                    map[string]Server                    `json:"servers"`
	Formatters                 map[string]FormatterConfig           `json:"formatters,omitempty"`
	FormatByLang               map[string]FormatRule                `json:"formatByLanguage,omitempty"`
	SSH                        SSHConfig                            `json:"ssh,omitempty"`
}

func Default() Config {
	sh := os.Getenv("SHELL")
	if sh == "" {
		sh = "/bin/sh"
	}
	return Config{ActivityIcons: "auto", FileIcons: "auto", FontDisplay: DefaultFontDisplay().Name, WordWrap: "off", AutoPairs: true, RestoreSession: true, MouseCapture: true, CompactUI: true, TabSize: 4, InsertSpaces: true, Shell: sh, TerminalScrollback: 10000, Theme: ThemePresets()[0].Theme, Keybindings: map[string]string{}, Servers: map[string]Server{
		"go": {Command: "gopls"}, "python": {Command: "pyright-langserver", Args: []string{"--stdio"}}, "typescript": {Command: "typescript-language-server", Args: []string{"--stdio"}},
	}, Formatters: DefaultFormatters(), FormatByLang: DefaultFormatByLang(), SSH: defaultSSHConfig()}
}
func Path() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		dir = "."
	}
	return filepath.Join(dir, "SunBook", "config.json")
}
func Load(path string) (Config, error) {
	c := Default()
	c.FilePath, _ = filepath.Abs(path)
	values, hostValues, err := LoadAllPluginSettings(c.FilePath)
	if err != nil {
		return c, err
	}
	c.PluginSettings = values
	c.HostPluginSettings = hostValues
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	if err = json.Unmarshal(data, &c); err != nil {
		return c, fmt.Errorf("config: %w", err)
	}
	// JSON replaces map values, so merge server and formatter overrides with their defaults.
	defaults := Default().Servers
	defaultFormatters := DefaultFormatters()
	defaultFormatByLang := DefaultFormatByLang()
	var partial struct {
		Servers      map[string]json.RawMessage `json:"servers"`
		Formatters   map[string]json.RawMessage `json:"formatters"`
		FormatByLang map[string]json.RawMessage `json:"formatByLanguage"`
		Theme        json.RawMessage            `json:"theme"`
	}
	if err = json.Unmarshal(data, &partial); err != nil {
		return c, err
	}
	if len(partial.Theme) > 0 {
		var choice struct{ Name string }
		if err = json.Unmarshal(partial.Theme, &choice); err != nil {
			return c, fmt.Errorf("theme: %w", err)
		}
		if choice.Name != "" {
			preset, ok := FindTheme(choice.Name)
			if !ok {
				return c, fmt.Errorf("unknown theme %q", choice.Name)
			}
			c.Theme = preset.Theme
			if err = json.Unmarshal(partial.Theme, &c.Theme); err != nil {
				return c, err
			}
		}
	}
	if c.Servers == nil {
		c.Servers = map[string]Server{}
	}
	for key, raw := range partial.Servers {
		server := defaults[key]
		if err = json.Unmarshal(raw, &server); err != nil {
			return c, err
		}
		c.Servers[key] = server
	}
	mergedFormatters := DefaultFormatters()
	for key, raw := range partial.Formatters {
		fc := defaultFormatters[key]
		if err = json.Unmarshal(raw, &fc); err != nil {
			return c, err
		}
		mergedFormatters[key] = fc
	}
	c.Formatters = mergedFormatters
	mergedByLang := DefaultFormatByLang()
	for key, raw := range partial.FormatByLang {
		rule := defaultFormatByLang[key]
		if err = json.Unmarshal(raw, &rule); err != nil {
			return c, err
		}
		mergedByLang[key] = rule
	}
	c.FormatByLang = mergedByLang
	if err = validateFormatterConfigs(c.Formatters, c.FormatByLang); err != nil {
		return c, err
	}
	if !ValidActivityIconMode(c.ActivityIcons) {
		return c, fmt.Errorf("activityIcons must be auto, nerd, unicode, or ascii")
	}
	if !ValidFileIconMode(c.FileIcons) {
		return c, fmt.Errorf("fileIcons must be auto, nerd, expressive, or classic")
	}
	if _, ok := FindFontDisplay(c.FontDisplay); !ok {
		return c, fmt.Errorf("unknown fontDisplay %q", c.FontDisplay)
	}
	if c.WordWrap == "" {
		c.WordWrap = "off"
	}
	if c.WordWrap != "off" && c.WordWrap != "on" {
		return c, fmt.Errorf("wordWrap must be on or off")
	}
	if c.TabSize < 1 || c.TabSize > 16 {
		return c, fmt.Errorf("tabSize must be between 1 and 16")
	}
	if c.InlineCompletionDebounceMs != 0 && (c.InlineCompletionDebounceMs < 150 || c.InlineCompletionDebounceMs > 3000) {
		return c, fmt.Errorf("inlineCompletionDebounceMs must be between 150 and 3000")
	}
	if c.Shell == "" {
		c.Shell = "/bin/sh"
	}
	if c.TerminalScrollback == 0 {
		c.TerminalScrollback = 10000
	}
	if c.TerminalScrollback < 500 || c.TerminalScrollback > 100000 {
		return c, fmt.Errorf("terminalScrollback must be between 500 and 100000")
	}
	if err = c.normalizeSSH(); err != nil {
		return c, err
	}
	return c, nil
}
func (c Config) AutoTriggerCompletion() bool {
	return c.CompletionAutoTrigger == nil || *c.CompletionAutoTrigger
}

func (c Config) LocalCompletionFallback() bool {
	return c.CompletionLocalFallback == nil || *c.CompletionLocalFallback
}

func (c Config) InlineCompletionEnabled() bool {
	return c.InlineCompletion == nil || *c.InlineCompletion
}

func (c Config) InlayHintsEnabled() bool {
	return c.InlayHints == nil || *c.InlayHints
}

func (c Config) MarkdownPreviewSyncScrollEnabled() bool {
	return c.MarkdownPreviewSyncScroll == nil || *c.MarkdownPreviewSyncScroll
}

// EffectiveUpdateUseGHProxy returns updateUseGHProxy when explicitly set,
// otherwise inherits pluginUseGHProxy.
func (c Config) EffectiveUpdateUseGHProxy() bool {
	if c.UpdateUseGHProxy != nil {
		return *c.UpdateUseGHProxy
	}
	return c.PluginUseGHProxy
}

func BoolPtr(v bool) *bool { return &v }

func Language(path string) (string, string) {
	switch filepath.Ext(path) {
	case ".go":
		return "go", "go"
	case ".py", ".pyi":
		return "python", "python"
	case ".js", ".mjs", ".cjs":
		return "typescript", "javascript"
	case ".jsx":
		return "typescript", "javascriptreact"
	case ".ts", ".mts", ".cts":
		return "typescript", "typescript"
	case ".tsx":
		return "typescript", "typescriptreact"
	}
	return "", ""
}
func Doctor(c Config) string {
	out := "SunBook dependency check\n\n"
	serverKeys := sortedMapKeys(c.Servers)
	for _, key := range serverKeys {
		s := c.Servers[key]
		if strings.TrimSpace(s.Command) == "" {
			continue
		}
		p, e := exec.LookPath(s.Command)
		if e != nil {
			p = "MISSING (editing remains available)"
		}
		out += fmt.Sprintf("%-27s %s\n", s.Command, p)
	}
	seenTools := map[string]bool{}
	for _, name := range []string{"git", "rg", "ssh", c.Shell} {
		if strings.TrimSpace(name) == "" || seenTools[name] {
			continue
		}
		seenTools[name] = true
		p, e := exec.LookPath(name)
		if e != nil {
			p = "MISSING"
		}
		out += fmt.Sprintf("%-27s %s\n", name, p)
	}
	for _, key := range sortedMapKeys(c.Formatters) {
		fc := c.Formatters[key]
		if strings.TrimSpace(fc.Command) == "" || seenTools[fc.Command] {
			continue
		}
		seenTools[fc.Command] = true
		p, e := exec.LookPath(fc.Command)
		if e != nil {
			p = "MISSING (optional formatter)"
		}
		out += fmt.Sprintf("%-27s %s\n", fc.Command, p)
	}
	configPath := c.FilePath
	if configPath == "" {
		configPath = Path()
	}
	pluginDir := filepath.Join(filepath.Dir(configPath), "plugins")
	out += "\nPlugins: " + pluginDir + "\n"
	out += "  Default isolation: " + plugin.IsolationDescription(plugin.Manifest{}) + "\n"
	out += "  " + plugin.FileAccessDescription() + "\n"
	entries, err := plugin.Discover(pluginDir)
	if err != nil {
		out += "  " + err.Error() + "\n"
	}
	for _, entry := range entries {
		state := "disabled"
		pref := c.Plugins[entry.Manifest.ID]
		if entry.Error != "" {
			state = "invalid: " + entry.Error
		} else if pref.Enabled && pref.Fingerprint != entry.Fingerprint {
			state = "package review required"
		} else if pref.Enabled {
			state = "enabled (runtime health is shown in Plugins)"
		}
		out += fmt.Sprintf("  %s %s · %s\n", entry.Manifest.ID, entry.Manifest.Version, state)
	}
	caps := terminal.DetectCurrentIconCapabilities()
	termDesc := caps.Reason
	if !strings.HasPrefix(strings.ToLower(termDesc), strings.ToLower(caps.Terminal)) {
		termDesc = fmt.Sprintf("%s (%s)", caps.Terminal, caps.Reason)
	}
	out += "\nIcons:\n"
	out += fmt.Sprintf("  Terminal:       %s\n", termDesc)
	effFiles := ResolveFileIcons(c.FileIcons, caps)
	effButtons := ResolveActivityIcons(c.ActivityIcons, caps)
	if caps.ExplicitOverride {
		out += fmt.Sprintf("  File icons:     %s (effective: %s via %s)\n", c.FileIcons, effFiles, caps.Reason)
		out += fmt.Sprintf("  Button icons:   %s (effective: %s via %s)\n", c.ActivityIcons, effButtons, caps.Reason)
	} else {
		out += fmt.Sprintf("  File icons:     %s (effective: %s)\n", c.FileIcons, effFiles)
		out += fmt.Sprintf("  Button icons:   %s (effective: %s)\n", c.ActivityIcons, effButtons)
	}
	out += "  Override:       SUNBOOK_ICONS=nerd|expressive|unicode|classic|ascii (takes precedence over config)\n"
	mouseState := "on"
	if !c.MouseCapture {
		mouseState = "off (native terminal select & copy)"
	}
	out += fmt.Sprintf("\nMouse capture:  %s\n", mouseState)
	out += "\nLanguage servers are installed by the user. See README.md.\n"
	return out
}
