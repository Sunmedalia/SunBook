package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sunbook/internal/plugin"
	"sunbook/internal/toolmgr"
)

func SaveIcons(path, files, activity string) error {
	if !ValidFileIconMode(files) {
		return fmt.Errorf("fileIcons must be auto, nerd, expressive, or classic")
	}
	if !ValidActivityIconMode(activity) {
		return fmt.Errorf("activityIcons must be auto, nerd, unicode, or ascii")
	}
	return saveSettings(path, map[string]any{"fileIcons": files, "activityIcons": activity})
}

// Merge only the requested fields, preserving unknown keys, permissions and
// config symlinks. Atomic replacement also protects the first settings save.
func saveSettings(path string, changes map[string]any) error {
	return saveSettingsMode(path, changes, false)
}

func saveSettingsMode(path string, changes map[string]any, private bool) error {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	settings := map[string]json.RawMessage{}
	mode := os.FileMode(0600)
	data, err := os.ReadFile(path)
	if err == nil {
		if err = json.Unmarshal(data, &settings); err != nil {
			return fmt.Errorf("read config: %w", err)
		}
		if info, err := os.Stat(path); err == nil {
			mode = info.Mode().Perm()
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if private {
		mode = 0600
	}
	if settings == nil {
		settings = map[string]json.RawMessage{}
	}
	for key, value := range changes {
		encoded, err := json.Marshal(value)
		if err != nil {
			return err
		}
		for existing := range settings {
			if existing != key && strings.EqualFold(existing, key) {
				delete(settings, existing)
			}
		}
		settings[key] = encoded
	}
	data, err = json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".sunbook-config-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err = f.Chmod(mode); err != nil {
		return err
	}
	if _, err = f.Write(append(data, '\n')); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func SavePlugins(path string, preferences map[string]plugin.Preference) error {
	return saveSettings(path, map[string]any{"plugins": preferences})
}

func SavePluginProxy(path string, enabled bool) error {
	return saveSettings(path, map[string]any{"pluginUseGHProxy": enabled})
}

func SaveUpdateProxy(path string, enabled bool) error {
	return saveSettings(path, map[string]any{"updateUseGHProxy": enabled})
}

func SaveWordWrap(path, mode string) error {
	if mode != "on" && mode != "off" {
		return fmt.Errorf("wordWrap must be on or off")
	}
	return saveSettings(path, map[string]any{"wordWrap": mode})
}

func SaveTabSize(path string, size int) error {
	if size < 1 || size > 16 {
		return fmt.Errorf("tabSize must be between 1 and 16")
	}
	return saveSettings(path, map[string]any{"tabSize": size})
}

func SaveInsertSpaces(path string, enabled bool) error {
	return saveSettings(path, map[string]any{"insertSpaces": enabled})
}

func SaveTerminalScrollback(path string, lines int) error {
	if lines < 500 || lines > 100000 {
		return fmt.Errorf("terminalScrollback must be between 500 and 100000")
	}
	return saveSettings(path, map[string]any{"terminalScrollback": lines})
}

func SaveAutoPairs(path string, enabled bool) error {
	return saveSettings(path, map[string]any{"autoPairs": enabled})
}

func SaveRestoreSession(path string, enabled bool) error {
	return saveSettings(path, map[string]any{"restoreSession": enabled})
}

func SaveCompletionAutoTrigger(path string, enabled bool) error {
	return saveSettings(path, map[string]any{"completionAutoTrigger": enabled})
}

func SaveCompletionLocalFallback(path string, enabled bool) error {
	return saveSettings(path, map[string]any{"completionLocalFallback": enabled})
}

func SaveInlineCompletion(path string, enabled bool) error {
	return saveSettings(path, map[string]any{"inlineCompletion": enabled})
}

func SaveInlineCompletionPlugin(path, pluginID string) error {
	return saveSettings(path, map[string]any{"inlineCompletionPlugin": pluginID})
}

func SaveInlayHints(path string, enabled bool) error {
	return saveSettings(path, map[string]any{"inlayHints": enabled})
}

func SaveOverviewRuler(path string, enabled bool) error {
	return saveSettings(path, map[string]any{"overviewRuler": enabled})
}

func SaveStickyScroll(path string, enabled bool) error {
	return saveSettings(path, map[string]any{"stickyScroll": enabled})
}

func SaveStickyScrollMaxLines(path string, lines int) error {
	if lines < 1 || lines > 8 {
		return fmt.Errorf("stickyScrollMaxLines must be between 1 and 8")
	}
	return saveSettings(path, map[string]any{"stickyScrollMaxLines": lines})
}

func SaveMarkdownPreviewSyncScroll(path string, enabled bool) error {
	return saveSettings(path, map[string]any{"markdownPreviewSyncScroll": enabled})
}

// SaveMouseCapture records whether SunBook captures the mouse. Turning it off
// lets the host terminal (for example a browser terminal without OSC 52) do
// its own text selection and copy.
func SaveMouseCapture(path string, enabled bool) error {
	return saveSettings(path, map[string]any{"mouseCapture": enabled})
}

// SaveCopyModeNativeSheet records when Content Copy Mode (Alt+M) automatically
// opens the full-screen borderless Native Copy Sheet ("off", "unconfirmed", or "always").
func SaveCopyModeNativeSheet(path, mode string) error {
	mode = strings.ToLower(strings.TrimSpace(mode))
	if !ValidCopyModeNativeSheet(mode) {
		return fmt.Errorf("copyModeNativeSheet must be off, unconfirmed, or always")
	}
	return saveSettings(path, map[string]any{"copyModeNativeSheet": mode})
}

// ParseMouseCapture reads only the mouseCapture setting from raw config.json
// bytes, matching Load's case-insensitive key matching and null semantics while
// rejecting non-object top-level JSON values.
func ParseMouseCapture(data []byte) (bool, error) {
	defaultVal := Default().MouseCapture
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return defaultVal, fmt.Errorf("config: %w", err)
	}
	if raw == nil {
		return defaultVal, fmt.Errorf("config: expected JSON object")
	}
	partial := struct {
		MouseCapture bool `json:"mouseCapture"`
	}{
		MouseCapture: defaultVal,
	}
	if err := json.Unmarshal(data, &partial); err != nil {
		return defaultVal, fmt.Errorf("config: %w", err)
	}
	return partial.MouseCapture, nil
}

// LoadMouseCapture reads only the mouseCapture setting from path, falling back
// to Default().MouseCapture when the file or field is absent. Invalid JSON or
// non-boolean values return an error so callers can keep their current state
// while the file is being edited.
func LoadMouseCapture(path string) (bool, error) {
	defaultVal := Default().MouseCapture
	if path == "" {
		return defaultVal, nil
	}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return defaultVal, nil
	}
	if err != nil {
		return defaultVal, err
	}
	return ParseMouseCapture(data)
}

