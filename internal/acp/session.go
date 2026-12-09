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
	// Remembered allow rules never auto-approve a high-risk command; the user
	// must confirm each destructive execution explicitly.
	if entry.OptionKind == PermissionAllowAlways && isHighRiskExecute(req.ToolCall) {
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
	if chosen.Kind == PermissionAllowAlways && isHighRiskExecute(req.ToolCall) {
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
	// For command execution, scope always-allow to the exact (whitespace-normalized)
	// command line. Keying by the executable token alone would let an approval for
	// "rm build.log" or "git add x" silently cover "rm -rf ~" or "git push -f".
	if kind == "execute" {
		if cmd := extractCommandLine(tc); cmd != "" {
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

// extractCommandLine returns the whitespace-normalized command line from a tool
// call's raw input ("command"/"cmd" as a string or argv array).
func extractCommandLine(tc ToolCallSummary) string {
	if len(tc.RawInput) == 0 {
		return ""
	}
	var obj map[string]any
	if json.Unmarshal(tc.RawInput, &obj) != nil {
		return ""
	}
	for _, field := range []string{"command", "cmd"} {
		switch v := obj[field].(type) {
		case string:
			if line := strings.Join(strings.Fields(v), " "); line != "" {
				return line
			}
		case []any:
			parts := make([]string, 0, len(v))
			for _, p := range v {
				if s, ok := p.(string); ok {
					parts = append(parts, s)
				}
			}
			if line := strings.Join(strings.Fields(strings.Join(parts, " ")), " "); line != "" {
				return line
			}
		}
	}
	return ""
}

// isHighRiskExecute reports whether tc is a command execution classified as
// high risk, either by the requesting agent ("risk":"high" in raw input) or by
// SunBook's own classifier.
func isHighRiskExecute(tc ToolCallSummary) bool {
	if !strings.EqualFold(strings.TrimSpace(tc.Kind), "execute") {
		return false
	}
	if len(tc.RawInput) > 0 {
		var obj map[string]any
		if json.Unmarshal(tc.RawInput, &obj) == nil {
			if r, ok := obj["risk"].(string); ok && strings.EqualFold(r, "high") {
				return true
			}
		}
	}
	line := extractCommandLine(tc)
	if line == "" {
		return false
	}
	risk, _ := ClassifyCommandRisk(line)
	return risk == RiskHigh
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
