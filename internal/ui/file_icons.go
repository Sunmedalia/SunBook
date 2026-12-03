package ui

import (
	"path/filepath"
	"strings"

	"sunbook/internal/config"
	"sunbook/internal/text"

	"github.com/gdamore/tcell/v3"
)

const fileIconWidth = 4 // Maximum: three display cells for the mark and one gap.

type folderKind int

const (
	folderDefault folderKind = iota
	folderGit
	folderSrc
	folderDocs
	folderTests
	folderConfig
	folderScripts
	folderAssets
	folderDeps
	folderBuild
	folderPlugins
	folderHidden
)

type fileIconSpec struct {
	mark  string
	nerd  string
	color tcell.Color
}

// Extensions for the same language share a mark; different languages keep
// distinct marks and colors. Nerd Font glyphs stay strictly within the BMP
// core (Devicons, Classic Seti/Custom, FontAwesome 4, Font Logos, Octicons)
// so both Nerd Font v2.2+ and v3.x terminals render them reliably.
var fileLanguageIcons = func() map[string]fileIconSpec {
	icons := map[string]fileIconSpec{}
	for _, r := range []struct {
		extensions, mark, nerd string
		color                  int32
	}{
		{".go", "Go", "\ue627", 0x79d5e2},
		{".py .pyi .pyw", "Py", "\ue73c", 0xe6c678},
		{".js .mjs .cjs", "JS", "\ue74e", 0xe3cd71},
		{".jsx", "JSX", "\ue7ba", 0x86cfe3},
		{".ts .mts .cts", "TS", "\ue628", 0x89b4ed},
		{".tsx", "TSX", "\ue628", 0x8dbeee},
		{".rs", "Rs", "\ue7a8", 0xd9ac90},
		{".c .h", "C", "\ue61e", 0x9caed6},
		{".cpp .cc .cxx .hpp .hh .hxx .h++ .c++", "C++", "\ue61d", 0x88b5e1},
		{".cs .csx", "C#", "\ue7b2", 0xb8a0de},
		{".java", "Jav", "\ue738", 0xe8ad82},
		{".kt .kts", "Kt", "\ue634", 0xc0a0e0},
		{".swift", "Sw", "\ue755", 0xe8a18a},
		{".rb .rake .gemspec", "Rb", "\ue739", 0xe297a0},
		{".php .phtml", "PHP", "\ue73d", 0xb5ace1},
		{".lua", "Lua", "\ue620", 0xa0b0e3},
		{".dart", "Da", "\ue798", 0x86cbd7},
		{".scala .sc", "Sc", "\ue737", 0xdb9da5},
		{".r .rmd", "R", "\uf080", 0x99b6de},
		{".jl", "Jl", "\ue624", 0xb3be95},
		{".ex .exs", "Ex", "\ue62d", 0xbfa4d9},
		{".erl .hrl", "Er", "\ue7b1", 0xdca1b8},
		{".hs .lhs", "Hs", "\ue777", 0xb9a6dd},
		{".fs .fsi .fsx", "F#", "\ue7a7", 0x8fbbdb},
		{".clj .cljs .cljc .edn", "Clj", "\ue768", 0xa1c49b},
		{".ml .mli", "ML", "\uf121", 0xdcb27f},
		{".pl .pm", "Pl", "\ue769", 0x9fbde2},
		{".zig", "Zig", "\uf0e7", 0xe1bd85},
		{".sol", "Sol", "\uf219", 0xb3b7d8},
		{".html .htm", "HTM", "\ue736", 0xe5a38e},
		{".xml .xsd .xsl", "XML", "\uf121", 0xdab586},
		{".vue", "Vue", "\uf1b2", 0x92c6a4},
		{".svelte", "Sve", "\uf06d", 0xe5a18d},
		{".astro", "Ast", "\uf135", 0xc1a4df},
		{".css", "CSS", "\ue749", 0x98b7e8},
		{".scss .sass", "Sas", "\ue603", 0xdca6c5},
		{".less", "Les", "\ue758", 0x9aafdb},
		{".json .jsonc .jsonl", "{}", "\ue60b", 0xe1c17e},
		{".yaml .yml", "Yml", "\uf03a", 0xd8a2b2},
		{".toml", "Tom", "\ue615", 0xd4ae9a},
		{".ini .conf .config .properties", "INI", "\ue615", 0xb7becb},
		{".md .markdown", "Md", "\ue73e", 0x9fbcd8},
		{".mdx", "MDX", "\ue73e", 0xd5c18a},
		{".rst", "Rst", "\uf0f6", 0xb3bed0},
		{".txt .text", "Txt", "\uf0f6", 0xb7becb},
		{".sh .bash", "Sh", "\uf120", 0xa4c899},
		{".zsh", "Zsh", "\uf120", 0xa7c5aa},
		{".fish", "Fsh", "\uf120", 0x99c5bd},
		{".ps1 .psm1 .psd1", "PS", "\uf120", 0x95b6e5},
		{".bat .cmd", "Bat", "\uf120", 0xb4c495},
		{".sql", "SQL", "\uf1c0", 0xe0c182},
		{".graphql .gql", "GQL", "\uf1e0", 0xdba8ca},
		{".proto", "PB", "\uf0e8", 0xb2c8a1},
		{".tf .tfvars .hcl", "Tf", "\uf0c2", 0xb7a4df},
		{".nix", "Nix", "\uf313", 0x9dbbe2},
		{".prisma", "Prm", "\uf1c0", 0x89b4ed},
		{".wasm", "Wsm", "\uf1b3", 0xb8a0de},
		{".tex .typ .org", "Doc", "\uf0f6", 0x9fbcd8},
	} {
		icon := fileIconSpec{r.mark, r.nerd, tcell.NewHexColor(r.color)}
		for _, ext := range strings.Fields(r.extensions) {
			icons[ext] = icon
		}
	}
	return icons
}()

