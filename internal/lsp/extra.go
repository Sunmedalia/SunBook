package lsp

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
)

// Hover holds parsed LSP textDocument/hover contents normalized to Markdown.
type Hover struct {
	Markdown string
	Range    *Range
}

// ParameterInformation describes a single parameter in an LSP SignatureInformation.
// LabelStart and LabelEnd are UTF-8 byte offsets within the parent signature Label,
// or -1 when the parameter label could not be mapped onto the signature string.
type ParameterInformation struct {
	Label         string
	LabelStart    int
	LabelEnd      int
	Documentation string
}

// SignatureInformation describes one callable signature returned by textDocument/signatureHelp.
type SignatureInformation struct {
	Label           string
	Documentation   string
	Parameters      []ParameterInformation
	ActiveParameter *int
}

// SignatureHelp is the parsed response of textDocument/signatureHelp.
type SignatureHelp struct {
	Signatures      []SignatureInformation
	ActiveSignature int
	ActiveParameter int
}

// ActiveParamIndex returns the active parameter index for the currently active
// signature, or -1 if no valid parameter is active.
func (s *SignatureHelp) ActiveParamIndex() int {
	if s == nil || len(s.Signatures) == 0 {
		return -1
	}
	sigIdx := s.ActiveSignature
	if sigIdx < 0 || sigIdx >= len(s.Signatures) {
		sigIdx = 0
	}
	sig := s.Signatures[sigIdx]
	if len(sig.Parameters) == 0 {
		return -1
	}
	idx := s.ActiveParameter
	if sig.ActiveParameter != nil {
		idx = *sig.ActiveParameter
	}
	if idx < 0 || idx >= len(sig.Parameters) {
		return -1
	}
	return idx
}

// WorkspaceSymbol represents a symbol returned by LSP workspace/symbol.
type WorkspaceSymbol struct {
	Name      string
	Container string
	Kind      int
	URI       string
	Range     Range
}

// ParseHover decodes an LSP textDocument/hover response (MarkupContent,
// MarkedString, or []MarkedString) into Markdown text.
func ParseHover(raw json.RawMessage) (Hover, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return Hover{}, nil
	}
	var payload struct {
		Contents json.RawMessage `json:"contents"`
		Range    *Range          `json:"range,omitempty"`
	}
	if err := json.Unmarshal(trimmed, &payload); err != nil {
		return Hover{}, err
	}
	var parts []string
	var parse func(json.RawMessage) error
	parse = func(v json.RawMessage) error {
		v = bytes.TrimSpace(v)
		if len(v) == 0 || string(v) == "null" {
			return nil
		}
		switch v[0] {
		case '"':
			var s string
			if err := json.Unmarshal(v, &s); err != nil {
				return err
			}
			if strings.TrimSpace(s) != "" {
				parts = append(parts, s)
			}
		case '[':
			var list []json.RawMessage
			if err := json.Unmarshal(v, &list); err != nil {
				return err
			}
			for _, item := range list {
				if err := parse(item); err != nil {
					return err
				}
			}
		case '{':
			var obj struct {
				Kind     string `json:"kind"`
				Language string `json:"language"`
				Value    string `json:"value"`
			}
			if err := json.Unmarshal(v, &obj); err != nil {
				return err
			}
			if strings.TrimSpace(obj.Value) == "" {
				return nil
			}
			if obj.Language != "" {
				parts = append(parts, "```"+obj.Language+"\n"+strings.TrimRight(obj.Value, "\n")+"\n```")
			} else {
				parts = append(parts, obj.Value)
			}
		}
		return nil
	}
	if err := parse(payload.Contents); err != nil {
		return Hover{}, err
	}
	return Hover{
		Markdown: strings.Join(parts, "\n\n"),
		Range:    payload.Range,
	}, nil
}

