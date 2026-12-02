package config

import "fmt"

// FontAttr controls whether a syntax typographic attribute follows the active
// color theme, is forced on, or is forced off.
type FontAttr int8

const (
	FontAttrTheme FontAttr = iota
	FontAttrOn
	FontAttrOff
)

// FontDisplayStyle configures terminal SGR typographic presentation across
// syntax highlighting, workbench chrome, gutters, inline annotations, and
// Markdown reading/hover surfaces.
type FontDisplayStyle struct {
	AllowItalic bool
	AllowBold   bool

	// Syntax token overrides.
	CommentItalic  FontAttr
	CommentDim     bool
	KeywordBold    FontAttr
	KeywordItalic  FontAttr
	FunctionBold   FontAttr
	TypeBold       FontAttr
	TypeItalic     FontAttr
	TypeUnderline  bool
	PunctuationDim bool
	OperatorItalic FontAttr

	// Editor & workbench chrome typography.
	ActiveTabBold      bool
	ActiveTabUnderline bool
	PreviewTabItalic   bool
	PreviewTabDim      bool
	PreviewTabDotted   bool
	LineNumberDim      bool
	CurrentLineNumBold bool
	BreadcrumbBold     bool
	BreadcrumbItalic   bool
	BreadcrumbUnderl   bool
	InlineMetaItalic   bool
	InlineMetaDim      bool
	InlineDiagBold     bool
	ChromeHeadingBold  bool

	// Markdown reading & hover typography.
	MarkdownHeadingBold        bool
	MarkdownHeadingUnderline   bool
	MarkdownHeadingDoubleUnder bool
	MarkdownEmphasisItalic     bool
	MarkdownEmphasisDotted     bool
	MarkdownEmphasisBold       bool
	MarkdownStrongBold         bool
	MarkdownMutedItalic        bool
	MarkdownMutedDim           bool
	MarkdownLinkBold           bool
	MarkdownLinkItalic         bool
}

type FontDisplayPreset struct {
	Name        string
	Label       string
	Badge       string
	Description string
	Tagline     string
	Summary     string
	Specimen    string
	Style       FontDisplayStyle
}

