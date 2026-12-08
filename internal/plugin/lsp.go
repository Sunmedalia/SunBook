package plugin

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	MaxLanguageServers           = 8
	MaxLanguageServerArgs        = 64
	MaxLanguageServerExtensions  = 32
	MaxLanguageServerFileNames   = 16
	MinLSPInitTimeoutSeconds     = 5
	MaxLSPInitTimeoutSeconds     = 120
	DefaultLSPInitTimeoutSeconds = 15
)

var (
	extensionPattern      = regexp.MustCompile(`^\.[a-z0-9][a-z0-9.+-]{0,31}$`)
	langIDPattern         = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	settingBindingSegment = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_-]{0,63}$`)
)

// LanguageServerConfig declares an external stdio Language Server managed by
// the host in trusted workspaces. Requires the "lsp.server" permission.
type LanguageServerConfig struct {
	ID                    string            `json:"id"`
	Command               string            `json:"command"`
	Args                  []string          `json:"args,omitempty"`
	CommandSetting        string            `json:"commandSetting,omitempty"`
	ArgsSetting           string            `json:"argsSetting,omitempty"`
	Extensions            []string          `json:"extensions,omitempty"`
	FileNames             []string          `json:"fileNames,omitempty"`
	LanguageID            string            `json:"languageId,omitempty"`
	LanguageIDs           map[string]string `json:"languageIds,omitempty"`
	CommentPrefix         string            `json:"commentPrefix,omitempty"`
	InitTimeoutSeconds    int               `json:"initTimeoutSeconds,omitempty"`
	Priority              int               `json:"priority,omitempty"`
	Exclusive             bool              `json:"exclusive,omitempty"`
	DisabledCapabilities  []string          `json:"disabledCapabilities,omitempty"`
	Settings              map[string]any    `json:"settings,omitempty"`
	InitializationOptions map[string]any    `json:"initializationOptions,omitempty"`
	SettingBindings       map[string]string `json:"settingBindings,omitempty"`
}

// ResolvedLanguageServer is a concrete, host-ready language server definition
// after applying plugin settings and binding overrides.
type ResolvedLanguageServer struct {
	ID                    string
	Command               string
	Args                  []string
	Extensions            []string
	FileNames             []string
	LanguageID            string
	LanguageIDs           map[string]string
	CommentPrefix         string
	InitTimeoutSeconds    int
	Priority              int
	Exclusive             bool
	DisabledCapabilities  []string
	Settings              map[string]any
	InitializationOptions map[string]any
	IsPluginRelativeCmd   bool
}

// MatchesPath returns the normalized LSP languageId if path matches this
// server's declared file names or extensions.
func (r ResolvedLanguageServer) MatchesPath(path string) (string, bool) {
	if path == "" {
		return "", false
	}
	base := filepath.Base(path)
	lowerBase := strings.ToLower(base)
	for _, fn := range r.FileNames {
		if base == fn || lowerBase == strings.ToLower(fn) {
			if id := r.LanguageIDs[fn]; id != "" {
				return id, true
			}
			return r.LanguageID, r.LanguageID != ""
		}
	}
	ext := strings.ToLower(filepath.Ext(path))
	if ext != "" {
		for _, allowed := range r.Extensions {
			if ext == allowed {
				if id := r.LanguageIDs[allowed]; id != "" {
					return id, true
				}
				return r.LanguageID, r.LanguageID != ""
			}
		}
	}
	return "", false
}

// SplitArgs splits a user-supplied CLI argument string into an argv slice using
// shell-like quoting ('...', "...", and backslash escapes) without invoking a
// shell. Returns an error for unclosed quotes, control characters, or too many
// arguments.
func SplitArgs(raw string) ([]string, error) {
	if !utf8.ValidString(raw) {
		return nil, errors.New("extra arguments must be valid UTF-8")
	}
	for _, r := range raw {
		if r == 0 || (unicode.IsControl(r) && r != '\t') {
			return nil, errors.New("extra arguments cannot contain control characters")
		}
	}
	var (
		args    []string
		cur     strings.Builder
		inToken bool
		inS     bool
		inD     bool
		escaped bool
	)
	flush := func() error {
		if !inToken {
			return nil
		}
		if len(args) >= MaxLanguageServerArgs {
			return fmt.Errorf("too many arguments (max %d)", MaxLanguageServerArgs)
		}
		tok := cur.String()
		if len(tok) > 4096 {
			return errors.New("argument exceeds 4096 bytes")
		}
		args = append(args, tok)
		cur.Reset()
		inToken = false
		return nil
	}
	for _, r := range raw {
		if escaped {
			cur.WriteRune(r)
			inToken = true
			escaped = false
			continue
		}
		if inS {
			if r == '\'' {
				inS = false
			} else {
				cur.WriteRune(r)
			}
			continue
		}
		if inD {
			switch r {
			case '"':
				inD = false
			case '\\':
				escaped = true
			default:
				cur.WriteRune(r)
			}
			continue
		}
		switch r {
		case ' ', '\t':
			if err := flush(); err != nil {
				return nil, err
			}
		case '\'':
			inS = true
			inToken = true
		case '"':
			inD = true
			inToken = true
		case '\\':
			escaped = true
			inToken = true
		default:
			cur.WriteRune(r)
			inToken = true
		}
	}
	if escaped || inS || inD {
		return nil, errors.New("unterminated quote or escape in arguments")
	}
	if err := flush(); err != nil {
		return nil, err
	}
	return args, nil
}

// Resolve merges plugin settings (commandSetting, argsSetting, settingBindings)
// into a concrete ResolvedLanguageServer without mutating the manifest.
func (ls LanguageServerConfig) Resolve(pluginDir string, userSettings map[string]any, m Manifest) (ResolvedLanguageServer, error) {
	resolvedSettings, err := m.ResolveSettings(userSettings)
	if err != nil {
		return ResolvedLanguageServer{}, err
	}

	cmd := strings.TrimSpace(ls.Command)
	if ls.CommandSetting != "" {
		if raw, ok := resolvedSettings[ls.CommandSetting].(string); ok {
			if trimmed := strings.TrimSpace(raw); trimmed != "" {
				cmd = trimmed
			}
		}
	}
	if cmd == "" || len(cmd) > 4096 || strings.IndexFunc(cmd, unicode.IsControl) >= 0 {
		return ResolvedLanguageServer{}, fmt.Errorf("languageServer %q has invalid command", ls.ID)
	}

	isPluginRel := false
	if strings.HasPrefix(cmd, "./") {
		if pluginDir == "" {
			return ResolvedLanguageServer{}, fmt.Errorf("languageServer %q relative command requires plugin directory", ls.ID)
		}
		full, err := validateRelativePluginBinary(pluginDir, cmd)
		if err != nil {
			return ResolvedLanguageServer{}, err
		}
		cmd = full
		isPluginRel = true
	}

	args := append([]string(nil), ls.Args...)
	if ls.ArgsSetting != "" {
		if raw, ok := resolvedSettings[ls.ArgsSetting].(string); ok && strings.TrimSpace(raw) != "" {
			extra, err := SplitArgs(raw)
			if err != nil {
				return ResolvedLanguageServer{}, fmt.Errorf("languageServer %q %s: %w", ls.ID, ls.ArgsSetting, err)
			}
			for _, a := range extra {
				if err := validateArgTemplates(a); err != nil {
					return ResolvedLanguageServer{}, fmt.Errorf("languageServer %q %s: %w", ls.ID, ls.ArgsSetting, err)
				}
			}
			if len(args)+len(extra) > MaxLanguageServerArgs {
				return ResolvedLanguageServer{}, fmt.Errorf("languageServer %q exceeds max %d arguments", ls.ID, MaxLanguageServerArgs)
			}
			args = append(args, extra...)
		}
	}

	settingsMap := cloneAnyMap(ls.Settings)
	initOpts := cloneAnyMap(ls.InitializationOptions)
	for targetPath, settingID := range ls.SettingBindings {
		val, ok := resolvedSettings[settingID]
		if !ok {
			continue
		}
		if strings.HasPrefix(targetPath, "init.") {
			if initOpts == nil {
				initOpts = map[string]any{}
			}
			setDottedPath(initOpts, strings.TrimPrefix(targetPath, "init."), val)
		} else {
			if settingsMap == nil {
				settingsMap = map[string]any{}
			}
			setDottedPath(settingsMap, targetPath, val)
		}
	}

	timeout := ls.InitTimeoutSeconds
	if timeout <= 0 {
		timeout = DefaultLSPInitTimeoutSeconds
	}
	if timeout < MinLSPInitTimeoutSeconds {
		timeout = MinLSPInitTimeoutSeconds
	}
	if timeout > MaxLSPInitTimeoutSeconds {
		timeout = MaxLSPInitTimeoutSeconds
	}

	langIDs := make(map[string]string, len(ls.LanguageIDs))
	for k, v := range ls.LanguageIDs {
		langIDs[k] = v
	}

	return ResolvedLanguageServer{
		ID:                    ls.ID,
		Command:               cmd,
		Args:                  args,
		Extensions:            append([]string(nil), ls.Extensions...),
		FileNames:             append([]string(nil), ls.FileNames...),
		LanguageID:            ls.LanguageID,
		LanguageIDs:           langIDs,
		CommentPrefix:         ls.CommentPrefix,
		InitTimeoutSeconds:    timeout,
		Priority:              ls.Priority,
		Exclusive:             ls.Exclusive,
		DisabledCapabilities:  append([]string(nil), ls.DisabledCapabilities...),
		Settings:              settingsMap,
		InitializationOptions: initOpts,
		IsPluginRelativeCmd:   isPluginRel,
	}, nil
}

func (m Manifest) validateLanguageServers(dir string, permissions map[string]bool) error {
	if len(m.LanguageServers) == 0 {
		return nil
	}
	if !permissions[LSPServer] {
		return errors.New("languageServers requires the lsp.server permission")
	}
	if len(m.LanguageServers) > MaxLanguageServers {
		return fmt.Errorf("declare at most %d languageServers", MaxLanguageServers)
	}
	settingTypes := make(map[string]string, len(m.Settings))
	for _, s := range m.Settings {
		settingTypes[s.ID] = s.Type
	}
	seenIDs := make(map[string]bool, len(m.LanguageServers))
	for _, ls := range m.LanguageServers {
		seenPatterns := make(map[string]bool)
		if !identifier.MatchString(ls.ID) || seenIDs[ls.ID] {
			return fmt.Errorf("invalid or duplicate languageServer id %q", ls.ID)
		}
		seenIDs[ls.ID] = true

		if strings.TrimSpace(ls.Command) == "" || len(ls.Command) > 4096 || !utf8.ValidString(ls.Command) || strings.IndexFunc(ls.Command, unicode.IsControl) >= 0 {
			return fmt.Errorf("languageServer %q has invalid command", ls.ID)
		}
		if strings.HasPrefix(ls.Command, "./") {
			if _, err := validateRelativePluginBinary(dir, ls.Command); err != nil {
				return fmt.Errorf("languageServer %q: %w", ls.ID, err)
			}
		}

		if len(ls.Args) > MaxLanguageServerArgs {
			return fmt.Errorf("languageServer %q declares too many args (max %d)", ls.ID, MaxLanguageServerArgs)
		}
		for _, arg := range ls.Args {
			if arg == "" || len(arg) > 4096 || !utf8.ValidString(arg) || strings.IndexFunc(arg, unicode.IsControl) >= 0 {
				return fmt.Errorf("languageServer %q has invalid arg", ls.ID)
			}
			if err := validateArgTemplates(arg); err != nil {
				return fmt.Errorf("languageServer %q: %w", ls.ID, err)
			}
		}

		if ls.CommandSetting != "" {
			t, ok := settingTypes[ls.CommandSetting]
			if !ok || t != "string" {
				return fmt.Errorf("languageServer %q commandSetting %q must reference a declared string setting", ls.ID, ls.CommandSetting)
			}
		}
		if ls.ArgsSetting != "" {
			t, ok := settingTypes[ls.ArgsSetting]
			if !ok || t != "string" {
				return fmt.Errorf("languageServer %q argsSetting %q must reference a declared string setting", ls.ID, ls.ArgsSetting)
			}
		}

		if len(ls.Extensions) == 0 && len(ls.FileNames) == 0 {
			return fmt.Errorf("languageServer %q must declare at least one extension or fileName", ls.ID)
		}
		if len(ls.Extensions) > MaxLanguageServerExtensions {
			return fmt.Errorf("languageServer %q declares too many extensions (max %d)", ls.ID, MaxLanguageServerExtensions)
		}
		if len(ls.FileNames) > MaxLanguageServerFileNames {
			return fmt.Errorf("languageServer %q declares too many fileNames (max %d)", ls.ID, MaxLanguageServerFileNames)
		}

		if ls.LanguageID != "" && !langIDPattern.MatchString(ls.LanguageID) {
			return fmt.Errorf("languageServer %q has invalid languageId %q", ls.ID, ls.LanguageID)
		}

		declaredKeys := make(map[string]bool, len(ls.Extensions)+len(ls.FileNames))
		for _, ext := range ls.Extensions {
			if !extensionPattern.MatchString(ext) {
				return fmt.Errorf("languageServer %q has invalid extension %q", ls.ID, ext)
			}
			if declaredKeys[ext] || seenPatterns["ext:"+ext] {
				return fmt.Errorf("languageServer %q has duplicate extension %q", ls.ID, ext)
			}
			declaredKeys[ext] = true
			seenPatterns["ext:"+ext] = true
		}
		for _, fn := range ls.FileNames {
			if fn == "" || len(fn) > 128 || fn == "." || fn == ".." || strings.ContainsAny(fn, `/\`) || !utf8.ValidString(fn) || strings.IndexFunc(fn, unicode.IsControl) >= 0 {
				return fmt.Errorf("languageServer %q has invalid fileName %q", ls.ID, fn)
			}
			lower := strings.ToLower(fn)
			if declaredKeys[fn] || seenPatterns["file:"+lower] {
				return fmt.Errorf("languageServer %q has duplicate fileName %q", ls.ID, fn)
			}
			declaredKeys[fn] = true
			seenPatterns["file:"+lower] = true
		}
		for key, lid := range ls.LanguageIDs {
			if !declaredKeys[key] {
				return fmt.Errorf("languageServer %q languageIds key %q must match a declared extension or fileName", ls.ID, key)
			}
			if !langIDPattern.MatchString(lid) {
				return fmt.Errorf("languageServer %q has invalid languageIds value %q", ls.ID, lid)
			}
		}
		for key := range declaredKeys {
			if ls.LanguageID == "" && ls.LanguageIDs[key] == "" {
				return fmt.Errorf("languageServer %q missing languageId for %q", ls.ID, key)
			}
		}

		if ls.CommentPrefix != "" && (len(ls.CommentPrefix) > 8 || !utf8.ValidString(ls.CommentPrefix) || strings.IndexFunc(ls.CommentPrefix, unicode.IsControl) >= 0) {
			return fmt.Errorf("languageServer %q has invalid commentPrefix", ls.ID)
		}
		if ls.InitTimeoutSeconds != 0 && (ls.InitTimeoutSeconds < MinLSPInitTimeoutSeconds || ls.InitTimeoutSeconds > MaxLSPInitTimeoutSeconds) {
			return fmt.Errorf("languageServer %q initTimeoutSeconds must be between %d and %d", ls.ID, MinLSPInitTimeoutSeconds, MaxLSPInitTimeoutSeconds)
		}
		if len(ls.DisabledCapabilities) > 32 {
			return fmt.Errorf("languageServer %q declares too many disabledCapabilities (max 32)", ls.ID)
		}
		for _, capName := range ls.DisabledCapabilities {
			if strings.TrimSpace(capName) == "" || len(capName) > 128 || !utf8.ValidString(capName) || strings.IndexFunc(capName, unicode.IsControl) >= 0 {
				return fmt.Errorf("languageServer %q has invalid disabledCapabilities entry %q", ls.ID, capName)
			}
		}

		for targetPath, settingID := range ls.SettingBindings {
			if err := validateSettingBindingPath(targetPath); err != nil {
				return fmt.Errorf("languageServer %q settingBindings: %w", ls.ID, err)
			}
			if _, ok := settingTypes[settingID]; !ok {
				return fmt.Errorf("languageServer %q settingBindings references undeclared setting %q", ls.ID, settingID)
			}
		}
	}
	return nil
}

func validateRelativePluginBinary(dir, relCmd string) (string, error) {
	return validateRelativePluginBinaryForOS(goruntime.GOOS, dir, relCmd, openPluginFile)
}

func validateRelativePluginBinaryForOS(goos, dir, relCmd string, opener func(string) (*os.File, error)) (string, error) {
	if len(relCmd) > 256 || strings.ContainsRune(relCmd, 0) || strings.Contains(relCmd, `\`) {
		return "", errors.New("invalid relative language server binary path")
	}
	clean := filepath.Clean(filepath.FromSlash(relCmd))
	if clean == "." || clean == ".." || filepath.IsAbs(clean) || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", errors.New("relative language server binary must stay inside the plugin directory")
	}
	full := filepath.Join(dir, clean)
	candidates := []string{full}
	// On Windows, auto-resolve only to a PE .exe (never .cmd/.bat, which invoke
	// cmd.exe and are vulnerable to argument-splitting / command injection when
	// expanded workspace/cache paths contain cmd metacharacters).
	if goos == "windows" && !hasWindowsExecExt(full) {
		candidates = []string{full + ".exe", full}
	}
	var lastErr error
	for _, cand := range candidates {
		f, err := opener(cand)
		if err == nil {
			_ = f.Close()
			return cand, nil
		}
		lastErr = err
	}
	return "", fmt.Errorf("relative language server binary %q: %w", relCmd, lastErr)
}

func validateArgTemplates(arg string) error {
	rest := arg
	for {
		idx := strings.Index(rest, "${")
		if idx < 0 {
			return nil
		}
		rest = rest[idx+2:]
		end := strings.IndexByte(rest, '}')
		if end < 0 {
			return fmt.Errorf("unclosed template placeholder in arg %q", arg)
		}
		name := rest[:end]
		switch name {
		case "workspaceRoot", "cacheDir":
		default:
			return fmt.Errorf("unsupported template placeholder ${%s} in arg %q", name, arg)
		}
		rest = rest[end+1:]
	}
}

func validateSettingBindingPath(path string) error {
	if path == "" || len(path) > 256 {
		return fmt.Errorf("invalid binding path %q", path)
	}
	effective := strings.TrimPrefix(path, "init.")
	if effective == "" {
		return fmt.Errorf("invalid binding path %q", path)
	}
	parts := strings.Split(effective, ".")
	if len(parts) > 8 {
		return fmt.Errorf("binding path %q has too many segments", path)
	}
	for _, seg := range parts {
		if !settingBindingSegment.MatchString(seg) {
			return fmt.Errorf("invalid binding path segment %q in %q", seg, path)
		}
	}
	return nil
}

func cloneAnyMap(src map[string]any) map[string]any {
	if len(src) == 0 {
		return nil
	}
	out := make(map[string]any, len(src))
	for k, v := range src {
		out[k] = cloneAnyValue(v)
	}
	return out
}

func cloneAnyValue(v any) any {
	switch val := v.(type) {
	case map[string]any:
		return cloneAnyMap(val)
	case []any:
		cp := make([]any, len(val))
		for i, item := range val {
			cp[i] = cloneAnyValue(item)
		}
		return cp
	default:
		return v
	}
}

func setDottedPath(root map[string]any, dotted string, val any) {
	parts := strings.Split(dotted, ".")
	cur := root
	for i := 0; i < len(parts)-1; i++ {
		seg := parts[i]
		next, ok := cur[seg].(map[string]any)
		if !ok || next == nil {
			next = map[string]any{}
			cur[seg] = next
		}
		cur = next
	}
	cur[parts[len(parts)-1]] = val
}
