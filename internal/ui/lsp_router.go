package ui

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"sunbook/internal/editor"
	"sunbook/internal/lsp"
)

var (
	// multiLSPFanOutGrace bounds how long a multi-server fan-out request
	// (hover, definition, references, codeAction, signatureHelp) waits for
	// slower sibling servers once at least one server returns a non-empty
	// result. Single-server requests never arm a grace timer.
	multiLSPFanOutGrace = 350 * time.Millisecond

	// multiLSPCompletionGrace bounds how long multi-server completion waits
	// for slower sibling servers after the first server returns candidates.
	multiLSPCompletionGrace = 250 * time.Millisecond
)

type lspFanOutResult struct {
	ServerKey string
	Client    *lsp.Client
	Raw       json.RawMessage
	Err       error
}

// fanOutCollector coordinates parallel multi-server LSP responses with an
// optional post-first-hit grace deadline so one slow or indexing server cannot
// block fast sibling results for the full RPC timeout.
type fanOutCollector[T any] struct {
	mu         sync.Mutex
	results    []T
	arrived    []bool
	remaining  int
	done       bool
	grace      time.Duration
	timer      *time.Timer
	cancel     context.CancelFunc
	onComplete func(results []T, arrived []bool, timedOut bool)
}

func newFanOutCollector[T any](n int, grace time.Duration, cancel context.CancelFunc, onComplete func(results []T, arrived []bool, timedOut bool)) *fanOutCollector[T] {
	if n <= 1 {
		grace = 0
	}
	return &fanOutCollector[T]{
		results:    make([]T, n),
		arrived:    make([]bool, n),
		remaining:  n,
		grace:      grace,
		cancel:     cancel,
		onComplete: onComplete,
	}
}

func (c *fanOutCollector[T]) Record(i int, val T, triggerGrace bool) {
	c.mu.Lock()
	if c.done {
		c.mu.Unlock()
		return
	}
	if i >= 0 && i < len(c.results) && !c.arrived[i] {
		c.arrived[i] = true
		c.results[i] = val
		c.remaining--
	}
	if c.remaining <= 0 {
		c.done = true
		if c.timer != nil {
			c.timer.Stop()
			c.timer = nil
		}
		c.mu.Unlock()
		if c.cancel != nil {
			c.cancel()
		}
		c.onComplete(c.results, c.arrived, false)
		return
	}
	if triggerGrace && c.grace > 0 && c.timer == nil {
		c.timer = time.AfterFunc(c.grace, c.expire)
	}
	c.mu.Unlock()
}

func (c *fanOutCollector[T]) expire() {
	c.mu.Lock()
	if c.done {
		c.mu.Unlock()
		return
	}
	c.done = true
	c.timer = nil
	c.mu.Unlock()
	if c.cancel != nil {
		c.cancel()
	}
	c.onComplete(c.results, c.arrived, true)
}

func hasNonEmptyLSPPayload(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return false
	}
	switch string(trimmed) {
	case "null", "[]", "{}", `""`:
		return false
	}
	return true
}

func (a *App) requestPrimary(method, capability string, extra map[string]any, done func(*editor.Document, json.RawMessage)) {
	d := a.view().Doc
	params := map[string]any{
		"textDocument": map[string]any{"uri": a.lspURI(d.Path)},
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
	parentCtx, _ := a.beginLSPMethodRequest(method)
	b.Client.Request(parentCtx, method, params, func(raw json.RawMessage, err error) {
		a.post(func() {
			if parentCtx.Err() != nil {
				return
			}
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
	uri := a.lspURI(d.Path)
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
	parentCtx, _ := a.beginLSPMethodRequest(method)
	reqCtx, reqCancel := context.WithCancel(parentCtx)
	collector := newFanOutCollector(len(bindings), multiLSPFanOutGrace, reqCancel, func(results []lspFanOutResult, arrived []bool, _ bool) {
		a.post(func() {
			if parentCtx.Err() != nil {
				return
			}
			if a.view() == nil || a.view().Doc != d || d.Buffer.Version != version {
				if staleMsg != "" {
					a.notify(staleMsg)
				}
				return
			}
			completed := make([]lspFanOutResult, 0, len(results))
			for i, r := range results {
				if arrived[i] {
					completed = append(completed, r)
				}
			}
			done(d, completed)
		})
	})
	for i, b := range bindings {
		i, b := i, b
		params := buildParams(b)
		b.Client.Request(reqCtx, method, params, func(raw json.RawMessage, err error) {
			collector.Record(i, lspFanOutResult{
				ServerKey: b.ServerKey,
				Client:    b.Client,
				Raw:       raw,
				Err:       err,
			}, err == nil && hasNonEmptyLSPPayload(raw))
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
