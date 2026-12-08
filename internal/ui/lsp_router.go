package ui

import (
	"encoding/json"
	"strings"
	"sync/atomic"

	"sunbook/internal/editor"
	"sunbook/internal/lsp"
)

type lspFanOutResult struct {
	ServerKey string
	Client    *lsp.Client
	Raw       json.RawMessage
	Err       error
}

func (a *App) requestPrimary(method, capability string, extra map[string]any, done func(*editor.Document, json.RawMessage)) {
	d := a.view().Doc
	params := map[string]any{
		"textDocument": map[string]any{"uri": lsp.URI(d.Path)},
		"position":     lsp.At(d.Buffer, a.view().Head()),
	}
	for k, v := range extra {
		params[k] = v
	}
	a.requestPrimaryWithParams(method, capability, params, "Document changed; request result ignored", done)
}

func (a *App) requestPrimaryWithParams(method, capability string, params map[string]any, staleMsg string, done func(*editor.Document, json.RawMessage)) {
	d := a.view().Doc
	if len(a.docLSPBindings(d)) == 0 {
		a.notify("Language server unavailable. Run sunbook --doctor or Restart Language Servers.")
		return
	}
	b := a.primaryLSPBinding(d, capability)
	if b == nil {
		a.notify("Language server does not support " + method)
		return
	}
	version := d.Buffer.Version
	b.Client.Request(a.ctx, method, params, func(raw json.RawMessage, err error) {
		a.post(func() {
			if err != nil {
				a.showError(err)
				return
			}
			if a.view() == nil || a.view().Doc != d || d.Buffer.Version != version {
				if staleMsg != "" {
					a.notify(staleMsg)
				}
				return
			}
			done(d, raw)
		})
	})
}

func (a *App) requestFanOut(method, capability string, extra map[string]any, done func(*editor.Document, []lspFanOutResult)) {
	d := a.view().Doc
	pos := lsp.At(d.Buffer, a.view().Head())
	uri := lsp.URI(d.Path)
	a.requestFanOutWithParams(method, capability, "Document changed; request result ignored", func(*docLSPBinding) map[string]any {
		params := map[string]any{
			"textDocument": map[string]any{"uri": uri},
			"position":     pos,
		}
		for k, v := range extra {
			params[k] = v
		}
		return params
	}, done)
}

func (a *App) requestFanOutWithParams(method, capability, staleMsg string, buildParams func(*docLSPBinding) map[string]any, done func(*editor.Document, []lspFanOutResult)) {
	d := a.view().Doc
	if len(a.docLSPBindings(d)) == 0 {
		a.notify("Language server unavailable. Run sunbook --doctor or Restart Language Servers.")
		return
	}
	bindings := a.capableLSPBindings(d, capability)
	if len(bindings) == 0 {
		a.notify("Language server does not support " + method)
		return
	}
	version := d.Buffer.Version
	results := make([]lspFanOutResult, len(bindings))
	var remaining atomic.Int32
	remaining.Store(int32(len(bindings)))
	for i, b := range bindings {
		i, b := i, b
		params := buildParams(b)
		b.Client.Request(a.ctx, method, params, func(raw json.RawMessage, err error) {
			results[i] = lspFanOutResult{
				ServerKey: b.ServerKey,
				Client:    b.Client,
				Raw:       raw,
				Err:       err,
			}
			if remaining.Add(-1) == 0 {
				a.post(func() {
					if a.view() == nil || a.view().Doc != d || d.Buffer.Version != version {
						if staleMsg != "" {
							a.notify(staleMsg)
						}
						return
					}
					done(d, results)
				})
			}
		})
	}
}

func allCompletionTriggerChars(bindings []*docLSPBinding, path string) []string {
	if len(bindings) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, b := range bindings {
		if b == nil || b.Client == nil {
			continue
		}
		for _, ch := range b.Client.CompletionTriggerCharactersFor(path) {
			if ch != "" && !seen[ch] {
				seen[ch] = true
				out = append(out, ch)
			}
		}
	}
	return out
}

func allSignatureTriggerChars(bindings []*docLSPBinding) []string {
	if len(bindings) == 0 {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, b := range bindings {
		if b == nil || b.Client == nil {
			continue
		}
		for _, ch := range b.Client.SignatureTriggerCharacters() {
			if ch != "" && !seen[ch] {
				seen[ch] = true
				out = append(out, ch)
			}
		}
	}
	return out
}

func lspServerDisplayLabel(serverKey string) string {
	if serverKey == "" {
		return ""
	}
	if strings.HasPrefix(serverKey, "plugin:") {
		rest := strings.TrimPrefix(serverKey, "plugin:")
		if idx := strings.LastIndex(rest, "/"); idx >= 0 && idx+1 < len(rest) {
			return rest[idx+1:]
		}
		return rest
	}
	return serverKey
}