// SaveCompactUI records whether SunBook uses compact icon-only toolbar/panel
// labels and abbreviated terminal session titles.
func SaveCompactUI(path string, enabled bool) error {
	return saveSettings(path, map[string]any{"compactUI": enabled})
}

func SaveTrustedFolders(path string, folders []string) error {
	if folders == nil {
		folders = []string{}
	}
	return saveSettings(path, map[string]any{"trustedFolders": folders})
}

func SaveDefaultAgent(path, agentID string) error {
	return saveSettings(path, map[string]any{"defaultAgent": strings.TrimSpace(agentID)})
}

func SaveAgents(path string, agents map[string]AgentConfig) error {
	if agents == nil {
		agents = map[string]AgentConfig{}
	}
	return saveSettings(path, map[string]any{"agents": agents})
}

func SaveAgentReview(path string, review AgentReviewConfig) error {
	return saveSettings(path, map[string]any{"agentReview": review})
}

// SaveWorkspaceMode atomically persists the preferred top-level workspace mode
// ("ide", "ade", or "last").
func SaveWorkspaceMode(path, mode string) error {
	mode = strings.ToLower(strings.TrimSpace(mode))
	if !ValidWorkspaceMode(mode) {
		return fmt.Errorf("workspaceMode must be ide, ade, or last")
	}
	return saveSettings(path, map[string]any{"workspaceMode": mode})
}