// ParseSignatureHelp decodes an LSP textDocument/signatureHelp response.
func ParseSignatureHelp(raw json.RawMessage) (*SignatureHelp, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return nil, nil
	}
	var payload struct {
		Signatures []struct {
			Label         string          `json:"label"`
			Documentation json.RawMessage `json:"documentation,omitempty"`
			Parameters    []struct {
				Label         json.RawMessage `json:"label"`
				Documentation json.RawMessage `json:"documentation,omitempty"`
			} `json:"parameters,omitempty"`
			ActiveParameter *int `json:"activeParameter,omitempty"`
		} `json:"signatures"`
		ActiveSignature int `json:"activeSignature"`
		ActiveParameter int `json:"activeParameter"`
	}
	if err := json.Unmarshal(trimmed, &payload); err != nil {
		return nil, err
	}
	if len(payload.Signatures) == 0 {
		return nil, nil
	}
	sigs := make([]SignatureInformation, 0, len(payload.Signatures))
	for _, s := range payload.Signatures {
		info := SignatureInformation{
			Label:           s.Label,
			Documentation:   parseDocumentation(s.Documentation),
			ActiveParameter: s.ActiveParameter,
		}
		searchFrom := 0
		if open := strings.IndexByte(s.Label, '('); open >= 0 {
			searchFrom = open + 1
		}
		for _, p := range s.Parameters {
			param := ParameterInformation{
				LabelStart:    -1,
				LabelEnd:      -1,
				Documentation: parseDocumentation(p.Documentation),
			}
			rawLabel := bytes.TrimSpace(p.Label)
			if len(rawLabel) > 0 && rawLabel[0] == '[' {
				var offsets [2]int
				if err := json.Unmarshal(rawLabel, &offsets); err != nil {
					return nil, err
				}
				if lo, hi, ok := utf16RangeToBytes(s.Label, offsets[0], offsets[1]); ok {
					param.LabelStart = lo
					param.LabelEnd = hi
					param.Label = s.Label[lo:hi]
					searchFrom = hi
				}
			} else if len(rawLabel) > 0 && rawLabel[0] == '"' {
				var label string
				if err := json.Unmarshal(rawLabel, &label); err != nil {
					return nil, err
				}
				param.Label = label
				if label != "" {
					if idx := strings.Index(s.Label[searchFrom:], label); idx >= 0 {
						param.LabelStart = searchFrom + idx
						param.LabelEnd = param.LabelStart + len(label)
						searchFrom = param.LabelEnd
					} else if idx := strings.Index(s.Label, label); idx >= 0 {
						param.LabelStart = idx
						param.LabelEnd = idx + len(label)
					}
				}
			}
			info.Parameters = append(info.Parameters, param)
		}
		sigs = append(sigs, info)
	}
	activeSig := payload.ActiveSignature
	if activeSig < 0 || activeSig >= len(sigs) {
		activeSig = 0
	}
	return &SignatureHelp{
		Signatures:      sigs,
		ActiveSignature: activeSig,
		ActiveParameter: payload.ActiveParameter,
	}, nil
}

// ParseWorkspaceSymbols decodes an LSP workspace/symbol response
// (either SymbolInformation[] or LSP 3.17 WorkspaceSymbol[]).
func ParseWorkspaceSymbols(raw json.RawMessage) ([]WorkspaceSymbol, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return nil, nil
	}
	var entries []struct {
		Name          string `json:"name"`
		Kind          int    `json:"kind"`
		ContainerName string `json:"containerName"`
		Location      struct {
			URI   string `json:"uri"`
			Range *Range `json:"range,omitempty"`
		} `json:"location"`
	}
	if err := json.Unmarshal(trimmed, &entries); err != nil {
		return nil, err
	}
	out := make([]WorkspaceSymbol, 0, len(entries))
	for _, entry := range entries {
		if entry.Name == "" || entry.Location.URI == "" {
			continue
		}
		var rng Range
		if entry.Location.Range != nil {
			rng = *entry.Location.Range
		}
		out = append(out, WorkspaceSymbol{
			Name:      entry.Name,
			Container: entry.ContainerName,
			Kind:      entry.Kind,
			URI:       entry.Location.URI,
			Range:     rng,
		})
	}
	return out, nil
}

func (c *Client) hasStaticCompletionProvider() bool {
	if c == nil {
		return false
	}
	raw := bytes.TrimSpace(c.Capabilities["completionProvider"])
	return len(raw) > 0 && string(raw) != "false" && string(raw) != "null"
}

func (c *Client) docLanguageIDLocked(path string) string {
	if path == "" || c.docLangs == nil {
		return ""
	}
	return c.docLangs[c.cleanPath(path)]
}

