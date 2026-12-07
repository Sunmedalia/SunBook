// Package plugin implements the versioned SunBook local process extension API.
// macOS additionally requires a restricted OS sandbox for each plugin process.
package plugin

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/rivo/uniseg"
)

const ProtocolVersion = 1
const MaxMessage = 4 * 1024 * 1024
const ReadDocument = "document.read"
const EditDocument = "document.edit"
const Network = "network"
const WriteTerminal = "terminal.write"
const InlineCompletion = "completion.inline"
const LSPServer = "lsp.server"
const SystemMetrics = "system.metrics"

type ToolbarAction struct {
	Location string `json:"location"`
	Label    string `json:"label"`
	Icon     string `json:"icon,omitempty"`
}

type StatusBarItem struct {
	ID              string `json:"id"`
	Command         string `json:"command"`
	OnClick         string `json:"onClick,omitempty"`
	IntervalSeconds int    `json:"intervalSeconds,omitempty"`
	Placeholder     string `json:"placeholder,omitempty"`
	Priority        int    `json:"priority,omitempty"`
}

func (s StatusBarItem) EffectiveInterval() time.Duration {
	secs := s.IntervalSeconds
	if secs <= 0 {
		secs = 2
	}
	if secs > 300 {
		secs = 300
	}
	return time.Duration(secs) * time.Second
}

type InlineCompletionConfig struct {
	Command        string   `json:"command"`
	DebounceMs     int      `json:"debounceMs,omitempty"`
	MaxPrefixBytes int      `json:"maxPrefixBytes,omitempty"`
	MaxSuffixBytes int      `json:"maxSuffixBytes,omitempty"`
	Languages      []string `json:"languages,omitempty"`
}

func (c *InlineCompletionConfig) EffectiveDebounce() time.Duration {
	if c == nil || c.DebounceMs <= 0 {
		return 400 * time.Millisecond
	}
	ms := c.DebounceMs
	if ms < 150 {
		ms = 150
	}
	if ms > 3000 {
		ms = 3000
	}
	return time.Duration(ms) * time.Millisecond
}

func (c *InlineCompletionConfig) EffectiveMaxPrefix() int {
	if c == nil || c.MaxPrefixBytes <= 0 {
		return 12288
	}
	n := c.MaxPrefixBytes
	if n < 256 {
		n = 256
	}
	if n > 65536 {
		n = 65536
	}
	return n
}

func (c *InlineCompletionConfig) EffectiveMaxSuffix() int {
	if c == nil || c.MaxSuffixBytes <= 0 {
		return 4096
	}
	n := c.MaxSuffixBytes
	if n > 32768 {
		n = 32768
	}
	return n
}

func (c *InlineCompletionConfig) SupportsLanguage(lang string) bool {
	if c == nil {
		return false
	}
	if len(c.Languages) == 0 {
		return true
	}
	if lang == "" {
		return false
	}
	lang = strings.ToLower(lang)
	for _, allowed := range c.Languages {
		if strings.ToLower(allowed) == lang {
			return true
		}
	}
	return false
}

type SystemMetricsConfig struct {
	DiskPathsSetting string `json:"diskPathsSetting,omitempty"`
}

type Command struct {
	ID           string         `json:"id"`
	Title        string         `json:"title"`
	SettingsTest bool           `json:"settingsTest,omitempty"`
	Toolbar      *ToolbarAction `json:"toolbar,omitempty"`
}
type Manifest struct {
	Schema              string                  `json:"$schema,omitempty"`
	ID                  string                  `json:"id"`
	Name                string                  `json:"name"`
	Version             string                  `json:"version"`
	APIVersion          int                     `json:"apiVersion"`
	Description         string                  `json:"description,omitempty"`
	Runtime             string                  `json:"runtime,omitempty"`
	Command             []string                `json:"command,omitempty"`
	Permissions         []string                `json:"permissions"`
	Commands            []Command               `json:"commands"`
	StatusBar           []StatusBarItem         `json:"statusBar,omitempty"`
	InlineCompletion    *InlineCompletionConfig `json:"inlineCompletion,omitempty"`
	SystemMetrics       *SystemMetricsConfig    `json:"systemMetrics,omitempty"`
	LanguageServers     []LanguageServerConfig  `json:"languageServers,omitempty"`
	Settings            []Setting               `json:"settings,omitempty"`
	SettingsTestCommand string                  `json:"settingsTestCommand,omitempty"`
}

func (m Manifest) IsDeclarative() bool      { return m.Runtime == "declarative" }
func (m Manifest) HasLanguageServers() bool { return len(m.LanguageServers) > 0 }