func (a *App) effectiveFileIcons() string {
	return config.ResolveFileIcons(a.cfg.FileIcons, a.iconCaps)
}

// resolveFileIconMode resolves an explicit preview/render mode directly while
// routing ""/"auto" through terminal detection (ignoring ExplicitOverride only
// when previewing a concrete theme so Settings can preview every option).
func (a *App) resolveFileIconMode(mode string) string {
	switch mode {
	case "nerd", "expressive", "classic":
		return mode
	}
	return config.ResolveFileIcons("auto", a.iconCaps)
}

func classifyFolder(path string) folderKind {
	name := strings.ToLower(filepath.Base(path))
	switch name {
	case ".git", ".github", ".gitlab", ".gitea":
		return folderGit
	case "src", "cmd", "internal", "pkg", "lib", "app", "core", "api", "server", "client", "web", "ui", "components", "modules":
		return folderSrc
	case "docs", "doc", "documentation", "notes", "wiki", "guides":
		return folderDocs
	case "test", "tests", "__tests__", "spec", "specs", "e2e", "testdata", "fixtures":
		return folderTests
	case "config", "configs", ".config", "settings", ".vscode", ".idea", ".claude", ".cursor", ".gemini":
		return folderConfig
	case "scripts", "script", "tools", "bin", "hack", "ci":
		return folderScripts
	case "assets", "images", "img", "icons", "media", "static", "public", "fonts":
		return folderAssets
	case "node_modules", "vendor":
		return folderDeps
	case "dist", "build", "out", "target", ".worktrees", "tmp", ".cache":
		return folderBuild
	case "plugins", "plugin", "extensions", "marketplace", "sdk", "examples":
		return folderPlugins
	}
	if strings.HasPrefix(name, ".") && name != "." && name != ".." {
		return folderHidden
	}
	return folderDefault
}

func isQuietExplorerEntry(name string, dir bool) bool {
	lower := strings.ToLower(name)
	if strings.HasPrefix(lower, ".") && lower != "." && lower != ".." {
		return true
	}
	if dir {
		switch classifyFolder(name) {
		case folderDeps, folderBuild, folderHidden:
			return true
		}
	}
	return false
}

func (a *App) folderColor(kind folderKind) tcell.Color {
	switch kind {
	case folderGit:
		return a.colors.danger
	case folderSrc:
		return a.colors.info
	case folderDocs:
		return a.colors.folder
	case folderTests, folderScripts:
		return a.colors.success
	case folderConfig, folderAssets:
		return a.colors.warning
	case folderPlugins:
		return a.accent.GetForeground()
	case folderDeps, folderBuild, folderHidden:
		return a.colors.muted
	default:
		return a.colors.folder
	}
}

