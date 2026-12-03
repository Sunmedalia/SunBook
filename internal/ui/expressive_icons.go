package ui

import (
	"path/filepath"
	"strings"

	"github.com/gdamore/tcell/v3"
)

// Every expressive mark is a single native width-2 Emoji_Presentation=Yes glyph
// with no U+FE0F variation selectors and no hybrid ASCII suffixes, avoiding
// cross-terminal width ambiguity and keeping file columns strictly aligned.
var expressiveLanguageMarks = map[string]string{
	"Go": "🐹", "Py": "🐍", "Rs": "🦀", "C": "🔵", "C++": "💠", "C#": "🟪",
	"Jav": "☕", "Kt": "🟣", "Sw": "🐦", "Rb": "💎", "PHP": "🐘", "Lua": "🌙",
	"Da": "🎯", "Sc": "🔴", "R": "📈", "Jl": "🟢", "Ex": "💧", "Er": "🔺",
	"Hs": "🔮", "F#": "🔹", "Clj": "🍀", "ML": "🐫", "Pl": "🐪", "Zig": "🔶",
	"Sol": "🪙", "JS": "⚡", "JSX": "🌀", "TS": "🔷", "TSX": "🌊", "dTS": "📐",
	"HTM": "🌐", "XML": "🔖", "Vue": "💚", "Sve": "🔥", "Ast": "🚀",
	"CSS": "🎨", "Sas": "🌸", "Les": "🌷", "{}": "🧩", "Yml": "📋", "Tom": "🔧",
	"INI": "🔩", "Md": "📝", "MDX": "📘", "Rst": "📄", "Txt": "📄", "Sh": "🐚",
	"Zsh": "🐚", "Fsh": "🐟", "PS": "💻", "Bat": "📟", "SQL": "💾", "GQL": "🧬",
	"PB": "📡", "Tf": "⛅", "Nix": "🧊", "Prm": "💾", "Wsm": "🧱", "Doc": "📄",
	"Env": "🔐", "Dkr": "🐳", "Mk": "🔨", "Jst": "🔨", "Tsk": "🔨", "Bld": "🔨",
}

func (a *App) fileIcon(path string, folder, expanded bool) (string, tcell.Color) {
	return a.fileIconForMode(a.effectiveFileIcons(), path, folder, expanded)
}

func (a *App) fileIconForMode(mode, path string, folder, expanded bool) (string, tcell.Color) {
	switch a.resolveFileIconMode(mode) {
	case "classic":
		return a.classicFileIcon(path, folder, expanded)
	case "nerd":
		return a.nerdFileIcon(path, folder, expanded)
	default:
		return a.expressiveFileIcon(path, folder, expanded)
	}
}

func (a *App) expressiveFileIcon(path string, folder, expanded bool) (string, tcell.Color) {
	if folder {
		kind := classifyFolder(path)
		color := a.folderColor(kind)
		switch kind {
		case folderGit:
			if expanded {
				return "📂", color
			}
			return "🌿", color
		case folderDocs:
			if expanded {
				return "📖", color
			}
			return "📚", color
		case folderTests:
			if expanded {
				return "📂", color
			}
			return "🧪", color
		case folderConfig:
			if expanded {
				return "📂", color
			}
			return "🔧", color
		case folderScripts:
			if expanded {
				return "📂", color
			}
			return "🧰", color
		case folderAssets:
			if expanded {
				return "📂", color
			}
			return "🎨", color
		case folderDeps, folderBuild:
			if expanded {
				return "📂", color
			}
			return "📦", color
		case folderPlugins:
			if expanded {
				return "📂", color
			}
			return "🧩", color
		default:
			if expanded {
				return "📂", color
			}
			return "📁", color
		}
	}
	mark, color := a.classicFileIcon(path, false, false)
	name := strings.ToLower(filepath.Base(path))
	switch {
	case name == "cargo.toml":
		return "🦀", fileLanguageIcons[".rs"].color
	case name == "pyproject.toml" || name == "pipfile" || name == "setup.py" || name == "setup.cfg" ||
		(strings.HasPrefix(name, "requirements") && strings.HasSuffix(name, ".txt")):
		return "🐍", fileLanguageIcons[".py"].color
	case name == "gemfile":
		return "💎", fileLanguageIcons[".rb"].color
	case name == "flake.nix":
		return "🧊", fileLanguageIcons[".nix"].color
	case name == "tsconfig.json" || strings.HasPrefix(name, "tsconfig."):
		return "🔷", fileLanguageIcons[".ts"].color
	case name == "jsconfig.json":
		return "⚡", fileLanguageIcons[".js"].color
	case isLockFileName(name):
		return "🔒", a.accent.GetForeground()
	case name == "package.json":
		return "📦", a.colors.success
	case isDockerFileName(name):
		return "🐳", a.colors.info
	case isBuildFileName(name):
		return "🔨", a.accent.GetForeground()
	case strings.HasPrefix(name, "readme") || name == "agents.md" || name == "claude.md" ||
		strings.HasPrefix(name, "contributing") || strings.HasPrefix(name, "security"):
		return "📖", a.colors.folder
	case strings.HasPrefix(name, "changelog"):
		return "📋", a.colors.folder
	case name == "license" || name == "licence" || name == "copying" || strings.HasPrefix(name, "license."):
		return "📜", a.colors.muted
	case name == ".gitignore" || name == ".gitattributes" || name == ".gitmodules" || name == ".gitkeep" || name == ".gitmessage":
		return "🌿", a.colors.danger
	case isConfigDotfile(name):
		return "🔧", a.colors.warning
	}
	if pictogram, ok := expressiveLanguageMarks[mark]; ok {
		return pictogram, color
	}
	switch filepath.Ext(name) {
	case ".ipynb":
		return "📓", fileLanguageIcons[".py"].color
	case ".svg":
		return "🎨", color
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".ico", ".bmp", ".avif":
		return "📷", a.colors.success
	case ".mp3", ".wav", ".flac", ".ogg", ".m4a", ".aac":
		return "🎵", a.colors.folder
	case ".mp4", ".mov", ".mkv", ".webm", ".avi":
		return "🎬", a.colors.folder
	case ".zip", ".tar", ".gz", ".xz", ".bz2", ".7z", ".rar":
		return "📦", a.colors.danger
	case ".db", ".sqlite", ".sqlite3":
		return "💾", a.accent.GetForeground()
	case ".pdf":
		return "📕", a.colors.danger
	case ".csv", ".tsv", ".xlsx", ".xls", ".ods":
		return "📊", a.colors.success
	case ".doc", ".docx", ".odt", ".rtf":
		return "📝", a.colors.folder
	case ".log":
		return "🧾", a.colors.muted
	case ".ttf", ".otf", ".woff", ".woff2":
		return "🔤", a.colors.muted
	case ".diff", ".patch":
		return "🔀", a.accent.GetForeground()
	case ".pem", ".key", ".crt":
		return "🔐", a.colors.warning
	case ".lock":
		return "🔒", a.accent.GetForeground()
	}
	return "📄", color
}