// SupportsCompletion reports whether completion is supported for path via
// either static capabilities or a matching dynamic registration selector.
func (c *Client) SupportsCompletion(path string) bool {
	if c == nil {
		return false
	}
	if c.hasStaticCompletionProvider() {
		return true
	}
	c.handlerMu.RLock()
	defer c.handlerMu.RUnlock()
	langID := c.docLanguageIDLocked(path)
	for _, dyn := range c.dynamicCompletion {
		if path == "" || matchesDocumentSelector(dyn.DocumentSelector, c.root, path, langID) {
			return true
		}
	}
	return false
}

// CompletionTriggerCharacters returns the server-advertised trigger characters
// for textDocument/completion, merging static capabilities and any dynamic
// client/registerCapability registrations.
func (c *Client) CompletionTriggerCharacters() []string {
	return c.CompletionTriggerCharactersFor("")
}

// CompletionTriggerCharactersFor returns trigger characters applicable to path,
// filtering dynamic registrations by their LSP 3.17 documentSelector.
func (c *Client) CompletionTriggerCharactersFor(path string) []string {
	if c == nil {
		return nil
	}
	seen := make(map[string]bool)
	var out []string
	addChars := func(chars []string) {
		for _, ch := range chars {
			if ch != "" && !seen[ch] {
				seen[ch] = true
				out = append(out, ch)
			}
		}
	}
	raw := bytes.TrimSpace(c.Capabilities["completionProvider"])
	if len(raw) > 0 && raw[0] == '{' {
		var opts completionProviderOptions
		if json.Unmarshal(raw, &opts) == nil {
			addChars(opts.TriggerCharacters)
		}
	}
	c.handlerMu.RLock()
	langID := c.docLanguageIDLocked(path)
	for _, dyn := range c.sortedDynamicCompletionLocked() {
		if path == "" || matchesDocumentSelector(dyn.DocumentSelector, c.root, path, langID) {
			addChars(dyn.TriggerCharacters)
		}
	}
	c.handlerMu.RUnlock()
	return out
}

// Completion issues a textDocument/completion request with proper CompletionContext
// and delivers the parsed CompletionList (preserving isIncomplete).
func (c *Client) Completion(ctx context.Context, path string, pos Position, triggerKind int, triggerChar string, cb func(CompletionList, error)) {
	if triggerKind < 1 || triggerKind > 3 {
		triggerKind = 1
	}
	contextObj := map[string]any{
		"triggerKind": triggerKind,
	}
	if triggerKind == 2 && triggerChar != "" {
		contextObj["triggerCharacter"] = triggerChar
	}
	params := map[string]any{
		"textDocument": map[string]string{"uri": c.URI(path)},
		"position":     pos,
		"context":      contextObj,
	}
	c.Request(ctx, "textDocument/completion", params, func(raw json.RawMessage, err error) {
		if err != nil {
			cb(CompletionList{}, err)
			return
		}
		list, parseErr := ParseCompletionList(raw)
		cb(list, parseErr)
	})
}

// SupportsCompletionResolve reports whether the server advertised
// completionProvider.resolveProvider = true statically or dynamically.
func (c *Client) SupportsCompletionResolve() bool {
	return c.SupportsCompletionResolveFor("")
}

// SupportsCompletionResolveFor reports whether completionItem/resolve is
// supported for path via static capabilities or a matching dynamic registration.
func (c *Client) SupportsCompletionResolveFor(path string) bool {
	if c == nil {
		return false
	}
	raw := bytes.TrimSpace(c.Capabilities["completionProvider"])
	if len(raw) > 0 && raw[0] == '{' {
		var opts completionProviderOptions
		if json.Unmarshal(raw, &opts) == nil && opts.ResolveProvider {
			return true
		}
	}
	c.handlerMu.RLock()
	defer c.handlerMu.RUnlock()
	langID := c.docLanguageIDLocked(path)
	for _, dyn := range c.dynamicCompletion {
		if dyn.ResolveProvider && (path == "" || matchesDocumentSelector(dyn.DocumentSelector, c.root, path, langID)) {
			return true
		}
	}
	return false
}

