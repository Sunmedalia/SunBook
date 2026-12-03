package main

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/Sunmedalia/SunBook/sdk/go/sunbookplugin"
)

func wordCount(ctx *sunbookplugin.CallContext) (sunbookplugin.Result, error) {
	if ctx.Document == nil {
		return sunbookplugin.Result{}, sunbookplugin.NewError("Open a document first")
	}
	text := ctx.Document.Text
	words := len(strings.Fields(text))
	lines := strings.Count(text, "\n") + 1
	chars := utf8.RuneCountInString(text)
	byteLen := len(text)
	return sunbookplugin.Result{
		Title: "Document summary",
		Body:  fmt.Sprintf("Words: %d\nLines: %d\nCharacters: %d\nUTF-8 bytes: %d", words, lines, chars, byteLen),
	}, nil
}

func uppercaseSelection(ctx *sunbookplugin.CallContext) (sunbookplugin.Result, error) {
	if ctx.Document == nil {
		return sunbookplugin.Result{}, sunbookplugin.NewError("Open a document first")
	}
	var edits []sunbookplugin.Edit
	for _, sel := range ctx.Document.Selections {
		part, start, end, err := sunbookplugin.SelectedText(ctx.Document, sel)
		if err != nil {
			return sunbookplugin.Result{}, err
		}
		if start != end {
			edits = append(edits, sunbookplugin.Edit{
				Start: start,
				End:   end,
				Text:  strings.ToUpper(part),
			})
		}
	}
	if len(edits) == 0 {
		return sunbookplugin.Result{
			Message: "Select text, then run Uppercase Selection again.",
		}, nil
	}
	return sunbookplugin.Result{
		Title: "Uppercase selection",
		Edits: edits,
	}, nil
}

func newPlugin() *sunbookplugin.Plugin {
	return sunbookplugin.New(map[string]sunbookplugin.Handler{
		"word-count":          wordCount,
		"uppercase-selection": uppercaseSelection,
	})
}

func main() {
	newPlugin().Run()
}
