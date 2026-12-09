package harness

import (
	"bufio"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"sunbook/internal/agent/llm"
)

// SessionNodeKind classifies nodes stored in the append-only session tree.
type SessionNodeKind string

const (
	NodeMeta       SessionNodeKind = "meta"
	NodeMessage    SessionNodeKind = "message"
	NodeCompaction SessionNodeKind = "compaction"
	NodeCheckpoint SessionNodeKind = "checkpoint"
)

// SessionNode is one immutable record in the workspace session tree (inspired by Pi).
// Branching is represented via ParentID so /fork and /rewind never destroy prior work.
type SessionNode struct {
	ID            string          `json:"id"`
	ParentID      string          `json:"parentId,omitempty"`
	Kind          SessionNodeKind `json:"kind"`
	Timestamp     time.Time       `json:"timestamp"`
	Mode          string          `json:"mode,omitempty"`
	Provider      string          `json:"provider,omitempty"`
	Model         string          `json:"model,omitempty"`
	Message       *llm.Message    `json:"message,omitempty"`
	Summary       string          `json:"summary,omitempty"`
	PreservedTail []llm.Message   `json:"preservedTail,omitempty"`
	CheckpointID  string          `json:"checkpointId,omitempty"`
	Label         string          `json:"label,omitempty"`
	Usage         *llm.Usage      `json:"usage,omitempty"`
}

// SessionSummary summarizes a saved session on disk for History browsing.
type SessionSummary struct {
	SessionID      string
	Title          string
	CustomTitle    bool
	CreatedAt      time.Time
	UpdatedAt      time.Time
	NodeCount      int
	MessageCount   int
	TurnCount      int
	LeafID         string
	Provider       string
	Model          string
	Mode           string
	TotalCostUSD   float64
	PreviewSnippet string
}

// SessionPreviewEntry is one concise transcript item displayed in the History preview pane.
type SessionPreviewEntry struct {
	Role      string // "user" | "assistant" | "thinking" | "tool" | "compaction" | "checkpoint"
	Title     string
	Text      string
	Timestamp time.Time
	IsError   bool
}

// SessionStore persists append-only JSONL branching session trees per workspace.
type SessionStore struct {
	mu        sync.Mutex
	dir       string
	sessionID string
	path      string
	nodes     []SessionNode
	byID      map[string]int
	leafID    string
}

// ErrInvalidSessionID is returned when a session ID could escape its storage
// directory or otherwise fails the strict identifier format.
var ErrInvalidSessionID = errors.New("invalid session id (expected 1-64 chars of [A-Za-z0-9_-])")

var sessionIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// ValidSessionID reports whether id is safe to embed in file system paths.
func ValidSessionID(id string) bool {
	return sessionIDPattern.MatchString(id)
}

func defaultSessionBaseDir(baseDir string) string {
	if baseDir != "" {
		return baseDir
	}
	ucd, err := os.UserConfigDir()
	if err != nil || ucd == "" {
		ucd = os.TempDir()
	}
	return filepath.Join(ucd, "SunBook", "agent-sessions")
}

// SessionExists reports whether a persisted session file exists for sessionID.
func SessionExists(baseDir, workspaceKey, sessionID string) (bool, error) {
	if !ValidSessionID(sessionID) {
		return false, ErrInvalidSessionID
	}
	p := filepath.Join(defaultSessionBaseDir(baseDir), hashShort(workspaceKey), sessionID+".jsonl")
	st, err := os.Stat(p)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return st.Mode().IsRegular(), nil
}

// OpenSessionStore initializes or loads a session JSONL file under baseDir.
func OpenSessionStore(baseDir, workspaceKey, sessionID string) (*SessionStore, error) {
	if strings.TrimSpace(sessionID) == "" {
		sessionID = newSessionID()
	} else if !ValidSessionID(sessionID) {
		return nil, ErrInvalidSessionID
	}
	baseDir = defaultSessionBaseDir(baseDir)
	wsHash := hashShort(workspaceKey)
	dir := filepath.Join(baseDir, wsHash)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, fmt.Errorf("create session dir: %w", err)
	}
	s := &SessionStore{
		dir:       dir,
		sessionID: sessionID,
		path:      filepath.Join(dir, sessionID+".jsonl"),
		byID:      make(map[string]int),
	}
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *SessionStore) SessionID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessionID
}

func (s *SessionStore) Path() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.path
}

func (s *SessionStore) LeafID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.leafID
}

