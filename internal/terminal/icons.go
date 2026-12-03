package terminal

import (
	"os"
	"runtime"
	"strings"
)

// IconCapabilities describes what icon glyphs the host terminal is expected to
// render reliably without missing-glyph tofu boxes.
type IconCapabilities struct {
	Terminal         string
	Reason           string
	NerdFont         bool
	Emoji            bool
	Unicode          bool
	ExplicitOverride bool   // True when SUNBOOK_ICONS explicitly requests a session override.
	FileIcons        string // Resolved auto/override mode: "nerd", "expressive", or "classic"
	ActivityIcons    string // Resolved auto/override mode: "nerd", "unicode", or "ascii"
}

// DetectCurrentIconCapabilities inspects the active process environment.
func DetectCurrentIconCapabilities() IconCapabilities {
	return DetectIconCapabilities(os.Getenv, runtime.GOOS)
}

// DetectIconCapabilities computes conservative, zero-I/O terminal icon defaults
// so SunBook avoids tofu boxes out of the box while enabling Nerd Font on
// terminals that bundle Nerd Font symbols natively or when explicitly opted in.
func DetectIconCapabilities(getenv func(string) string, goos string) IconCapabilities {
	get := func(key string) string {
		if getenv == nil {
			return ""
		}
		return strings.TrimSpace(getenv(key))
	}

	term := strings.ToLower(get("TERM"))
	name := detectTerminalName(get, term)

	// Explicit user environment override takes highest precedence over both auto
	// detection and saved config values (reverting automatically once unset).
	switch strings.ToLower(get("SUNBOOK_ICONS")) {
	case "nerd":
		return IconCapabilities{
			Terminal: name, Reason: "SUNBOOK_ICONS=nerd",
			NerdFont: true, Emoji: true, Unicode: true,
			ExplicitOverride: true,
			FileIcons:        "nerd", ActivityIcons: "nerd",
		}
	case "expressive":
		return IconCapabilities{
			Terminal: name, Reason: "SUNBOOK_ICONS=expressive",
			Emoji: true, Unicode: true,
			ExplicitOverride: true,
			FileIcons:        "expressive", ActivityIcons: "unicode",
		}
	case "unicode":
		return IconCapabilities{
			Terminal: name, Reason: "SUNBOOK_ICONS=unicode",
			Unicode:          true,
			ExplicitOverride: true,
			FileIcons:        "classic", ActivityIcons: "unicode",
		}
	case "classic":
		return IconCapabilities{
			Terminal: name, Reason: "SUNBOOK_ICONS=classic",
			Unicode:          true,
			ExplicitOverride: true,
			FileIcons:        "classic", ActivityIcons: "unicode",
		}
	case "ascii":
		return IconCapabilities{
			Terminal: name, Reason: "SUNBOOK_ICONS=ascii",
			ExplicitOverride: true,
			FileIcons:        "classic", ActivityIcons: "ascii",
		}
	}

	nerdDisabled := false
	switch strings.ToLower(get("NERD_FONT")) {
	case "1", "true", "yes", "on":
		return IconCapabilities{
			Terminal: name, Reason: "NERD_FONT override",
			NerdFont: true, Emoji: true, Unicode: true,
			FileIcons: "nerd", ActivityIcons: "nerd",
		}
	case "0", "false", "no", "off":
		nerdDisabled = true
	}

	// Minimal consoles and non-UTF-8 locales stay on 7-bit ASCII action glyphs.
	if isMinimalTerm(term) {
		return IconCapabilities{
			Terminal: name, Reason: "minimal console (" + term + ")",
			FileIcons: "classic", ActivityIcons: "ascii",
		}
	}
	if !hasUTF8Locale(get) {
		return IconCapabilities{
			Terminal: name, Reason: "non-UTF-8 locale",
			FileIcons: "classic", ActivityIcons: "ascii",
		}
	}

	// Terminals that bundle Nerd Font symbols internally render PUA icons cleanly
	// even when the user's primary font is unpatched.
	if !nerdDisabled {
		if bundled, ok := detectBundledNerdTerminal(get); ok {
			return IconCapabilities{
				Terminal: bundled, Reason: bundled + " built-in Nerd Font symbols",
				NerdFont: true, Emoji: true, Unicode: true,
				FileIcons: "nerd", ActivityIcons: "nerd",
			}
		}
	}

	// Remote SSH sessions rarely expose the local terminal font reliably.
	if get("SSH_TTY") != "" || get("SSH_CONNECTION") != "" {
		return IconCapabilities{
			Terminal: name, Reason: "SSH session (font-safe fallback)",
			Unicode:   true,
			FileIcons: "classic", ActivityIcons: "unicode",
		}
	}

	// macOS and Windows ship reliable OS color emoji fonts; standard BMP Unicode
	// keeps action buttons crisp without requiring a patched Nerd Font.
	if goos == "darwin" || goos == "windows" || get("WT_SESSION") != "" {
		reason := name + " (standard font · switch to Nerd Font if patched)"
		if nerdDisabled {
			reason = name + " (NERD_FONT=0 fallback)"
		}
		return IconCapabilities{
			Terminal: name, Reason: reason,
			Emoji: true, Unicode: true,
			FileIcons: "expressive", ActivityIcons: "unicode",
		}
	}

	reason := name + " (font-safe fallback)"
	if nerdDisabled {
		reason = name + " (NERD_FONT=0 fallback)"
	}
	return IconCapabilities{
		Terminal: name, Reason: reason,
		Unicode:   true,
		FileIcons: "classic", ActivityIcons: "unicode",
	}
}