// ResolveCompletion issues a completionItem/resolve request for item, sending
// the original lossless JSON payload when available (merged with any inherited
// itemDefaults.data) so servers like rust-analyzer and jdtls can compute
// deferred detail and additionalTextEdits.
func (c *Client) ResolveCompletion(ctx context.Context, item Completion, cb func(Completion, error)) {
	var params any = item
	if len(item.Raw) > 0 {
		payload := item.Raw
		if data := normalizeJSONRaw(item.Data); len(data) > 0 {
			payload = mergeRawJSONField(payload, "data", data)
		}
		params = payload
	}
	c.Request(ctx, "completionItem/resolve", params, func(raw json.RawMessage, err error) {
		if err != nil {
			cb(Completion{}, err)
			return
		}
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) == 0 || string(trimmed) == "null" {
			cb(item, nil)
			return
		}
		var resolved Completion
		if err := json.Unmarshal(trimmed, &resolved); err != nil {
			cb(Completion{}, err)
			return
		}
		resolved.Raw = append(json.RawMessage(nil), trimmed...)
		resolved.Data = normalizeJSONRaw(resolved.Data)
		if len(resolved.RawDocumentation) > 0 {
			resolved.Documentation = parseDocumentation(resolved.RawDocumentation)
		}
		if resolved.IsDeprecated() {
			resolved.Deprecated = true
		}
		if resolved.Label == "" {
			resolved.Label = item.Label
		}
		cb(resolved, nil)
	})
}

// SignatureTriggerCharacters returns the server-advertised trigger and retrigger
// characters for textDocument/signatureHelp.
func (c *Client) SignatureTriggerCharacters() []string {
	if c == nil {
		return nil
	}
	raw := bytes.TrimSpace(c.Capabilities["signatureHelpProvider"])
	if len(raw) == 0 || raw[0] != '{' {
		return nil
	}
	var opts struct {
		TriggerCharacters   []string `json:"triggerCharacters"`
		RetriggerCharacters []string `json:"retriggerCharacters"`
	}
	if json.Unmarshal(raw, &opts) != nil {
		return nil
	}
	seen := make(map[string]bool, len(opts.TriggerCharacters)+len(opts.RetriggerCharacters))
	var out []string
	for _, ch := range append(opts.TriggerCharacters, opts.RetriggerCharacters...) {
		if ch != "" && !seen[ch] {
			seen[ch] = true
			out = append(out, ch)
		}
	}
	return out
}

// SignatureHelp issues a textDocument/signatureHelp request and delivers the parsed response.
func (c *Client) SignatureHelp(ctx context.Context, path string, pos Position, triggerKind int, triggerChar string, isRetrigger bool, cb func(*SignatureHelp, error)) {
	contextObj := map[string]any{
		"triggerKind": triggerKind,
		"isRetrigger": isRetrigger,
	}
	if triggerChar != "" {
		contextObj["triggerCharacter"] = triggerChar
	}
	params := map[string]any{
		"textDocument": map[string]string{"uri": c.URI(path)},
		"position":     pos,
		"context":      contextObj,
	}
	c.Request(ctx, "textDocument/signatureHelp", params, func(raw json.RawMessage, err error) {
		if err != nil {
			cb(nil, err)
			return
		}
		help, parseErr := ParseSignatureHelp(raw)
		cb(help, parseErr)
	})
}

// WorkspaceSymbols issues a workspace/symbol request and delivers the parsed symbols.
func (c *Client) WorkspaceSymbols(ctx context.Context, query string, cb func([]WorkspaceSymbol, error)) {
	c.Request(ctx, "workspace/symbol", map[string]any{"query": query}, func(raw json.RawMessage, err error) {
		if err != nil {
			cb(nil, err)
			return
		}
		syms, parseErr := ParseWorkspaceSymbols(raw)
		cb(syms, parseErr)
	})
}

// InlayHintKind constants from the LSP 3.17 specification.
const (
	InlayHintKindType      = 1
	InlayHintKindParameter = 2
)

// InlayHint represents a parsed LSP textDocument/inlayHint item.
type InlayHint struct {
	Position     Position
	Label        string
	Kind         int
	PaddingLeft  bool
	PaddingRight bool
	Tooltip      string
}

// ParseInlayHints decodes an LSP textDocument/inlayHint response ([]InlayHint | null).
func ParseInlayHints(raw json.RawMessage) ([]InlayHint, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return nil, nil
	}
	var wire []struct {
		Position     Position        `json:"position"`
		Label        json.RawMessage `json:"label"`
		Kind         int             `json:"kind,omitempty"`
		PaddingLeft  bool            `json:"paddingLeft,omitempty"`
		PaddingRight bool            `json:"paddingRight,omitempty"`
		Tooltip      json.RawMessage `json:"tooltip,omitempty"`
	}
	if err := json.Unmarshal(trimmed, &wire); err != nil {
		return nil, err
	}
	out := make([]InlayHint, 0, len(wire))
	for _, w := range wire {
		label := parseInlayHintLabel(w.Label)
		if label == "" {
			continue
		}
		out = append(out, InlayHint{
			Position:     w.Position,
			Label:        label,
			Kind:         w.Kind,
			PaddingLeft:  w.PaddingLeft,
			PaddingRight: w.PaddingRight,
			Tooltip:      parseDocumentation(w.Tooltip),
		})
	}
	return out, nil
}