func (m Manifest) IsInlineCompletionCommand(command string) bool {
	return command != "" && m.InlineCompletion != nil && m.InlineCompletion.Command == command
}

func (m Manifest) IsStatusBarCommand(command string) bool {
	if command == "" {
		return false
	}
	for _, sb := range m.StatusBar {
		if sb.Command == command {
			return true
		}
	}
	return false
}

type Preference struct {
	Enabled     bool   `json:"enabled"`
	Fingerprint string `json:"fingerprint"`
}
type Entry struct {
	Directory, Fingerprint string
	Manifest               Manifest
	Error                  string
}

var identifier = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,63}$`)
var version = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(?:-[A-Za-z0-9.-]+)?$`)

// ErrRemovedWasmRuntime is returned when a manifest still declares the removed
// WebAssembly WASI runtime ("wasm").
var ErrRemovedWasmRuntime = errors.New(`plugin runtime "wasm" (WebAssembly WASI) has been removed; update to a process plugin from Store or reinstall a local process package`)

func probeRemovedWasmManifest(raw []byte, dir string) (Manifest, bool) {
	var legacy struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		Version     string `json:"version"`
		APIVersion  int    `json:"apiVersion"`
		Description string `json:"description"`
		Runtime     string `json:"runtime"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(&legacy); err != nil {
		return Manifest{}, false
	}
	if dec.Decode(new(any)) != io.EOF {
		return Manifest{}, false
	}
	if legacy.Runtime != "wasm" {
		return Manifest{}, false
	}
	m := Manifest{Runtime: "wasm"}
	if identifier.MatchString(legacy.ID) && legacy.ID == filepath.Base(dir) {
		m.ID = legacy.ID
		if label(legacy.Name, 80) {
			m.Name = legacy.Name
		}
		if version.MatchString(legacy.Version) && legacy.APIVersion == ProtocolVersion {
			m.Version = legacy.Version
		}
		if utf8.RuneCountInString(legacy.Description) <= 500 {
			m.Description = legacy.Description
		}
	}
	return m, true
}

func label(s string, max int) bool {
	return strings.TrimSpace(s) != "" && utf8.RuneCountInString(s) <= max && strings.IndexFunc(s, unicode.IsControl) < 0
}
func (m Manifest) Allows(permission string) bool {
	for _, p := range m.Permissions {
		if p == permission {
			return true
		}
	}
	return false
}
func ReadManifest(dir string) (Entry, error) {
	absolute, err := filepath.Abs(dir)
	if err != nil {
		return Entry{Directory: dir}, err
	}
	dir = absolute
	entry := Entry{Directory: dir}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return entry, err
	}
	entry.Directory = dir
	f, err := openPluginFile(filepath.Join(dir, "plugin.json"))
	if err != nil {
		return entry, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 64*1024+1))
	if err != nil {
		return entry, err
	}
	if !utf8.Valid(raw) {
		return entry, errors.New("manifest must be UTF-8")
	}
	if len(raw) > 64*1024 {
		return entry, errors.New("manifest exceeds 64 KiB")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&entry.Manifest); err != nil {
		if legacy, ok := probeRemovedWasmManifest(raw, dir); ok {
			entry.Manifest = legacy
			return entry, ErrRemovedWasmRuntime
		}
		return entry, fmt.Errorf("manifest: %w", err)
	}
	if decoder.Decode(new(any)) != io.EOF {
		return entry, errors.New("manifest must contain one JSON object")
	}
	m := entry.Manifest
	if !identifier.MatchString(m.ID) || m.ID != filepath.Base(dir) {
		return entry, errors.New("plugin id must match its folder name and use lowercase letters, numbers, dots or hyphens")
	}
	if !label(m.Name, 80) || !version.MatchString(m.Version) || utf8.RuneCountInString(m.Description) > 500 {
		return entry, errors.New("invalid plugin name, version or description")
	}
	if m.APIVersion != ProtocolVersion {
		return entry, fmt.Errorf("unsupported plugin API %d; host supports %d", m.APIVersion, ProtocolVersion)
	}
	if m.Runtime == "wasm" {
		return entry, ErrRemovedWasmRuntime
	}
	if m.Runtime != "" && m.Runtime != "process" && m.Runtime != "declarative" {
		return entry, fmt.Errorf("unsupported plugin runtime %q", m.Runtime)
	}
	if m.IsDeclarative() {
		if len(m.Command) != 0 {
			return entry, errors.New("declarative plugins must not declare command")
		}
		if len(m.Commands) != 0 {
			return entry, errors.New("declarative plugins must not declare commands")
		}
		if len(m.StatusBar) != 0 {
			return entry, errors.New("declarative plugins must not declare statusBar")
		}
		if m.InlineCompletion != nil {
			return entry, errors.New("declarative plugins must not declare inlineCompletion")
		}
		if m.SystemMetrics != nil {
			return entry, errors.New("declarative plugins must not declare systemMetrics")
		}
		if m.SettingsTestCommand != "" {
			return entry, errors.New("declarative plugins must not declare settingsTestCommand")
		}
		if len(m.LanguageServers) == 0 {
			return entry, errors.New("declarative plugins must declare at least one languageServer")
		}
	} else {
		if len(m.Command) == 0 || len(m.Command) > 32 {
			return entry, errors.New("command must be an argv array of 1–32 entries")
		}
		for _, arg := range m.Command {
			if arg == "" || len(arg) > 4096 || strings.ContainsRune(arg, 0) {
				return entry, errors.New("invalid process argument")
			}
		}
	}
	permissions := map[string]bool{}
	for _, p := range m.Permissions {
		if p != ReadDocument && p != EditDocument && p != Network && p != WriteTerminal && p != InlineCompletion && p != LSPServer && p != SystemMetrics {
			return entry, fmt.Errorf("unknown permission %q", p)
		}
		if m.IsDeclarative() && p != LSPServer {
			return entry, fmt.Errorf("declarative plugins do not support the %s permission", p)
		}
		if permissions[p] {
			return entry, errors.New("duplicate permission")
		}
		permissions[p] = true
	}
	if permissions[EditDocument] && !permissions[ReadDocument] {
		return entry, errors.New("document.edit also requires document.read")
	}
	if !m.IsDeclarative() && (len(m.Commands) == 0 || len(m.Commands) > 64) {
		return entry, errors.New("declare 1–64 commands")
	}
	seen := map[string]bool{}
	editorToolbarCount := 0
	for _, c := range m.Commands {
		if !identifier.MatchString(c.ID) || !label(c.Title, 100) || seen[c.ID] {
			return entry, errors.New("invalid or duplicate contributed command")
		}
		if c.Toolbar != nil {
			if c.Toolbar.Location != "editor" {
				return entry, fmt.Errorf("unsupported toolbar location %q", c.Toolbar.Location)
			}
			if !validToolbarLabel(c.Toolbar.Label) {
				return entry, errors.New("invalid toolbar button label")
			}
			if !validToolbarIcon(c.Toolbar.Icon) {
				return entry, fmt.Errorf("unsupported toolbar icon %q", c.Toolbar.Icon)
			}
			if c.SettingsTest || m.SettingsTestCommand == c.ID {
				return entry, errors.New("settings test commands cannot declare editor toolbar buttons")
			}
			editorToolbarCount++
			if editorToolbarCount > 2 {
				return entry, errors.New("declare at most 2 editor toolbar buttons")
			}
		}
		seen[c.ID] = true
	}
	if err = m.validateSettings(); err != nil {
		return entry, err
	}
	if err = m.validateStatusBar(seen); err != nil {
		return entry, err
	}
	if err = m.validateInlineCompletion(seen, permissions); err != nil {
		return entry, err
	}
	if err = m.validateSystemMetrics(permissions); err != nil {
		return entry, err
	}
	if err = m.validateLanguageServers(dir, permissions); err != nil {
		return entry, err
	}
	entry.Fingerprint, err = fingerprintPackage(dir, raw)
	return entry, err
}

func (m Manifest) validateSystemMetrics(permissions map[string]bool) error {
	sm := m.SystemMetrics
	if sm == nil {
		return nil
	}
	if !permissions[SystemMetrics] {
		return errors.New("systemMetrics requires the system.metrics permission")
	}
	if sm.DiskPathsSetting != "" {
		found := false
		for _, s := range m.Settings {
			if s.ID == sm.DiskPathsSetting {
				if s.Type != "string" {
					return fmt.Errorf("systemMetrics diskPathsSetting %q must reference a declared string setting", sm.DiskPathsSetting)
				}
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("systemMetrics diskPathsSetting %q references undeclared setting", sm.DiskPathsSetting)
		}
	}
	return nil
}

func (m Manifest) validateInlineCompletion(declaredCommands map[string]bool, permissions map[string]bool) error {
	ic := m.InlineCompletion
	if ic == nil {
		return nil
	}
	if !permissions[InlineCompletion] {
		return errors.New("inlineCompletion requires the completion.inline permission")
	}
	if !declaredCommands[ic.Command] {
		return fmt.Errorf("inlineCompletion references undeclared command %q", ic.Command)
	}
	if m.IsSettingsTest(ic.Command) {
		return errors.New("inlineCompletion command cannot reference a settings test command")
	}
	if m.IsStatusBarCommand(ic.Command) {
		return errors.New("inlineCompletion command cannot reference a status bar command")
	}
	for _, cmd := range m.Commands {
		if cmd.ID == ic.Command && cmd.Toolbar != nil {
			return errors.New("inlineCompletion command cannot declare an editor toolbar button")
		}
	}
	if ic.DebounceMs != 0 && (ic.DebounceMs < 150 || ic.DebounceMs > 3000) {
		return errors.New("inlineCompletion debounceMs must be between 150 and 3000")
	}
	if ic.MaxPrefixBytes != 0 && (ic.MaxPrefixBytes < 256 || ic.MaxPrefixBytes > 65536) {
		return errors.New("inlineCompletion maxPrefixBytes must be between 256 and 65536")
	}
	if ic.MaxSuffixBytes < 0 || ic.MaxSuffixBytes > 32768 {
		return errors.New("inlineCompletion maxSuffixBytes must be between 0 and 32768")
	}
	if len(ic.Languages) > 64 {
		return errors.New("inlineCompletion languages supports at most 64 entries")
	}
	seenLang := map[string]bool{}
	for _, lang := range ic.Languages {
		if !identifier.MatchString(lang) || seenLang[lang] {
			return fmt.Errorf("invalid or duplicate inlineCompletion language %q", lang)
		}
		seenLang[lang] = true
	}
	return nil
}

func (m Manifest) validateStatusBar(declaredCommands map[string]bool) error {
	if len(m.StatusBar) > 2 {
		return errors.New("declare at most 2 status bar items")
	}
	seenIDs := map[string]bool{}
	for _, sb := range m.StatusBar {
		if !identifier.MatchString(sb.ID) || seenIDs[sb.ID] {
			return errors.New("invalid or duplicate status bar item id")
		}
		seenIDs[sb.ID] = true
		if !declaredCommands[sb.Command] {
			return fmt.Errorf("status bar item %q references undeclared command %q", sb.ID, sb.Command)
		}
		if m.IsSettingsTest(sb.Command) {
			return errors.New("status bar command cannot reference a settings test command")
		}
		if sb.OnClick != "" {
			if !declaredCommands[sb.OnClick] {
				return fmt.Errorf("status bar item %q onClick references undeclared command %q", sb.ID, sb.OnClick)
			}
			if m.IsSettingsTest(sb.OnClick) {
				return errors.New("status bar onClick cannot reference a settings test command")
			}
		}
		if sb.IntervalSeconds < 0 || sb.IntervalSeconds > 300 {
			return errors.New("status bar intervalSeconds must be between 1 and 300")
		}
		if sb.Priority < -100 || sb.Priority > 100 {
			return errors.New("status bar priority must be between -100 and 100")
		}
		if sb.Placeholder != "" && !validStatusBarText(sb.Placeholder, 120, 40) {
			return errors.New("invalid status bar placeholder text")
		}
	}
	return nil
}

func validStatusBarText(s string, maxBytes, maxWidth int) bool {
	if len(s) > maxBytes || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return false
		}
	}
	return uniseg.StringWidth(s) <= maxWidth
}

func validToolbarLabel(s string) bool {
	if !label(s, 20) {
		return false
	}
	for _, r := range s {
		if unicode.Is(unicode.Cf, r) {
			return false
		}
	}
	w := uniseg.StringWidth(strings.TrimSpace(s))
	return w >= 1 && w <= 20
}

func validToolbarIcon(icon string) bool {
	switch icon {
	case "", "terminal", "send", "play", "spark", "code", "file", "search":
		return true
	}
	return false
}

func Discover(dir string) ([]Entry, error) {
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var found []Entry
	for _, d := range entries {
		if !d.IsDir() || strings.HasPrefix(d.Name(), ".") {
			continue
		}
		entry, err := ReadManifest(filepath.Join(dir, d.Name()))
		if err != nil {
			if entry.Manifest.ID != d.Name() {
				entry.Manifest.Version = ""
				entry.Manifest.Name = ""
			}
			entry.Manifest.ID = d.Name()
			if !label(entry.Manifest.Name, 80) {
				entry.Manifest.Name = d.Name()
			}
			if !version.MatchString(entry.Manifest.Version) {
				entry.Manifest.Version = ""
			}
			entry.Error = err.Error()
		}
		found = append(found, entry)
	}
	return found, nil
}
