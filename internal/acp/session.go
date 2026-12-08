package acp

import (
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// SessionState describes the live lifecycle state of an ACP session.
type SessionState string

const (
	StateStopped           SessionState = "stopped"
	StateStarting          SessionState = "starting"
	StateInitializing      SessionState = "initializing"
	StateAuthRequired      SessionState = "auth_required"
	StateReady             SessionState = "ready"
	StatePrompting         SessionState = "prompting"
	StateWaitingPermission SessionState = "waiting_permission"
	StateCancelling        SessionState = "cancelling"
	StateError             SessionState = "error"
)

// Active reports whether an agent process or turn is currently live.
func (s SessionState) Active() bool {
	switch s {
	case StateStarting, StateInitializing, StateAuthRequired, StateReady, StatePrompting, StateWaitingPermission, StateCancelling:
		return true
	}
	return false
}

// Busy reports whether the agent is actively running a prompt turn or awaiting approval.
func (s SessionState) Busy() bool {
	return s == StatePrompting || s == StateWaitingPermission || s == StateCancelling
}

type approvalScopeKey struct {
	Workspace string
	Kind      string
	Target    string
}

type storedApproval struct {
	OptionKind string // PermissionAllowAlways or PermissionRejectAlways
	RecordedAt time.Time
}

// ApprovalMemory caches allow_always / reject_always permission decisions strictly
// within a single ACP session and workspace. It is never persisted across sessions.
type ApprovalMemory struct {
	mu      sync.RWMutex
	entries map[approvalScopeKey]storedApproval
}

func NewApprovalMemory() *ApprovalMemory {
	return &ApprovalMemory{entries: make(map[approvalScopeKey]storedApproval)}
}

// Check returns a matching option ID from req.Options when a session-scoped
// allow_always or reject_always policy already covers this request.
func (m *ApprovalMemory) Check(workspace string, req RequestPermissionParams) (optionID string, matchedKind string, ok bool) {
	if m == nil {
		return "", "", false
	}
	key := buildApprovalKey(workspace, req)
	m.mu.RLock()
	entry, exists := m.entries[key]
	m.mu.RUnlock()
	if !exists {
		return "", "", false
	}
	// Match the agent-provided option corresponding to the remembered policy kind.
	wantKinds := []string{entry.OptionKind}
	if entry.OptionKind == PermissionAllowAlways {
		wantKinds = append(wantKinds, PermissionAllowOnce)
	} else if entry.OptionKind == PermissionRejectAlways {
		wantKinds = append(wantKinds, PermissionRejectOnce)
	}
	for _, want := range wantKinds {
		for _, opt := range req.Options {
			if opt.Kind == want {
				return opt.OptionID, entry.OptionKind, true
			}
		}
	}
	return "", "", false
}

// Record stores an allow_always or reject_always choice in memory for this session.
func (m *ApprovalMemory) Record(workspace string, req RequestPermissionParams, chosen PermissionOption) {
	if m == nil {
		return
	}
	if chosen.Kind != PermissionAllowAlways && chosen.Kind != PermissionRejectAlways {
		return
	}
	key := buildApprovalKey(workspace, req)
	m.mu.Lock()
	if m.entries == nil {
		m.entries = make(map[approvalScopeKey]storedApproval)
	}
	m.entries[key] = storedApproval{
		OptionKind: chosen.Kind,
		RecordedAt: time.Now(),
	}
	m.mu.Unlock()
}

// Reset clears all remembered always-allow / always-reject entries for this session.
func (m *ApprovalMemory) Reset() {
	if m == nil {
		return
	}
	m.mu.Lock()
	clear(m.entries)
	m.mu.Unlock()
}

// Count returns how many session-scoped approval rules are currently active.
func (m *ApprovalMemory) Count() int {
	if m == nil {
		return 0
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.entries)
}

func buildApprovalKey(workspace string, req RequestPermissionParams) approvalScopeKey {
	kind := strings.ToLower(strings.TrimSpace(req.ToolCall.Kind))
	if kind == "" {
		kind = "other"
	}
	target := approvalTargetSignature(kind, req.ToolCall)
	return approvalScopeKey{
		Workspace: workspace,
		Kind:      kind,
		Target:    target,
	}
}

func approvalTargetSignature(kind string, tc ToolCallSummary) string {
	// For command execution, scope always-allow by the executable token (not arbitrary shell commands).
	if kind == "execute" {
		if cmd := extractCommandPrefix(tc); cmd != "" {
			return "cmd:" + cmd
		}
	}
	// For file read/edit/search/think tools, scope by tool kind + normalized title prefix.
	title := strings.ToLower(strings.TrimSpace(tc.Title))
	if idx := strings.IndexByte(title, ':'); idx > 0 {
		title = strings.TrimSpace(title[:idx])
	}
	if len(title) > 48 {
		title = title[:48]
	}
	return title
}

func extractCommandPrefix(tc ToolCallSummary) string {
	if len(tc.RawInput) > 0 {
		var obj map[string]any
		if json.Unmarshal(tc.RawInput, &obj) == nil {
			for _, field := range []string{"command", "cmd"} {
				if raw, ok := obj[field].(string); ok {
					fields := strings.Fields(raw)
					if len(fields) > 0 {
						return strings.ToLower(fields[0])
					}
				}
			}
		}
	}
	return ""
}

// PendingPermission represents one queued Agent -> Client permission request.
type PendingPermission struct {
	ID         uint64
	AgentName  string
	Params     RequestPermissionParams
	ReceivedAt time.Time
	respond    chan RequestPermissionResult
	once       sync.Once
}

// Respond delivers the user's decision back to the awaiting RPC handler.
func (p *PendingPermission) Respond(res RequestPermissionResult) {
	if p == nil {
		return
	}
	p.once.Do(func() {
		p.respond <- res
		close(p.respond)
	})
}

// ResultChan returns the single-value channel delivering the final PermissionOutcome.
func (p *PendingPermission) ResultChan() <-chan RequestPermissionResult {
	return p.respond
}

// PermissionQueue manages concurrent session/request_permission calls in FIFO order.
type PermissionQueue struct {
	seq   atomic.Uint64
	mu    sync.Mutex
	items []*PendingPermission
}

func NewPermissionQueue() *PermissionQueue {
	return &PermissionQueue{}
}

func (q *PermissionQueue) Enqueue(agentName string, params RequestPermissionParams) *PendingPermission {
	item := &PendingPermission{
		ID:         q.seq.Add(1),
		AgentName:  agentName,
		Params:     params,
		ReceivedAt: time.Now(),
		respond:    make(chan RequestPermissionResult, 1),
	}
	q.mu.Lock()
	q.items = append(q.items, item)
	q.mu.Unlock()
	return item
}

func (q *PermissionQueue) Front() *PendingPermission {
	if q == nil {
		return nil
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.items) == 0 {
		return nil
	}
	return q.items[0]
}

func (q *PermissionQueue) Len() int {
	if q == nil {
		return 0
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.items)
}

func (q *PermissionQueue) Resolve(id uint64, res RequestPermissionResult) bool {
	if q == nil {
		return false
	}
	q.mu.Lock()
	var target *PendingPermission
	for i, it := range q.items {
		if it.ID == id {
			target = it
			q.items = append(q.items[:i], q.items[i+1:]...)
			break
		}
	}
	q.mu.Unlock()
	if target == nil {
		return false
	}
	target.Respond(res)
	return true
}

func (q *PermissionQueue) Remove(id uint64) {
	if q == nil {
		return
	}
	q.mu.Lock()
	for i, it := range q.items {
		if it.ID == id {
			q.items = append(q.items[:i], q.items[i+1:]...)
			break
		}
	}
	q.mu.Unlock()
}

// CancelAll resolves every queued permission request with outcome="cancelled".
func (q *PermissionQueue) CancelAll() {
	if q == nil {
		return
	}
	q.mu.Lock()
	pending := q.items
	q.items = nil
	q.mu.Unlock()
	for _, it := range pending {
		it.Respond(CancelledPermissionResult())
	}
}