func parseInlayHintLabel(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return ""
	}
	if trimmed[0] == '"' {
		var s string
		if json.Unmarshal(trimmed, &s) == nil {
			return s
		}
		return ""
	}
	if trimmed[0] == '[' {
		var parts []struct {
			Value string `json:"value"`
		}
		if json.Unmarshal(trimmed, &parts) == nil {
			var sb strings.Builder
			for _, p := range parts {
				sb.WriteString(p.Value)
			}
			return sb.String()
		}
	}
	return ""
}

// InlayHints issues a viewport-scoped textDocument/inlayHint request for [startLine, endLine].
func (c *Client) InlayHints(ctx context.Context, path string, startLine, endLine int, cb func([]InlayHint, error)) {
	if startLine < 0 {
		startLine = 0
	}
	if endLine < startLine {
		endLine = startLine
	}
	params := map[string]any{
		"textDocument": map[string]string{"uri": c.URI(path)},
		"range": Range{
			Start: Position{Line: startLine, Character: 0},
			End:   Position{Line: endLine + 1, Character: 0},
		},
	}
	c.Request(ctx, "textDocument/inlayHint", params, func(raw json.RawMessage, err error) {
		if err != nil {
			cb(nil, err)
			return
		}
		hints, parseErr := ParseInlayHints(raw)
		cb(hints, parseErr)
	})
}

const (
	HighlightText  = 1
	HighlightRead  = 2
	HighlightWrite = 3
)

// DocumentHighlight represents one symbol occurrence returned by textDocument/documentHighlight.
type DocumentHighlight struct {
	Range Range `json:"range"`
	Kind  int   `json:"kind,omitempty"`
}

// ParseDocumentHighlights decodes a textDocument/documentHighlight response.
func ParseDocumentHighlights(raw json.RawMessage) ([]DocumentHighlight, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return nil, nil
	}
	var items []DocumentHighlight
	if err := json.Unmarshal(trimmed, &items); err != nil {
		return nil, err
	}
	for i := range items {
		if items[i].Kind < HighlightText || items[i].Kind > HighlightWrite {
			items[i].Kind = HighlightText
		}
	}
	return items, nil
}

// DocumentHighlight requests same-document symbol highlights at pos.
func (c *Client) DocumentHighlight(ctx context.Context, path string, pos Position, cb func([]DocumentHighlight, error)) {
	params := map[string]any{
		"textDocument": map[string]string{"uri": c.URI(path)},
		"position":     pos,
	}
	c.Request(ctx, "textDocument/documentHighlight", params, func(raw json.RawMessage, err error) {
		if err != nil {
			cb(nil, err)
			return
		}
		items, parseErr := ParseDocumentHighlights(raw)
		cb(items, parseErr)
	})
}

func parseDocumentation(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return ""
	}
	if trimmed[0] == '"' {
		var s string
		if json.Unmarshal(trimmed, &s) == nil {
			return s
		}
		return ""
	}
	if trimmed[0] == '{' {
		var obj struct {
			Value string `json:"value"`
		}
		if json.Unmarshal(trimmed, &obj) == nil {
			return obj.Value
		}
	}
	return ""
}

func utf16RangeToBytes(s string, startU16, endU16 int) (int, int, bool) {
	if startU16 < 0 || endU16 < startU16 {
		return 0, 0, false
	}
	startByte, endByte := -1, -1
	u16 := 0
	for i, r := range s {
		if u16 == startU16 && startByte < 0 {
			startByte = i
		}
		if u16 == endU16 && endByte < 0 {
			endByte = i
			break
		}
		u16++
		if r > 0xffff {
			u16++
		}
	}
	if u16 == startU16 && startByte < 0 {
		startByte = len(s)
	}
	if u16 == endU16 && endByte < 0 {
		endByte = len(s)
	}
	if startByte < 0 || endByte < startByte {
		return 0, 0, false
	}
	return startByte, endByte, true
}