// HasNode reports whether nodeID exists in the tree ("" denotes the empty root).
func (s *SessionStore) HasNode(nodeID string) bool {
	if nodeID == "" {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.byID[nodeID]
	return ok
}

func (s *SessionStore) SetLeaf(nodeID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if nodeID == "" {
		s.leafID = ""
		return true
	}
	if _, ok := s.byID[nodeID]; !ok {
		return false
	}
	s.leafID = nodeID
	return true
}

func (s *SessionStore) Append(node SessionNode) (SessionNode, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if node.ID == "" {
		node.ID = fmt.Sprintf("n%d-%s", len(s.nodes)+1, randomHex(3))
	}
	if node.ParentID == "" && s.leafID != "" {
		node.ParentID = s.leafID
	}
	if node.Timestamp.IsZero() {
		node.Timestamp = time.Now().UTC()
	}
	raw, err := json.Marshal(node)
	if err != nil {
		return node, err
	}
	f, err := os.OpenFile(s.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return node, err
	}
	_, werr := f.Write(append(raw, '\n'))
	cerr := f.Close()
	if werr != nil {
		return node, werr
	}
	if cerr != nil {
		return node, cerr
	}
	s.byID[node.ID] = len(s.nodes)
	s.nodes = append(s.nodes, node)
	s.leafID = node.ID
	return node, nil
}

func (s *SessionStore) Nodes() []SessionNode {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]SessionNode(nil), s.nodes...)
}

// ActiveLineageNodes returns the active branch from the latest Compaction node
// (inclusive) or root through leafID in chronological order, preserving timestamps,
// usage, checkpoints, and tool calls for faithful UI replay and preview.
func (s *SessionStore) ActiveLineageNodes() []SessionNode {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.leafID == "" {
		return nil
	}
	var chain []SessionNode
	cur := s.leafID
	visited := make(map[string]bool)
	for cur != "" && !visited[cur] {
		visited[cur] = true
		idx, ok := s.byID[cur]
		if !ok {
			break
		}
		n := s.nodes[idx]
		if n.Message != nil {
			cloned := cloneMessage(*n.Message)
			n.Message = &cloned
		}
		if len(n.PreservedTail) > 0 {
			clonedTail := make([]llm.Message, len(n.PreservedTail))
			for i, tm := range n.PreservedTail {
				clonedTail[i] = cloneMessage(tm)
			}
			n.PreservedTail = clonedTail
		}
		if n.Usage != nil {
			uCopy := *n.Usage
			n.Usage = &uCopy
		}
		chain = append(chain, n)
		if n.Kind == NodeCompaction {
			break
		}
		cur = n.ParentID
	}
	for i, j := 0, len(chain)-1; i < j; i, j = i+1, j-1 {
		chain[i], chain[j] = chain[j], chain[i]
	}
	return chain
}

// ActiveMessages reconstructs the active branch from the latest Compaction node
// (or root) through leafID into normalized llm.Message slices ready for inference.
func (s *SessionStore) ActiveMessages() []llm.Message {
	chain := s.ActiveLineageNodes()
	if len(chain) == 0 {
		return nil
	}
	out := make([]llm.Message, 0, len(chain))
	for _, n := range chain {
		switch n.Kind {
		case NodeCompaction:
			if strings.TrimSpace(n.Summary) != "" {
				out = append(out, llm.Message{
					Role: llm.RoleUser,
					Parts: []llm.ContentPart{{
						Type: "text",
						Text: "[Compacted Session Context Handoff]\n" + n.Summary,
					}},
				})
			}
			for _, tm := range n.PreservedTail {
				out = append(out, cloneMessage(tm))
			}
		case NodeMessage:
			if n.Message != nil {
				out = append(out, cloneMessage(*n.Message))
			}
		}
	}
	return out
}

// Fork creates a new session file seeded with the active lineage up to fromNodeID
// (defaulting to current leaf), allowing safe parallel exploration.
func (s *SessionStore) Fork(baseDir, workspaceKey, fromNodeID string) (*SessionStore, error) {
	s.mu.Lock()
	target := fromNodeID
	if target == "" {
		target = s.leafID
	}
	var chain []SessionNode
	cur := target
	seen := map[string]bool{}
	for cur != "" && !seen[cur] {
		seen[cur] = true
		idx, ok := s.byID[cur]
		if !ok {
			break
		}
		chain = append(chain, s.nodes[idx])
		cur = s.nodes[idx].ParentID
	}
	s.mu.Unlock()

	for i, j := 0, len(chain)-1; i < j; i, j = i+1, j-1 {
		chain[i], chain[j] = chain[j], chain[i]
	}
	child, err := OpenSessionStore(baseDir, workspaceKey, "")
	if err != nil {
		return nil, err
	}
	if len(chain) == 0 {
		if _, err := child.Append(SessionNode{
			Kind:  NodeMeta,
			Label: "Forked from " + s.SessionID(),
		}); err != nil {
			return nil, err
		}
		return child, nil
	}
	for _, n := range chain {
		n.ParentID = child.LeafID()
		if _, err := child.Append(n); err != nil {
			return nil, err
		}
	}
	return child, nil
}

const sessionTitleMetaPrefix = "title:"

