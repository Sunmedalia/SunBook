package config

import (
	"fmt"
	"slices"
	"strings"
)

type ThemePreset struct {
	Label, Description string
	Theme              Theme
}

// Tone returns "dark", "light", or "terminal" for a built-in theme preset.
func (p ThemePreset) Tone() string {
	switch p.Theme.Name {
	case "auto", "terminal-default":
		return "terminal"
	}
	if strings.HasPrefix(p.Description, "Light") {
		return "light"
	}
	return "dark"
}

var builtinThemePresets = []ThemePreset{
	// Dark themes
	{"SunBook", "Dark · slate & gold", Theme{Name: "sunbook", Background: "#161e2b", Foreground: "#d4deea", Accent: "#e2b66f", Syntax: "github-dark"}},
	{"Tokyo Night", "Dark · blue & violet", Theme{Name: "tokyo-night", Background: "#1a1b26", Foreground: "#c0caf5", Accent: "#7aa2f7", Syntax: "tokyonight-night"}},
	{"Dracula", "Dark · purple & pink", Theme{Name: "dracula", Background: "#282a36", Foreground: "#f8f8f2", Accent: "#bd93f9", Syntax: "dracula"}},
	{"Nord", "Dark · arctic blue", Theme{Name: "nord", Background: "#2e3440", Foreground: "#eceff4", Accent: "#88c0d0", Syntax: "nord"}},
	{"Gruvbox Dark", "Dark · warm earth", Theme{Name: "gruvbox-dark", Background: "#282828", Foreground: "#ebdbb2", Accent: "#fabd2f", Syntax: "gruvbox"}},
	{"Catppuccin Mocha", "Dark · soothing pastel", Theme{Name: "catppuccin-mocha", Background: "#1e1e2e", Foreground: "#cdd6f4", Accent: "#cba6f7", Syntax: "catppuccin-mocha"}},
	{"One Dark", "Dark · charcoal & sky", Theme{Name: "one-dark", Background: "#282c34", Foreground: "#abb2bf", Accent: "#61afef", Syntax: "onedark"}},
	{"Monokai", "Dark · vivid lime & pink", Theme{Name: "monokai", Background: "#272822", Foreground: "#f8f8f2", Accent: "#a6e22e", Syntax: "monokai"}},
	{"Rosé Pine", "Dark · muted pine & rose", Theme{Name: "rose-pine", Background: "#191724", Foreground: "#e0def4", Accent: "#ebbcba", Syntax: "rose-pine"}},
	{"Solarized Dark", "Dark · deep ocean teal", Theme{Name: "solarized-dark", Background: "#002b36", Foreground: "#93a1a1", Accent: "#38c2b7", Syntax: "solarized-dark"}},
	{"GitHub Dark", "Dark · ink & sky blue", Theme{Name: "github-dark", Background: "#0d1117", Foreground: "#e6edf3", Accent: "#58a6ff", Syntax: "github-dark"}},
	{"Evergarden", "Dark · forest moss & sage", Theme{Name: "evergarden", Background: "#252b2e", Foreground: "#d6cbb4", Accent: "#b2c98f", Syntax: "evergarden"}},
	// Light themes
	{"GitHub Light", "Light · white & blue", Theme{Name: "github-light", Background: "#ffffff", Foreground: "#24292e", Accent: "#0969da", Syntax: "github"}},
	{"Catppuccin Latte", "Light · soft pastel", Theme{Name: "catppuccin-latte", Background: "#eff1f5", Foreground: "#4c4f69", Accent: "#8839ef", Syntax: "catppuccin-latte"}},
	{"Tokyo Night Day", "Light · cool mist & cobalt", Theme{Name: "tokyo-night-day", Background: "#e1e2e7", Foreground: "#3760bf", Accent: "#1f5ec4", Syntax: "tokyonight-day"}},
	{"Gruvbox Light", "Light · warm parchment", Theme{Name: "gruvbox-light", Background: "#fbf1c7", Foreground: "#3c3836", Accent: "#af3a03", Syntax: "gruvbox-light"}},
	{"Rosé Pine Dawn", "Light · warm rose paper", Theme{Name: "rose-pine-dawn", Background: "#faf4ed", Foreground: "#575279", Accent: "#9e4c64", Syntax: "rose-pine-dawn"}},
	{"Solarized Light", "Light · sand & cyan", Theme{Name: "solarized-light", Background: "#fdf6e3", Foreground: "#586e75", Accent: "#1d72b8", Syntax: "solarized-light"}},
	// Adaptive terminal themes
	{"Auto", "Follow terminal colors · adapt light / dark", Theme{Name: "auto", Background: "#161e2b", Foreground: "#d4deea", Accent: "#7aa2f7", Syntax: "github-dark"}},
	{"Terminal Default", "No background · terminal foreground and ANSI palette", Theme{Name: "terminal-default", Background: "#161e2b", Foreground: "#d4deea", Accent: "#7aa2f7", Syntax: "github-dark"}},
}

func ThemePresets() []ThemePreset {
	return slices.Clone(builtinThemePresets)
}

func FindTheme(name string) (ThemePreset, bool) {
	for _, preset := range builtinThemePresets {
		if preset.Theme.Name == name {
			return preset, true
		}
	}
	return ThemePreset{}, false
}

// SaveTheme changes only the theme selection, retaining unrelated settings and
// unknown keys. Write atomically so an interrupted save cannot corrupt config.
func SaveTheme(path, name string) error {
	if _, ok := FindTheme(name); !ok {
		return fmt.Errorf("unknown theme %q", name)
	}
	return saveSettings(path, map[string]any{"theme": map[string]string{"name": name}})
}
