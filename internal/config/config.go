package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sunbook/internal/plugin"
	"sunbook/internal/terminal"
	"sunbook/internal/toolmgr"
	"sunbook/internal/toolpath"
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

// ServerCommand specifies an executable and argument list for an LSP fallback.
type ServerCommand struct {
	Command string   `json:"command"`
	Args    []string `json:"args,omitempty"`
}

type Server struct {
	Command               string            `json:"command"`
	Args                  []string          `json:"args"`
	Fallbacks             []ServerCommand   `json:"fallbacks,omitempty"`
	Env                   map[string]string `json:"env,omitempty"`
	Disabled              bool              `json:"disabled,omitempty"`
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

// ToCandidates converts s into primary and fallback toolpath.Candidate entries.
func (s Server) ToCandidates() (toolpath.Candidate, []toolpath.Candidate) {
	primary := toolpath.Candidate{Command: s.Command, Args: append([]string(nil), s.Args...)}
	var fallbacks []toolpath.Candidate
	for _, fb := range s.Fallbacks {
		if strings.TrimSpace(fb.Command) != "" {
			fallbacks = append(fallbacks, toolpath.Candidate{
				Command: fb.Command,
				Args:    append([]string(nil), fb.Args...),
			})
		}
	}
	return primary, fallbacks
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
	CopyModeNativeSheet        string                               `json:"copyModeNativeSheet,omitempty"`
	CompactUI                  bool                                 `json:"compactUI"`
	CompletionAutoTrigger      *bool                                `json:"completionAutoTrigger,omitempty"`
	CompletionLocalFallback    *bool                                `json:"completionLocalFallback,omitempty"`
	InlineCompletion           *bool                                `json:"inlineCompletion,omitempty"`
	InlineCompletionDebounceMs int                                  `json:"inlineCompletionDebounceMs,omitempty"`
	InlineCompletionExclude    []string                             `json:"inlineCompletionExclude,omitempty"`
	InlineCompletionPlugin     string                               `json:"inlineCompletionPlugin,omitempty"`
	InlayHints                 *bool                                `json:"inlayHints,omitempty"`
	OverviewRuler              *bool                                `json:"overviewRuler,omitempty"`
	StickyScroll               *bool                                `json:"stickyScroll,omitempty"`
	StickyScrollMaxLines       int                                  `json:"stickyScrollMaxLines,omitempty"`
	MarkdownPreviewSyncScroll  *bool                                `json:"markdownPreviewSyncScroll,omitempty"`
	TrustedFolders             []string                             `json:"trustedFolders,omitempty"`
	TabSize                    int                                  `json:"tabSize"`
	InsertSpaces               bool                                 `json:"insertSpaces"`
	Shell                      string                               `json:"shell"`
	ShellArgs                  []string                             `json:"shellArgs,omitempty"`
	TerminalScrollback         int                                  `json:"terminalScrollback,omitempty"`
	PythonPath                 string                               `json:"pythonPath"`
	ExtraPaths                 []string                             `json:"extraPaths,omitempty"`
	Tools                      map[string]string                    `json:"tools,omitempty"`
	ToolsUseGHProxy            *bool                                `json:"toolsUseGHProxy,omitempty"`
	ToolProbeShell             string                               `json:"toolProbeShell,omitempty"`  // "" | "login" | "interactive" | "off"
	ToolDetectMason            *bool                                `json:"toolDetectMason,omitempty"` // default true
	ToolCatalogDisableBuiltin  bool                                 `json:"toolCatalogDisableBuiltin,omitempty"`
	ToolRecipes                map[string]toolmgr.RecipeConfig      `json:"toolRecipes,omitempty"`
	Theme                      Theme                                `json:"theme"`
	Keybindings                map[string]string                    `json:"keybindings"`
	Servers                    map[string]Server                    `json:"servers"`
	Agents                     map[string]AgentConfig               `json:"agents,omitempty"`
	DefaultAgent               string                               `json:"defaultAgent,omitempty"`
	AgentReview                AgentReviewConfig                    `json:"agentReview,omitempty"`
	NativeAgent                NativeAgentConfig                    `json:"nativeAgent,omitempty"`
	WorkspaceMode              string                               `json:"workspaceMode,omitempty"` // "ide" (default) | "ade" | "last"
	ADE                        ADEConfig                            `json:"ade,omitempty"`
	AgentSecrets               map[string]string                    `json:"-"`
	AgentMCPSecrets            map[string]BoundMCPSecret            `json:"-"`
	// LoadWarnings collects non-fatal problems found while loading (for example a
	// corrupt .agent-secrets.json sidecar) so callers can surface them.
	LoadWarnings []string                   `json:"-"`
	Formatters   map[string]FormatterConfig `json:"formatters,omitempty"`
	FormatByLang map[string]FormatRule      `json:"formatByLanguage,omitempty"`
	SSH          SSHConfig                  `json:"ssh,omitempty"`
}

func Default() Config {
	sh := terminal.DefaultShell()
	return Config{ActivityIcons: "auto", FileIcons: "auto", FontDisplay: DefaultFontDisplay().Name, WordWrap: "off", AutoPairs: true, RestoreSession: true, MouseCapture: true, CopyModeNativeSheet: CopyModeNativeSheetOff, CompactUI: true, TabSize: 4, InsertSpaces: true, Shell: sh, TerminalScrollback: 10000, Theme: ThemePresets()[0].Theme, Keybindings: map[string]string{}, Servers: map[string]Server{
		"go": {Command: "gopls"},
		"python": {
			Command: "pyright-langserver",
			Args:    []string{"--stdio"},
			Fallbacks: []ServerCommand{
				{Command: "basedpyright-langserver", Args: []string{"--stdio"}},
				{Command: "pylsp"},
			},
		},
		"typescript": {Command: "typescript-language-server", Args: []string{"--stdio"}},
	}, Agents: DefaultAgents(), NativeAgent: DefaultNativeAgentConfig(), WorkspaceMode: WorkspaceModeIDE, ADE: DefaultADEConfig(), Formatters: DefaultFormatters(), FormatByLang: DefaultFormatByLang(), SSH: defaultSSHConfig()}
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
	// A corrupt or unreadable secrets sidecar must never prevent config.json
	// from loading; continue with empty secrets and surface a warning.
	secretBundle, serr := LoadAllAgentSecrets(c.FilePath)
	if serr != nil {
		c.LoadWarnings = append(c.LoadWarnings, fmt.Sprintf("ignoring %s: %v (API keys from it are unavailable)", filepath.Base(AgentSecretsPath(c.FilePath)), serr))
		secretBundle = AgentSecretsBundle{}
	}
	c.AgentSecrets = secretBundle.Providers
	c.AgentMCPSecrets = secretBundle.MCPSecrets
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
	// JSON replaces map values, so merge server, agent, and formatter overrides with their defaults.
	defaults := Default().Servers
	defaultAgents := DefaultAgents()
	defaultFormatters := DefaultFormatters()
	defaultFormatByLang := DefaultFormatByLang()
	var partial struct {
		Servers     map[string]json.RawMessage `json:"servers"`
		Agents      map[string]json.RawMessage `json:"agents"`
		NativeAgent *struct {
			Providers map[string]json.RawMessage `json:"providers"`
		} `json:"nativeAgent"`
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
		var rawFields map[string]json.RawMessage
		if json.Unmarshal(raw, &rawFields) == nil {
			hasCmd := hasJSONKeyFold(rawFields, "command")
			hasFallbacks := hasJSONKeyFold(rawFields, "fallbacks")
			if hasCmd && !hasFallbacks && server.Command != defaults[key].Command {
				server.Fallbacks = nil
			}
		}
		c.Servers[key] = server
	}
	if len(partial.Agents) > 0 {
		merged := DefaultAgents()
		for key, raw := range partial.Agents {
			agent := defaultAgents[key]
			if err = json.Unmarshal(raw, &agent); err != nil {
				return c, fmt.Errorf("agents.%s: %w", key, err)
			}
			merged[key] = agent
		}
		c.Agents = merged
	}
	if err = c.normalizeAgents(); err != nil {
		return c, err
	}
	if partial.NativeAgent != nil && len(partial.NativeAgent.Providers) > 0 {
		defaultProviders := DefaultNativeAgentProviders()
		mergedProviders := DefaultNativeAgentProviders()
		for key, raw := range partial.NativeAgent.Providers {
			prov := defaultProviders[key]
			if err = json.Unmarshal(raw, &prov); err != nil {
				return c, fmt.Errorf("nativeAgent.providers.%s: %w", key, err)
			}
			mergedProviders[key] = prov
		}
		c.NativeAgent.Providers = mergedProviders
	}
	if err = c.normalizeNativeAgent(); err != nil {
		return c, err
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
	if !ValidToolProbeShell(c.ToolProbeShell) {
		return c, fmt.Errorf("toolProbeShell must be login, interactive, or off")
	}
	if len(c.ToolRecipes) > 0 {
		if _, err = toolmgr.MergeRecipes(c.ToolRecipes, c.ToolCatalogDisableBuiltin, true); err != nil {
			return c, err
		}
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
	c.CopyModeNativeSheet = strings.ToLower(strings.TrimSpace(c.CopyModeNativeSheet))
	if c.CopyModeNativeSheet == "" {
		c.CopyModeNativeSheet = CopyModeNativeSheetOff
	}
	if !ValidCopyModeNativeSheet(c.CopyModeNativeSheet) {
		return c, fmt.Errorf("copyModeNativeSheet must be off, unconfirmed, or always")
	}
	if c.TabSize < 1 || c.TabSize > 16 {
		return c, fmt.Errorf("tabSize must be between 1 and 16")
	}
	if c.InlineCompletionDebounceMs != 0 && (c.InlineCompletionDebounceMs < 150 || c.InlineCompletionDebounceMs > 3000) {
		return c, fmt.Errorf("inlineCompletionDebounceMs must be between 150 and 3000")
	}
	if c.StickyScrollMaxLines != 0 && (c.StickyScrollMaxLines < 1 || c.StickyScrollMaxLines > 8) {
		return c, fmt.Errorf("stickyScrollMaxLines must be between 1 and 8")
	}
	if c.Shell == "" {
		c.Shell = terminal.DefaultShell()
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
	c.normalizeADE()
	if err = validateToolsMap("tools", c.Tools, false); err != nil {
		return c, err
	}
	for host, hc := range c.SSH.Hosts {
		if err = validateToolsMap("ssh.hosts."+host+".tools", hc.Tools, true); err != nil {
			return c, err
		}
	}
	return c, nil
}

const (
	CopyModeNativeSheetOff         = "off"
	CopyModeNativeSheetUnconfirmed = "unconfirmed"
	CopyModeNativeSheetAlways      = "always"
)

// ValidCopyModeNativeSheet reports whether mode is a supported copyModeNativeSheet value.
func ValidCopyModeNativeSheet(mode string) bool {
	switch mode {
	case CopyModeNativeSheetOff, CopyModeNativeSheetUnconfirmed, CopyModeNativeSheetAlways:
		return true
	default:
		return false
	}
}

// EffectiveCopyModeNativeSheet returns the normalized copyModeNativeSheet mode.
func (c Config) EffectiveCopyModeNativeSheet() string {
	m := strings.ToLower(strings.TrimSpace(c.CopyModeNativeSheet))
	if ValidCopyModeNativeSheet(m) {
		return m
	}
	return CopyModeNativeSheetOff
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

func (c Config) OverviewRulerEnabled() bool {
	return c.OverviewRuler == nil || *c.OverviewRuler
}

func (c Config) StickyScrollEnabled() bool {
	return c.StickyScroll == nil || *c.StickyScroll
}

func (c Config) EffectiveStickyScrollMaxLines() int {
	if c.StickyScrollMaxLines <= 0 {
		return 4
	}
	if c.StickyScrollMaxLines > 8 {
		return 8
	}
	return c.StickyScrollMaxLines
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

// EffectiveToolsUseGHProxy returns toolsUseGHProxy when explicitly set,
// otherwise inherits pluginUseGHProxy.
func (c Config) EffectiveToolsUseGHProxy() bool {
	if c.ToolsUseGHProxy != nil {
		return *c.ToolsUseGHProxy
	}
	return c.PluginUseGHProxy
}

// ValidToolProbeShell reports whether mode is a supported Tier 6 shell probe mode.
func ValidToolProbeShell(mode string) bool {
	switch strings.TrimSpace(mode) {
	case "", toolpath.ShellProbeLogin, toolpath.ShellProbeInteractive, toolpath.ShellProbeOff:
		return true
	}
	return false
}

// EffectiveToolProbeShell returns the normalized Tier 6 shell probe mode.
func (c Config) EffectiveToolProbeShell() string {
	mode := strings.TrimSpace(c.ToolProbeShell)
	if mode == "" {
		return toolpath.ShellProbeLogin
	}
	return mode
}

// EffectiveToolDetectMason reports whether Neovim Mason's bin directory should
// be included during Tier 6 toolchain probing (default true).
func (c Config) EffectiveToolDetectMason() bool {
	return c.ToolDetectMason == nil || *c.ToolDetectMason
}

// ToolsDir returns the local managed tools root directory next to config.json.
func (c Config) ToolsDir() string {
	cfgPath := c.FilePath
	if cfgPath == "" {
		cfgPath = Path()
	}
	return filepath.Join(filepath.Dir(cfgPath), "tools")
}

// ManagedBinDir returns the local managed tools bin directory (<ToolsDir>/bin).
func (c Config) ManagedBinDir() string {
	return filepath.Join(c.ToolsDir(), "bin")
}

// EffectiveToolRecipes returns the active (non-disabled) managed tool recipes
// merged with user config overrides.
func (c Config) EffectiveToolRecipes() ([]toolmgr.Recipe, error) {
	return toolmgr.MergeRecipes(c.ToolRecipes, c.ToolCatalogDisableBuiltin, false)
}

// EffectiveAllToolRecipes returns all merged managed tool recipes including
// disabled entries (for settings/catalog management UI).
func (c Config) EffectiveAllToolRecipes() ([]toolmgr.Recipe, error) {
	return toolmgr.MergeRecipes(c.ToolRecipes, c.ToolCatalogDisableBuiltin, true)
}

// EffectiveExtraPathsForHost returns ordered extraPaths for local (host == "")
// or Remote-SSH (host != "") execution.
func (c Config) EffectiveExtraPathsForHost(host string) []string {
	var out []string
	if host != "" {
		if hc, ok := c.SSH.Hosts[host]; ok {
			out = append(out, hc.ExtraPaths...)
		}
		out = append(out, c.SSH.ExtraPaths...)
	}
	out = append(out, c.ExtraPaths...)
	return out
}

// EffectiveToolsForHost returns merged tool binary overrides for local or SSH host.
func (c Config) EffectiveToolsForHost(host string) map[string]string {
	var merged map[string]string
	if len(c.Tools) > 0 {
		merged = make(map[string]string, len(c.Tools))
		for k, v := range c.Tools {
			if strings.TrimSpace(v) != "" {
				merged[k] = v
			}
		}
	}
	if host != "" {
		if hc, ok := c.SSH.Hosts[host]; ok && len(hc.Tools) > 0 {
			if merged == nil {
				merged = make(map[string]string, len(hc.Tools))
			}
			for k, v := range hc.Tools {
				if strings.TrimSpace(v) != "" {
					merged[k] = v
				}
			}
		}
	}
	return merged
}

// EffectiveServerForHost returns the built-in LSP server configuration for key,
// merging per-SSH-host overrides when host is non-empty.
func (c Config) EffectiveServerForHost(host, key string) Server {
	base := c.Servers[key]
	if host == "" {
		return base
	}
	hc, ok := c.SSH.Hosts[host]
	if !ok || len(hc.Servers) == 0 {
		return base
	}
	ov, ok := hc.Servers[key]
	if !ok {
		return base
	}
	if ov.Disabled != nil {
		base.Disabled = *ov.Disabled
	}
	if strings.TrimSpace(ov.Command) != "" {
		if ov.Command != base.Command && ov.Fallbacks == nil {
			base.Fallbacks = nil
		}
		base.Command = ov.Command
	}
	if ov.Args != nil {
		cp := make([]string, len(*ov.Args))
		copy(cp, *ov.Args)
		base.Args = cp
	}
	if ov.Fallbacks != nil {
		cp := make([]ServerCommand, len(*ov.Fallbacks))
		copy(cp, *ov.Fallbacks)
		base.Fallbacks = cp
	}
	if len(ov.Env) > 0 {
		env := make(map[string]string, len(base.Env)+len(ov.Env))
		for k, v := range base.Env {
			env[k] = v
		}
		for k, v := range ov.Env {
			env[k] = v
		}
		base.Env = env
	}
	if ov.InitTimeoutSec > 0 {
		base.InitTimeoutSec = ov.InitTimeoutSec
	}
	if ov.CacheKey != "" {
		base.CacheKey = ov.CacheKey
	}
	if len(ov.Settings) > 0 {
		base.Settings = ov.Settings
	}
	if len(ov.InitializationOptions) > 0 {
		base.InitializationOptions = ov.InitializationOptions
	}
	return base
}

// ToolResolverConfig builds a toolpath.ResolverConfig from c for the given host
// (empty string for local workspaces).
func (c Config) ToolResolverConfig(host string, disableSystemProbe bool) toolpath.ResolverConfig {
	return toolpath.ResolverConfig{
		ManagedBinDir:      c.ManagedBinDir(),
		ExtraPaths:         c.EffectiveExtraPathsForHost(host),
		ToolOverrides:      c.EffectiveToolsForHost(host),
		ShellProbeMode:     c.EffectiveToolProbeShell(),
		DetectMason:        c.EffectiveToolDetectMason(),
		DisableSystemProbe: disableSystemProbe,
	}
}

// ValidateToolOverridePath checks whether raw is a valid value for tools.<toolID>.
// Non-project-local tools (such as rg, git, ssh, and managed installer runtimes)
// must be a bare command name, absolute path, or ~/path so diagnostics and
// execution never diverge across working directories.
func ValidateToolOverridePath(toolID, raw string) error {
	return validateToolOverridePath(toolID, raw, false)
}

// ValidateRemoteToolOverridePath validates a tool override path targeting a
// remote SSH host, accepting POSIX absolute paths (such as /usr/local/bin/rg)
// even when SunBook runs on Windows.
func ValidateRemoteToolOverridePath(toolID, raw string) error {
	return validateToolOverridePath(toolID, raw, true)
}

func validateToolOverridePath(toolID, raw string, allowPOSIXAbs bool) error {
	s := strings.TrimSpace(raw)
	if s == "" || toolID == "ruff" {
		return nil
	}
	if s == "~" || strings.HasPrefix(s, "~/") || (filepath.Separator == '\\' && strings.HasPrefix(s, `~\`)) {
		return nil
	}
	if !strings.ContainsRune(s, '/') && (filepath.Separator == '/' || !strings.ContainsRune(s, filepath.Separator)) {
		return nil
	}
	if filepath.IsAbs(s) || (allowPOSIXAbs && strings.HasPrefix(s, "/")) {
		return nil
	}
	return fmt.Errorf("tools.%s must be a bare command name, absolute path, or ~/path (relative paths are not allowed)", toolID)
}

func validateToolsMap(prefix string, tools map[string]string, allowPOSIXAbs bool) error {
	for id, raw := range tools {
		if err := validateToolOverridePath(id, raw, allowPOSIXAbs); err != nil {
			return fmt.Errorf("%s.%s: %w", prefix, id, err)
		}
	}
	return nil
}

func hasJSONKeyFold(m map[string]json.RawMessage, target string) bool {
	for k := range m {
		if strings.EqualFold(k, target) {
			return true
		}
	}
	return false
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

// DoctorOptions supplies workspace and resolver context to DoctorWithOptions.
type DoctorOptions struct {
	WorkspaceRoot string
	Trusted       bool
	HostAlias     string
	Resolver      *toolpath.Resolver
}

func Doctor(c Config) string {
	return DoctorWithOptions(c, DoctorOptions{})
}

func DoctorWithOptions(c Config, opts DoctorOptions) string {
	r := opts.Resolver
	if r == nil {
		r = toolpath.NewResolver(c.ToolResolverConfig(opts.HostAlias, false))
	}
	out := "SunBook dependency check\n\n"
	serverOrder := []string{"go", "python", "typescript"}
	seenServers := map[string]bool{"go": true, "python": true, "typescript": true}
	for _, key := range sortedMapKeys(c.Servers) {
		if !seenServers[key] {
			seenServers[key] = true
			serverOrder = append(serverOrder, key)
		}
	}
	for _, key := range serverOrder {
		s := c.EffectiveServerForHost(opts.HostAlias, key)
		label := s.Command
		if label == "" {
			label = key + " LSP"
		}
		if s.Disabled || strings.TrimSpace(s.Command) == "" {
			out += fmt.Sprintf("%-27s DISABLED (editing remains available)\n", label)
			continue
		}
		primary, fallbacks := s.ToCandidates()
		res, e := r.Resolve(toolpath.ResolveRequest{
			Primary:           primary,
			Fallbacks:         fallbacks,
			WorkspaceRoot:     opts.WorkspaceRoot,
			Trusted:           opts.Trusted,
			AllowProjectLocal: true,
			PythonPath:        c.PythonPath,
		})
		if e != nil {
			out += fmt.Sprintf("%-27s MISSING (editing remains available)\n", label)
		} else if res.UsedFallback {
			out += fmt.Sprintf("%-27s %s %s (fallback: %s)\n", label, res.Path, res.Tag(), res.Command)
		} else {
			out += fmt.Sprintf("%-27s %s %s\n", label, res.Path, res.Tag())
		}
	}
	seenTools := map[string]bool{}
	for _, tool := range []struct {
		id           string
		name         string
		projectLocal bool
	}{
		{"git", "git", false},
		{"rg", "rg", false},
		{"ruff", "ruff", true},
		{"ssh", c.SSH.Binary, false},
		{"", c.Shell, false},
	} {
		cmdName := strings.TrimSpace(tool.name)
		if cmdName == "" {
			continue
		}
		seenTools[cmdName] = true
		wsRoot := ""
		if tool.projectLocal {
			wsRoot = opts.WorkspaceRoot
		}
		res, e := r.Resolve(toolpath.ResolveRequest{
			ToolID:            tool.id,
			Primary:           toolpath.Candidate{Command: cmdName},
			WorkspaceRoot:     wsRoot,
			Trusted:           opts.Trusted,
			AllowProjectLocal: tool.projectLocal,
			PythonPath:        c.PythonPath,
		})
		if e != nil {
			out += fmt.Sprintf("%-27s MISSING\n", cmdName)
		} else {
			out += fmt.Sprintf("%-27s %s %s\n", cmdName, res.Path, res.Tag())
		}
	}
	for _, key := range sortedMapKeys(c.Formatters) {
		fc := c.Formatters[key]
		cmdName := strings.TrimSpace(fc.Command)
		if cmdName == "" || seenTools[cmdName] {
			continue
		}
		seenTools[cmdName] = true
		res, e := r.Resolve(toolpath.ResolveRequest{
			ToolID:            cmdName,
			Primary:           toolpath.Candidate{Command: cmdName},
			WorkspaceRoot:     opts.WorkspaceRoot,
			Trusted:           opts.Trusted,
			AllowProjectLocal: true,
			PythonPath:        c.PythonPath,
		})
		if e != nil {
			out += fmt.Sprintf("%-27s MISSING (optional formatter)\n", cmdName)
		} else {
			out += fmt.Sprintf("%-27s %s %s\n", cmdName, res.Path, res.Tag())
		}
	}

	summary := r.SearchSummary(opts.WorkspaceRoot, opts.Trusted, nil)
	out += "\nTool resolution:\n"
	out += fmt.Sprintf("  Managed bin:    %s\n", summary.ManagedBinDir)
	if len(summary.ExtraPaths) > 0 {
		out += fmt.Sprintf("  Extra paths:    %s\n", strings.Join(summary.ExtraPaths, string(os.PathListSeparator)))
	} else {
		out += "  Extra paths:    (none; configure extraPaths in config.json)\n"
	}
	if len(summary.ProjectDirs) > 0 {
		dirs := make([]string, 0, len(summary.ProjectDirs))
		for _, sd := range summary.ProjectDirs {
			dirs = append(dirs, sd.Dir)
		}
		out += fmt.Sprintf("  Project env:    %s\n", strings.Join(dirs, string(os.PathListSeparator)))
	}
	if summary.ProbeDisabled {
		out += "  Toolchain probe: disabled\n"
	} else {
		out += fmt.Sprintf("  Shell probe:    %s (probed %d dirs)\n", summary.ShellMode, len(summary.ProbedDirs))
	}
	if recipes, err := c.EffectiveToolRecipes(); err == nil {
		out += fmt.Sprintf("  Install catalog: %d recipe(s) active (F1 -> Tools: Manage Language Servers & Tools)\n", len(recipes))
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
	out += fmt.Sprintf("Copy sheet:     %s\n", c.EffectiveCopyModeNativeSheet())
	out += "\nACP Agents (optional; run in trusted workspaces):\n"
	for _, id := range SortedAgentIDs(c.Agents) {
		ag := c.Agents[id]
		if ag.Disabled {
			out += fmt.Sprintf("  %-25s disabled\n", id)
			continue
		}
		res, e := r.Resolve(toolpath.ResolveRequest{
			ToolID:  "acp:" + id,
			Primary: toolpath.Candidate{Command: ag.Command},
		})
		p := "not found (optional)"
		if e == nil {
			p = fmt.Sprintf("%s %s", res.Path, res.Tag())
		} else if id == "claude" || id == "codex" || id == "gemini" {
			if npxRes, ne := r.Resolve(toolpath.ResolveRequest{Primary: toolpath.Candidate{Command: "npx"}}); ne == nil {
				p = fmt.Sprintf("auto via %s", npxRes.Path)
			}
		}
		out += fmt.Sprintf("  %-25s %s (%s)\n", id, p, ag.Command)
	}
	out += "\nInstall missing tools via F1 -> Tools: Manage Language Servers & Tools, or add extraPaths in config.json.\n"
	return out
}