// SaveADEConfig validates and atomically persists ADE mode configuration under
// the top-level "ade" key, replacing the stored "ade" object (callers should
// pass a complete ADEConfig, such as one loaded via Load).
func SaveADEConfig(path string, cfg ADEConfig) error {
	cleaned, err := validateADEConfigForSave(cfg)
	if err != nil {
		return err
	}
	return saveSettings(path, map[string]any{"ade": cleaned})
}

func SaveExtraPaths(path string, paths []string) error {
	if paths == nil {
		paths = []string{}
	}
	return saveSettings(path, map[string]any{"extraPaths": paths})
}

func SaveTools(path string, tools map[string]string) error {
	if tools == nil {
		tools = map[string]string{}
	}
	return saveSettings(path, map[string]any{"tools": tools})
}

func SaveToolRecipes(path string, recipes map[string]toolmgr.RecipeConfig) error {
	if recipes == nil {
		recipes = map[string]toolmgr.RecipeConfig{}
	}
	return saveSettings(path, map[string]any{"toolRecipes": recipes})
}

func SaveToolCatalogDisableBuiltin(path string, disabled bool) error {
	return saveSettings(path, map[string]any{"toolCatalogDisableBuiltin": disabled})
}

func SaveToolsUseGHProxy(path string, enabled bool) error {
	return saveSettings(path, map[string]any{"toolsUseGHProxy": enabled})
}

func SaveToolProbeShell(path, mode string) error {
	if !ValidToolProbeShell(mode) {
		return fmt.Errorf("toolProbeShell must be login, interactive, or off")
	}
	return saveSettings(path, map[string]any{"toolProbeShell": mode})
}

func SaveToolDetectMason(path string, enabled bool) error {
	return saveSettings(path, map[string]any{"toolDetectMason": enabled})
}

// SaveServers persists the top-level servers map atomically.
func SaveServers(path string, servers map[string]Server) error {
	if servers == nil {
		servers = map[string]Server{}
	}
	return saveSettings(path, map[string]any{"servers": servers})
}

// Keep per-plugin configuration outside packages and the general config file.
// API keys are stored as plaintext in an owner-only file, never in diagnostics.
func PluginSettingsPath(path string) string { return path + ".plugin-settings.json" }

func LoadAllPluginSettings(path string) (map[string]map[string]any, map[string]map[string]map[string]any, error) {
	data, err := os.ReadFile(PluginSettingsPath(path))
	if os.IsNotExist(err) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("read plugin settings: %w", err)
	}
	var settings struct {
		Plugins       map[string]map[string]any            `json:"plugins"`
		HostOverrides map[string]map[string]map[string]any `json:"hostOverrides"`
	}
	if err := json.Unmarshal(data, &settings); err != nil {
		return nil, nil, fmt.Errorf("invalid plugin settings file")
	}
	return settings.Plugins, settings.HostOverrides, nil
}

func LoadPluginSettings(path string) (map[string]map[string]any, error) {
	plugins, _, err := LoadAllPluginSettings(path)
	return plugins, err
}

func SavePluginSettings(path string, values map[string]map[string]any) error {
	return saveSettingsMode(PluginSettingsPath(path), map[string]any{"plugins": values}, true)
}

func SaveAllPluginSettings(path string, values map[string]map[string]any, hostOverrides map[string]map[string]map[string]any) error {
	cleaned := make(map[string]map[string]map[string]any)
	for host, byPlugin := range hostOverrides {
		if strings.TrimSpace(host) == "" || len(byPlugin) == 0 {
			continue
		}
		plugMap := make(map[string]map[string]any)
		for pluginID, fields := range byPlugin {
			if strings.TrimSpace(pluginID) == "" || len(fields) == 0 {
				continue
			}
			copied := make(map[string]any, len(fields))
			for k, v := range fields {
				copied[k] = v
			}
			plugMap[pluginID] = copied
		}
		if len(plugMap) > 0 {
			cleaned[host] = plugMap
		}
	}
	return saveSettingsMode(PluginSettingsPath(path), map[string]any{
		"plugins":       values,
		"hostOverrides": cleaned,
	}, true)
}
