package harness

import (
	"bufio"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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
	ID           string          `json:"id"`
	ParentID     string          `json:"parentId,omitempty"`
	Kind         SessionNodeKind `json:"kind"`
	Timestamp    time.Time       `json:"timestamp"`
	Mode         string          `json:"mode,omitempty"`
	Provider     string          `json:"provider,omitempty"`
	Model        string          `json:"model,omitempty"`
	Message      *llm.Message    `json:"message,omitempty"`
	Summary      string          `json:"summary,omitempty"`
	CheckpointID string          `json:"checkpointId,omitempty"`
	Label        string          `json:"label,omitempty"`
	Usage        *llm.Usage      `json:"usage,omitempty"`
}

// SessionSummary summarizes a saved session on disk for /sessions selection.
type SessionSummary struct {
	SessionID string
	Title     string
	UpdatedAt time.Time
	NodeCount int
	LeafID    string
	Model     string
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

// OpenSessionStore initializes or loads a session JSONL file under baseDir.
func OpenSessionStore(baseDir, workspaceKey, sessionID string) (*SessionStore, error) {
	if baseDir == "" {
		ucd, err := os.UserConfigDir()
		if err != nil || ucd == "" {
			ucd = os.TempDir()
		}
		baseDir = filepath.Join(ucd, "SunBook", "agent-sessions")
	}
	wsHash := hashShort(workspaceKey)
	dir := filepath.Join(baseDir, wsHash)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, fmt.Errorf("create session dir: %w", err)
	}
	if strings.TrimSpace(sessionID) == "" {
		sessionID = newSessionID()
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

// ActiveMessages reconstructs the active branch from the latest Compaction node
// (or root) through leafID into normalized llm.Message slices ready for inference.
func (s *SessionStore) ActiveMessages() []llm.Message {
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
		chain = append(chain, n)
		if n.Kind == NodeCompaction {
			break
		}
		cur = n.ParentID
	}
	// Reverse root/compaction -> leaf.
	for i, j := 0, len(chain)-1; i < j; i, j = i+1, j-1 {
		chain[i], chain[j] = chain[j], chain[i]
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

// ListWorkspaceSessions scans saved JSONL sessions for workspaceKey sorted newest-first.
func ListWorkspaceSessions(baseDir, workspaceKey string, limit int) ([]SessionSummary, error) {
	if baseDir == "" {
		ucd, err := os.UserConfigDir()
		if err != nil || ucd == "" {
			ucd = os.TempDir()
		}
		baseDir = filepath.Join(ucd, "SunBook", "agent-sessions")
	}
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
		st, err := OpenSessionStore(baseDir, workspaceKey, sid)
		if err != nil {
			continue
		}
		nodes := st.Nodes()
		if len(nodes) == 0 {
			continue
		}
		sum := SessionSummary{
			SessionID: sid,
			NodeCount: len(nodes),
			LeafID:    st.LeafID(),
			UpdatedAt: nodes[len(nodes)-1].Timestamp,
		}
		for _, n := range nodes {
			if n.Model != "" {
				sum.Model = n.Model
			}
			if sum.Title == "" && n.Kind == NodeMessage && n.Message != nil && n.Message.Role == llm.RoleUser {
				for _, p := range n.Message.Parts {
					if p.Type == "text" && strings.TrimSpace(p.Text) != "" {
						line, _, _ := strings.Cut(strings.TrimSpace(p.Text), "\n")
						if len(line) > 72 {
							line = line[:72] + "…"
						}
						sum.Title = line
						break
					}
				}
			}
		}
		if sum.Title == "" {
			sum.Title = "Session " + sid[:min(8, len(sid))]
		}
		out = append(out, sum)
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