func detectBundledNerdTerminal(get func(string) string) (string, bool) {
	tp := strings.ToLower(get("TERM_PROGRAM"))
	switch {
	case tp == "ghostty" || get("GHOSTTY_RESOURCES_DIR") != "":
		return "Ghostty", true
	case tp == "wezterm" || get("WEZTERM_EXECUTABLE") != "":
		return "WezTerm", true
	case tp == "warpterminal":
		return "Warp", true
	case tp == "rio" || get("RIO_VERSION") != "":
		return "Rio", true
	default:
		return "", false
	}
}

func detectTerminalName(get func(string) string, term string) string {
	if bundled, ok := detectBundledNerdTerminal(get); ok {
		return bundled
	}
	tp := get("TERM_PROGRAM")
	switch strings.ToLower(tp) {
	case "apple_terminal":
		return "Apple Terminal"
	case "iterm.app":
		return "iTerm2"
	case "vscode":
		return "VS Code"
	case "alacritty":
		return "Alacritty"
	case "kitty":
		return "Kitty"
	case "tmux":
		return "tmux"
	}
	if tp != "" {
		return tp
	}
	if get("KITTY_WINDOW_ID") != "" || term == "xterm-kitty" {
		return "Kitty"
	}
	if get("WT_SESSION") != "" {
		return "Windows Terminal"
	}
	if get("SSH_TTY") != "" || get("SSH_CONNECTION") != "" {
		return "SSH"
	}
	if get("TMUX") != "" {
		return "tmux"
	}
	if term != "" {
		return term
	}
	return "Terminal"
}

func isMinimalTerm(term string) bool {
	switch term {
	case "dumb", "linux", "vt100", "vt220", "cons25", "ansi":
		return true
	}
	return strings.HasPrefix(term, "vt")
}

func hasUTF8Locale(get func(string) string) bool {
	for _, key := range []string{"LC_ALL", "LC_CTYPE", "LANG"} {
		val := get(key)
		if val == "" {
			continue
		}
		lower := strings.ToLower(val)
		if lower == "c" || lower == "posix" {
			return false
		}
		return strings.Contains(lower, "utf-8") || strings.Contains(lower, "utf8")
	}
	return true
}