func isLockFileName(name string) bool {
	return name == "package-lock.json" || name == "pnpm-lock.yaml" ||
		name == "npm-shrinkwrap.json" || name == "bun.lockb" ||
		strings.HasSuffix(name, ".lock")
}

func isDockerFileName(name string) bool {
	return name == "dockerfile" || name == "containerfile" ||
		strings.HasPrefix(name, "dockerfile.") ||
		name == "docker-compose.yml" || name == "docker-compose.yaml" ||
		name == "compose.yml" || name == "compose.yaml" ||
		name == ".dockerignore"
}

func isBuildFileName(name string) bool {
	switch name {
	case "makefile", "gnumakefile", "cmakelists.txt", "justfile",
		"taskfile.yml", "taskfile.yaml", "meson.build", "build.gradle", "build.gradle.kts", "pom.xml":
		return true
	}
	return false
}

func isConfigDotfile(name string) bool {
	switch {
	case name == ".editorconfig" || name == ".npmrc" || name == ".nvmrc" ||
		name == ".node-version" || name == ".python-version" || name == ".tool-versions":
		return true
	case strings.HasPrefix(name, ".eslintrc") || strings.HasPrefix(name, "eslint.config.") ||
		strings.HasPrefix(name, ".prettierrc") || strings.HasPrefix(name, "prettier.config.") ||
		strings.HasPrefix(name, "vite.config.") || strings.HasPrefix(name, "next.config.") ||
		strings.HasPrefix(name, "tailwind.config."):
		return true
	}
	return false
}

func (a *App) classicFileIcon(path string, folder, expanded bool) (string, tcell.Color) {
	if folder {
		kind := classifyFolder(path)
		color := a.folderColor(kind)
		if kind == folderHidden || kind == folderDeps || kind == folderBuild {
			if expanded {
				return "▫", color
			}
			return "▪", color
		}
		if expanded {
			return "□", color
		}
		return "■", color
	}
	name := strings.ToLower(filepath.Base(path))
	switch {
	case isDockerFileName(name):
		return "Dkr", a.colors.info
	case name == "makefile" || name == "gnumakefile":
		return "Mk", a.accent.GetForeground()
	case name == "justfile":
		return "Jst", a.accent.GetForeground()
	case name == "taskfile.yml" || name == "taskfile.yaml":
		return "Tsk", a.accent.GetForeground()
	case isBuildFileName(name):
		return "Bld", a.accent.GetForeground()
	case name == "go.mod" || name == "go.sum" || name == "go.work" || name == "go.work.sum":
		return "Go", fileLanguageIcons[".go"].color
	case name == ".gitignore" || name == ".gitattributes" || name == ".gitmodules" || name == ".gitkeep" || name == ".gitmessage":
		return "◇", a.colors.danger
	case name == "license" || name == "licence" || name == "copying" || strings.HasPrefix(name, "license."):
		return "§", a.colors.muted
	case name == ".env" || strings.HasPrefix(name, ".env."):
		return "Env", a.colors.success
	case strings.HasSuffix(name, ".d.ts") || strings.HasSuffix(name, ".d.mts") || strings.HasSuffix(name, ".d.cts"):
		return "dTS", fileLanguageIcons[".ts"].color
	}
	if icon, ok := fileLanguageIcons[filepath.Ext(name)]; ok {
		return icon.mark, icon.color
	}
	switch filepath.Ext(name) {
	case ".ipynb":
		return "Nb", fileLanguageIcons[".py"].color
	case ".svg":
		return "SVG", a.colors.success
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".ico", ".bmp", ".avif":
		return "▧", a.colors.success
	case ".mp3", ".wav", ".flac", ".ogg", ".m4a", ".aac":
		return "♫", a.colors.folder
	case ".mp4", ".mov", ".mkv", ".webm", ".avi":
		return "▷", a.colors.folder
	case ".zip", ".tar", ".gz", ".xz", ".bz2", ".7z", ".rar":
		return "▣", a.colors.danger
	case ".db", ".sqlite", ".sqlite3":
		return "DB", a.accent.GetForeground()
	case ".pdf":
		return "PDF", a.colors.danger
	case ".csv", ".tsv", ".xlsx", ".xls", ".ods":
		return "CSV", a.colors.success
	case ".doc", ".docx", ".odt", ".rtf":
		return "Doc", a.colors.folder
	case ".log":
		return "Log", a.colors.muted
	case ".ttf", ".otf", ".woff", ".woff2":
		return "Aa", a.colors.muted
	case ".diff", ".patch":
		return "±", a.accent.GetForeground()
	case ".pem", ".key", ".crt":
		return "Key", a.colors.warning
	case ".lock":
		return "Lck", a.accent.GetForeground()
	}
	return "▤", a.colors.muted
}