func FontDisplayPresets() []FontDisplayPreset {
	return []FontDisplayPreset{
		{
			Name:        "default",
			Label:       "Standard",
			Badge:       "Balanced",
			Description: "Balanced · theme syntax weights & italic previews",
			Tagline:     "Balanced terminal defaults",
			Summary:     "Theme weights · Bold active chrome · Italic previews",
			Specimen:    "Aa",
			Style: FontDisplayStyle{
				AllowItalic:            true,
				AllowBold:              true,
				ActiveTabBold:          true,
				PreviewTabItalic:       true,
				BreadcrumbBold:         true,
				InlineMetaItalic:       true,
				ChromeHeadingBold:      true,
				MarkdownHeadingBold:    true,
				MarkdownEmphasisItalic: true,
				MarkdownStrongBold:     true,
			},
		},
		{
			Name:        "editorial",
			Label:       "Editorial Italic",
			Badge:       "Italic",
			Description: "Cursive comments, keywords & types · expressive rhythm",
			Tagline:     "Cursive prose & expressive accents",
			Summary:     "Italic comments/keywords · Bold funcs · Italic+Bold types",
			Specimen:    "Aa",
			Style: FontDisplayStyle{
				AllowItalic:              true,
				AllowBold:                true,
				CommentItalic:            FontAttrOn,
				CommentDim:               true,
				KeywordBold:              FontAttrOff,
				KeywordItalic:            FontAttrOn,
				FunctionBold:             FontAttrOn,
				TypeBold:                 FontAttrOn,
				TypeItalic:               FontAttrOn,
				OperatorItalic:           FontAttrOn,
				ActiveTabBold:            true,
				PreviewTabItalic:         true,
				LineNumberDim:            true,
				CurrentLineNumBold:       true,
				BreadcrumbBold:           true,
				BreadcrumbItalic:         true,
				InlineMetaItalic:         true,
				InlineMetaDim:            true,
				ChromeHeadingBold:        true,
				MarkdownHeadingBold:      true,
				MarkdownHeadingUnderline: true,
				MarkdownEmphasisItalic:   true,
				MarkdownStrongBold:       true,
				MarkdownMutedItalic:      true,
				MarkdownLinkItalic:       true,
			},
		},
		{
			Name:        "crisp",
			Label:       "Crisp Upright",
			Badge:       "Upright",
			Description: "Pure upright glyphs · zero italics for sharp monospace clarity",
			Tagline:     "Sharp upright monospace",
			Summary:     "Zero italics · Bold keywords/types · Dotted previews",
			Specimen:    "Aa",
			Style: FontDisplayStyle{
				AllowItalic:            false,
				AllowBold:              true,
				CommentItalic:          FontAttrOff,
				CommentDim:             true,
				KeywordBold:            FontAttrOn,
				KeywordItalic:          FontAttrOff,
				TypeBold:               FontAttrOn,
				TypeItalic:             FontAttrOff,
				ActiveTabBold:          true,
				PreviewTabDotted:       true,
				CurrentLineNumBold:     true,
				BreadcrumbBold:         true,
				ChromeHeadingBold:      true,
				MarkdownHeadingBold:    true,
				MarkdownEmphasisDotted: true,
				MarkdownStrongBold:     true,
			},
		},
		{
			Name:        "minimal",
			Label:       "Quiet Minimal",
			Badge:       "Weightless",
			Description: "Calm weightless code · no bold or italic noise, muted chrome",
			Tagline:     "Weightless, low-noise surfaces",
			Summary:     "No bold or italic · Dim comments & line numbers · Calm UI",
			Specimen:    "Aa",
			Style: FontDisplayStyle{
				AllowItalic:            false,
				AllowBold:              false,
				CommentItalic:          FontAttrOff,
				CommentDim:             true,
				KeywordBold:            FontAttrOff,
				KeywordItalic:          FontAttrOff,
				FunctionBold:           FontAttrOff,
				TypeBold:               FontAttrOff,
				TypeItalic:             FontAttrOff,
				PreviewTabDim:          true,
				LineNumberDim:          true,
				InlineMetaDim:          true,
				MarkdownEmphasisDotted: true,
				MarkdownMutedDim:       true,
			},
		},
		{
			Name:        "contrast",
			Label:       "High Contrast",
			Badge:       "Bold+Under",
			Description: "Strong bold structure · underlined types, headings & active cues",
			Tagline:     "High-emphasis structural cues",
			Summary:     "Bold keywords/funcs · Dotted types · Underlined active tab",
			Specimen:    "Aa",
			Style: FontDisplayStyle{
				AllowItalic:                true,
				AllowBold:                  true,
				CommentItalic:              FontAttrOn,
				KeywordBold:                FontAttrOn,
				FunctionBold:               FontAttrOn,
				TypeBold:                   FontAttrOn,
				TypeUnderline:              true,
				ActiveTabBold:              true,
				ActiveTabUnderline:         true,
				PreviewTabItalic:           true,
				CurrentLineNumBold:         true,
				BreadcrumbBold:             true,
				BreadcrumbUnderl:           true,
				InlineMetaItalic:           true,
				InlineDiagBold:             true,
				ChromeHeadingBold:          true,
				MarkdownHeadingBold:        true,
				MarkdownHeadingDoubleUnder: true,
				MarkdownEmphasisItalic:     true,
				MarkdownEmphasisBold:       true,
				MarkdownStrongBold:         true,
				MarkdownLinkBold:           true,
			},
		},
		{
			Name:        "reading",
			Label:       "Soft Reading",
			Badge:       "Prose",
			Description: "Bookish reading hierarchy · dimmed punctuation, clear prose",
			Tagline:     "Calm reading & code review",
			Summary:     "Dim punctuation · Clear italic comments · Bold definitions",
			Specimen:    "Aa",
			Style: FontDisplayStyle{
				AllowItalic:            true,
				AllowBold:              true,
				CommentItalic:          FontAttrOn,
				KeywordBold:            FontAttrOff,
				KeywordItalic:          FontAttrOff,
				FunctionBold:           FontAttrOn,
				TypeBold:               FontAttrOn,
				PunctuationDim:         true,
				ActiveTabBold:          true,
				PreviewTabItalic:       true,
				LineNumberDim:          true,
				BreadcrumbItalic:       true,
				InlineMetaItalic:       true,
				InlineMetaDim:          true,
				ChromeHeadingBold:      true,
				MarkdownHeadingBold:    true,
				MarkdownEmphasisItalic: true,
				MarkdownStrongBold:     true,
				MarkdownMutedItalic:    true,
				MarkdownMutedDim:       true,
			},
		},
	}
}

func DefaultFontDisplay() FontDisplayPreset {
	return FontDisplayPresets()[0]
}

func FindFontDisplay(name string) (FontDisplayPreset, bool) {
	for _, preset := range FontDisplayPresets() {
		if preset.Name == name {
			return preset, true
		}
	}
	return FontDisplayPreset{}, false
}

func ResolveFontDisplay(name string) FontDisplayPreset {
	if preset, ok := FindFontDisplay(name); ok {
		return preset
	}
	return DefaultFontDisplay()
}

// SaveFontDisplay updates only the fontDisplay setting atomically, preserving
// unrelated settings, unknown keys, permissions, and config symlinks.
func SaveFontDisplay(path, name string) error {
	if _, ok := FindFontDisplay(name); !ok {
		return fmt.Errorf("unknown fontDisplay %q", name)
	}
	return saveSettings(path, map[string]any{"fontDisplay": name})
}
