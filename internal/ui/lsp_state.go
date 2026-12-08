package ui

import (
	"context"
	"time"

	"sunbook/internal/editor"
	"sunbook/internal/lsp"
)

// lspState owns language server clients, document bindings, diagnostics,
// completion, inline completion, inlay hints, floats, jump history,
// semantic selection, and Problems panel cursor state.
type lspState struct {
	clients                       map[string]*lsp.Client
	clientConfigs                 map[string]string
	clientStderrs                 map[string]string
	starting                      map[string]bool
	startCancels                  map[string]context.CancelFunc
	startDones                    map[string]chan struct{}
	stopping                      map[string]chan struct{}
	languageSeq                   int
	languageKeySeq                map[string]int
	serverErrors                  map[string]string
	opened                        map[*editor.Document]*lsp.Client
	diagnostics                   map[string]lsp.Diagnostics
	diagnosticCache               map[*editor.Document]*diagnosticCache
	completionCancel              context.CancelFunc
	completionAcceptCancel        context.CancelFunc
	completionAcceptSeq           uint64
	completionReq                 *completionRequestState
	completion                    *completionState
	completionDue                 time.Time
	completionTriggerKind         int
	completionTriggerChar         string
	completionPreserving          bool
	inlineCompletion              *inlineCompletionState
	inlineCompletionDue           time.Time
	inlineCompletionPollDue       time.Time
	inlineCompletionPending       *inlineCompletionPending
	inlineCompletionInFlight      bool
	inlineCompletionInFlightReqID uint64
	inlineCompletionReqID         uint64
	inlineCompletionPreserving    bool
	ghostVirtual                  [2]ghostVirtualSpan
	inlineDiagnosticsDisabled     bool
	inlayHintsDisabled            bool
	inlayHints                    map[*editor.Document]*inlayHintDocState
	hoverFloat                    *hoverFloatState
	sigFloat                      *signatureFloatState
	sigCancel                     context.CancelFunc
	wsSymbolCancel                context.CancelFunc
	wsSymbolSeq                   int
	jumpList                      jumpHistory
	semanticSel                   semanticSelectionState
	problemSelected, problemTop   int
}

func newLSPState() lspState {
	return lspState{
		clients:        map[string]*lsp.Client{},
		clientConfigs:  map[string]string{},
		clientStderrs:  map[string]string{},
		starting:       map[string]bool{},
		startCancels:   map[string]context.CancelFunc{},
		startDones:     map[string]chan struct{}{},
		stopping:       map[string]chan struct{}{},
		languageKeySeq: map[string]int{},
		serverErrors:   map[string]string{},
		opened:         map[*editor.Document]*lsp.Client{},
		diagnostics:    map[string]lsp.Diagnostics{},
	}
}

func (a *App) closeLSP() {
	a.cancelLSPNavigation()
	for _, c := range a.clients {
		c.Close()
	}
}

func (a *App) setLSPReadOnly() {
	a.stopAllLanguageServers()
	a.dismissCompletion()
	a.clearLSPFloats()
	a.cancelLSPNavigation()
	a.clearInlineCompletion()
}

func (a *App) resetLSPForWorkspaceSwitch() {
	a.stopAllLanguageServers()
	a.dismissCompletion()
	a.clearLSPFloats()
	a.cancelLSPNavigation()
	a.clearInlineCompletion()
	a.jumpList = jumpHistory{}
	a.semanticSel = semanticSelectionState{}
	a.problemSelected, a.problemTop = 0, 0
}