func (a *App) nerdFileIcon(path string, folder, expanded bool) (string, tcell.Color) {
	if folder {
		kind := classifyFolder(path)
		color := a.folderColor(kind)
		switch kind {
		case folderGit:
			if expanded {
				return "\uf07c", color
			}
			return "\ue5fb", color
		case folderConfig:
			if expanded {
				return "\uf07c", color
			}
			return "\ue5fc", color
		case folderDeps:
			if expanded {
				return "\uf07c", color
			}
			return "\ue5fa", color
		case folderBuild, folderHidden:
			if expanded {
				return "\uf115", color
			}
			return "\uf114", color
		default:
			if expanded {
				return "\uf07c", color
			}
			return "\uf07b", color
		}
	}
	name := strings.ToLower(filepath.Base(path))
	switch {
	case isDockerFileName(name):
		return "\uf308", a.colors.info
	case isBuildFileName(name):
		return "\uf085", a.accent.GetForeground()
	case name == "go.mod" || name == "go.work":
		return "\ue627", fileLanguageIcons[".go"].color
	case name == "go.sum" || name == "go.work.sum":
		return "\uf023", fileLanguageIcons[".go"].color
	case name == "cargo.toml":
		return "\ue7a8", fileLanguageIcons[".rs"].color
	case name == "cargo.lock":
		return "\uf023", fileLanguageIcons[".rs"].color
	case name == "pyproject.toml" || name == "pipfile" || name == "setup.py" || name == "setup.cfg" ||
		(strings.HasPrefix(name, "requirements") && strings.HasSuffix(name, ".txt")):
		return "\ue73c", fileLanguageIcons[".py"].color
	case name == "gemfile":
		return "\ue739", fileLanguageIcons[".rb"].color
	case name == "flake.nix":
		return "\uf313", fileLanguageIcons[".nix"].color
	case name == "tsconfig.json" || strings.HasPrefix(name, "tsconfig."):
		return "\ue628", fileLanguageIcons[".ts"].color
	case name == "jsconfig.json":
		return "\ue74e", fileLanguageIcons[".js"].color
	case isLockFileName(name):
		return "\uf023", a.accent.GetForeground()
	case name == "package.json":
		return "\ue71e", a.colors.success
	case strings.HasPrefix(name, "readme") || name == "agents.md" || name == "claude.md" ||
		strings.HasPrefix(name, "contributing") || strings.HasPrefix(name, "security"):
		return "\uf02d", a.colors.folder
	case strings.HasPrefix(name, "changelog"):
		return "\uf022", a.colors.folder
	case name == "license" || name == "licence" || name == "copying" || strings.HasPrefix(name, "license."):
		return "\uf24e", a.colors.muted
	case name == ".gitignore" || name == ".gitattributes" || name == ".gitmodules" || name == ".gitkeep" || name == ".gitmessage":
		return "\ue702", a.colors.danger
	case name == ".env" || strings.HasPrefix(name, ".env."):
		return "\uf084", a.colors.success
	case isConfigDotfile(name):
		return "\ue615", a.colors.warning
	case strings.HasSuffix(name, ".d.ts") || strings.HasSuffix(name, ".d.mts") || strings.HasSuffix(name, ".d.cts"):
		return "\ue628", fileLanguageIcons[".ts"].color
	}
	if icon, ok := fileLanguageIcons[filepath.Ext(name)]; ok {
		return icon.nerd, icon.color
	}
	switch filepath.Ext(name) {
	case ".ipynb":
		return "\uf02d", fileLanguageIcons[".py"].color
	case ".svg", ".png", ".jpg", ".jpeg", ".gif", ".webp", ".ico", ".bmp", ".avif":
		return "\uf1c5", a.colors.success
	case ".mp3", ".wav", ".flac", ".ogg", ".m4a", ".aac":
		return "\uf1c7", a.colors.folder
	case ".mp4", ".mov", ".mkv", ".webm", ".avi":
		return "\uf1c8", a.colors.folder
	case ".zip", ".tar", ".gz", ".xz", ".bz2", ".7z", ".rar":
		return "\uf1c6", a.colors.danger
	case ".db", ".sqlite", ".sqlite3":
		return "\uf1c0", a.accent.GetForeground()
	case ".pdf":
		return "\uf1c1", a.colors.danger
	case ".csv", ".tsv", ".xlsx", ".xls", ".ods":
		return "\uf1c3", a.colors.success
	case ".doc", ".docx", ".odt", ".rtf":
		return "\uf1c2", a.colors.folder
	case ".log":
		return "\uf15c", a.colors.muted
	case ".ttf", ".otf", ".woff", ".woff2":
		return "\uf031", a.colors.muted
	case ".diff", ".patch":
		return "\uf440", a.accent.GetForeground()
	case ".pem", ".key", ".crt":
		return "\uf084", a.colors.warning
	}
	return "\uf15b", a.colors.muted
}