// RenameSession appends a NodeMeta title override to an existing session JSONL file.
func RenameSession(baseDir, workspaceKey, sessionID, title string) error {
	title = strings.TrimSpace(strings.ReplaceAll(title, "\n", " "))
	if title == "" {
		return errors.New("session title cannot be empty")
	}
	if len(title) > 120 {
		title = title[:120]
	}
	exists, err := SessionExists(baseDir, workspaceKey, sessionID)
	if err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("session %q does not exist", sessionID)
	}
	st, err := OpenSessionStore(baseDir, workspaceKey, sessionID)
	if err != nil {
		return err
	}
	_, err = st.Append(SessionNode{
		Kind:  NodeMeta,
		Label: sessionTitleMetaPrefix + title,
	})
	return err
}

// DeleteSession removes a persisted session file and its scoped checkpoint index.
func DeleteSession(baseDir, workspaceKey, sessionID, checkpointDir string) error {
	if !ValidSessionID(sessionID) {
		return ErrInvalidSessionID
	}
	wsHash := hashShort(workspaceKey)
	cpIndexPath := checkpointSessionIndexPath(checkpointDir, workspaceKey, sessionID)
	if err := os.Remove(cpIndexPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove session checkpoint index: %w", err)
	}
	sessPath := filepath.Join(defaultSessionBaseDir(baseDir), wsHash, sessionID+".jsonl")
	if err := os.Remove(sessPath); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func summarizeSessionNodes(sid, leafID string, nodes []SessionNode) SessionSummary {
	sum := SessionSummary{
		SessionID: sid,
		NodeCount: len(nodes),
		LeafID:    leafID,
		CreatedAt: nodes[0].Timestamp,
		UpdatedAt: nodes[len(nodes)-1].Timestamp,
	}
	var totalCostNano int64
	var firstUserTitle string
	for _, n := range nodes {
		if n.Provider != "" {
			sum.Provider = n.Provider
		}
		if n.Model != "" {
			sum.Model = n.Model
		}
		if n.Mode != "" {
			sum.Mode = n.Mode
		}
		if n.Usage != nil {
			totalCostNano += n.Usage.EstimatedCostNano
		}
		if n.Kind == NodeMeta && strings.HasPrefix(n.Label, sessionTitleMetaPrefix) {
			if custom := strings.TrimSpace(strings.TrimPrefix(n.Label, sessionTitleMetaPrefix)); custom != "" {
				sum.Title = custom
				sum.CustomTitle = true
			}
		}
		if n.Kind == NodeMessage && n.Message != nil {
			sum.MessageCount++
			if n.Message.Role == llm.RoleUser {
				sum.TurnCount++
				for i := len(n.Message.Parts) - 1; i >= 0; i-- {
					p := n.Message.Parts[i]
					if p.Type == "text" && strings.TrimSpace(p.Text) != "" {
						line, _, _ := strings.Cut(strings.TrimSpace(p.Text), "\n")
						if len(line) > 72 {
							line = line[:72] + "…"
						}
						if firstUserTitle == "" {
							firstUserTitle = line
						}
						sum.PreviewSnippet = line
						break
					}
				}
			} else if n.Message.Role == llm.RoleAssistant {
				for _, p := range n.Message.Parts {
					if p.Type == "text" && strings.TrimSpace(p.Text) != "" {
						line, _, _ := strings.Cut(strings.TrimSpace(p.Text), "\n")
						if len(line) > 96 {
							line = line[:96] + "…"
						}
						sum.PreviewSnippet = line
						break
					}
				}
			}
		}
	}
	sum.TotalCostUSD = float64(totalCostNano) / 1e9
	if sum.Title == "" {
		sum.Title = firstUserTitle
	}
	if sum.Title == "" {
		sum.Title = "Session " + sid[:min(8, len(sid))]
	}
	return sum
}

// LoadSessionPreview returns summary metadata and bounded transcript entries for History preview UI.
func LoadSessionPreview(baseDir, workspaceKey, sessionID string, maxEntries int) (SessionSummary, []SessionPreviewEntry, error) {
	if maxEntries <= 0 {
		maxEntries = 32
	}
	st, err := OpenSessionStore(baseDir, workspaceKey, sessionID)
	if err != nil {
		return SessionSummary{}, nil, err
	}
	allNodes := st.Nodes()
	if len(allNodes) == 0 {
		return SessionSummary{SessionID: sessionID, Title: "Empty session"}, nil, nil
	}
	sum := summarizeSessionNodes(sessionID, st.LeafID(), allNodes)
	lineage := st.ActiveLineageNodes()
	var entries []SessionPreviewEntry
	for _, n := range lineage {
		switch n.Kind {
		case NodeCompaction:
			entries = append(entries, SessionPreviewEntry{
				Role:      "compaction",
				Title:     "Context Compacted",
				Text:      truncatePreview(n.Summary, 220),
				Timestamp: n.Timestamp,
			})
		case NodeCheckpoint:
			entries = append(entries, SessionPreviewEntry{
				Role:      "checkpoint",
				Title:     "Checkpoint " + n.CheckpointID,
				Text:      n.Label,
				Timestamp: n.Timestamp,
			})
		case NodeMessage:
			if n.Message == nil {
				continue
			}
			switch n.Message.Role {
			case llm.RoleUser:
				// Last text part is the actual user prompt (earlier parts may be injected context).
				prompt := ""
				for i := len(n.Message.Parts) - 1; i >= 0; i-- {
					if n.Message.Parts[i].Type == "text" && strings.TrimSpace(n.Message.Parts[i].Text) != "" {
						prompt = n.Message.Parts[i].Text
						break
					}
				}
				if prompt != "" {
					entries = append(entries, SessionPreviewEntry{
						Role:      "user",
						Title:     "You",
						Text:      truncatePreview(prompt, 320),
						Timestamp: n.Timestamp,
					})
				}
			case llm.RoleAssistant:
				var thinkChars int
				var toolNames []string
				var textBuf strings.Builder
				for _, p := range n.Message.Parts {
					switch p.Type {
					case "thinking":
						thinkChars += len(strings.TrimSpace(p.Text))
					case "redacted_thinking":
						thinkChars += 1
					case "tool_use":
						if p.ToolName != "" {
							toolNames = append(toolNames, p.ToolName)
						}
					case "text":
						textBuf.WriteString(p.Text)
					}
				}
				if thinkChars > 0 {
					entries = append(entries, SessionPreviewEntry{
						Role:      "thinking",
						Title:     "Thinking",
						Text:      fmt.Sprintf("%d chars of reasoning", thinkChars),
						Timestamp: n.Timestamp,
					})
				}
				if len(toolNames) > 0 {
					entries = append(entries, SessionPreviewEntry{
						Role:      "tool",
						Title:     fmt.Sprintf("Tools (%d)", len(toolNames)),
						Text:      strings.Join(toolNames, ", "),
						Timestamp: n.Timestamp,
					})
				}
				if s := strings.TrimSpace(textBuf.String()); s != "" {
					entries = append(entries, SessionPreviewEntry{
						Role:      "assistant",
						Title:     "Assistant",
						Text:      truncatePreview(s, 360),
						Timestamp: n.Timestamp,
					})
				}
			}
		}
	}
	if len(entries) > maxEntries {
		entries = entries[len(entries)-maxEntries:]
	}
	return sum, entries, nil
}

func truncatePreview(s string, maxChars int) string {
	s = strings.TrimSpace(s)
	if len(s) <= maxChars {
		return s
	}
	cut := maxChars
	for cut > 0 && (s[cut]&0xc0) == 0x80 {
		cut--
	}
	return strings.TrimSpace(s[:cut]) + "…"
}

// ListWorkspaceSessions scans saved JSONL sessions for workspaceKey sorted newest-first.
func ListWorkspaceSessions(baseDir, workspaceKey string, limit int) ([]SessionSummary, error) {
	baseDir = defaultSessionBaseDir(baseDir)
	dir := filepath.Join(baseDir, hashShort(workspaceKey))
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []SessionSummary
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		sid := strings.TrimSuffix(e.Name(), ".jsonl")
		if !ValidSessionID(sid) {
			continue
		}
		st, err := OpenSessionStore(baseDir, workspaceKey, sid)
		if err != nil {
			continue
		}
		nodes := st.Nodes()
		if len(nodes) == 0 {
			continue
		}
		out = append(out, summarizeSessionNodes(sid, st.LeafID(), nodes))
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].UpdatedAt.After(out[j].UpdatedAt)
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *SessionStore) load() error {
	f, err := os.Open(s.path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 8*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var n SessionNode
		if json.Unmarshal([]byte(line), &n) != nil || n.ID == "" {
			continue
		}
		s.byID[n.ID] = len(s.nodes)
		s.nodes = append(s.nodes, n)
		s.leafID = n.ID
	}
	return sc.Err()
}

func cloneMessage(m llm.Message) llm.Message {
	parts := make([]llm.ContentPart, len(m.Parts))
	for i, p := range m.Parts {
		parts[i] = p
		if len(p.Input) > 0 {
			parts[i].Input = append(json.RawMessage(nil), p.Input...)
		}
	}
	return llm.Message{Role: m.Role, Parts: parts}
}

func newSessionID() string {
	return time.Now().UTC().Format("20060102-150405") + "-" + randomHex(4)
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func hashShort(s string) string {
	sum := sha256.Sum256([]byte(filepath.Clean(s)))
	return hex.EncodeToString(sum[:8])
}