func (a *App) fileIconSlotWidthForMode(mode string) int {
	switch a.resolveFileIconMode(mode) {
	case "nerd":
		return 3 // 1 PUA cell + 2 cells breathing room for proportional Nerd Fonts.
	case "expressive":
		return 3 // Strictly width-2 native emoji + 1 gap cell.
	default:
		return fileIconWidth // Classic 3-cell aligned mark slot + 1 gap cell.
	}
}

func (a *App) fileIconSlotWidth() int {
	return a.fileIconSlotWidthForMode(a.effectiveFileIcons())
}

func (a *App) fileIconSpanForMode(mode, path string, folder, expanded bool) int {
	resolved := a.resolveFileIconMode(mode)
	if resolved == "nerd" || resolved == "expressive" {
		return 3
	}
	glyph, _ := a.fileIconForMode(resolved, path, folder, expanded)
	return min(fileIconWidth, text.Width(glyph, 4)+1)
}

func (a *App) fileIconSpan(path string, folder, expanded bool) int {
	return a.fileIconSpanForMode(a.effectiveFileIcons(), path, folder, expanded)
}

func (a *App) tintFileIconColor(color tcell.Color) tcell.Color {
	if lightBackground(a.base.GetBackground()) && !a.usesTerminalPalette() {
		return mix(color, a.base.GetForeground(), 45)
	}
	return color
}

// drawFileIcon renders a file or folder icon inside a fixed-width column so
// filenames stay vertically aligned in Explorer, Open, Git, and Search lists.
func (a *App) drawFileIcon(x, y, width int, path string, folder, expanded bool, style tcell.Style) int {
	return a.drawFileIconForMode(a.effectiveFileIcons(), x, y, width, path, folder, expanded, style)
}

func (a *App) drawFileIconForMode(mode string, x, y, width int, path string, folder, expanded bool, style tcell.Style) int {
	if width <= 0 {
		return 0
	}
	resolved := a.resolveFileIconMode(mode)
	glyph, color := a.fileIconForMode(resolved, path, folder, expanded)
	slotW := a.fileIconSlotWidthForMode(resolved)
	maxGlyphW := max(1, slotW-1)
	a.put(x, y, min(maxGlyphW, width), glyph, style.Foreground(a.tintFileIconColor(color)))
	return min(slotW, width)
}

// drawTabFileIcon renders a compact icon slot for editor tabs.
func (a *App) drawTabFileIcon(x, y, width int, path string, folder, expanded bool, style tcell.Style) int {
	return a.drawTabFileIconForMode(a.effectiveFileIcons(), x, y, width, path, folder, expanded, style)
}

func (a *App) drawTabFileIconForMode(mode string, x, y, width int, path string, folder, expanded bool, style tcell.Style) int {
	if width <= 0 {
		return 0
	}
	resolved := a.resolveFileIconMode(mode)
	glyph, color := a.fileIconForMode(resolved, path, folder, expanded)
	span := a.fileIconSpanForMode(resolved, path, folder, expanded)
	a.put(x, y, min(fileIconWidth-1, width), glyph, style.Foreground(a.tintFileIconColor(color)))
	return min(span, width)
}
