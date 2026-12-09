package acp

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	maxSavedPreviewMessages = 80
	maxSavedMessageChars    = 4000
)

// SessionPreviewMessage stores a compact transcript entry for local ACP history preview and fallback restore.
type SessionPreviewMessage struct {
	Role      string    `json:"role"` // "user" | "assistant" | "tool" | "thought"
	Title     string    `json:"title,omitempty"`
	Text      string    `json:"text,omitempty"`
	Timestamp time.Time `json:"timestamp,omitempty"`
}

// SessionRecord stores workspace+agent-scoped metadata and recent transcript messages
// for an external ACP session so History works across restarts even if an ACP adapter
// does not implement session/list or session/load.
type SessionRecord struct {
	SessionID    string                  `json:"sessionId"`
	AgentID      string                  `json:"agentId"`
	AgentName    string                  `json:"agentName,omitempty"`
	WorkspaceKey string                  `json:"workspaceKey,omitempty"`
	CWD          string                  `json:"cwd,omitempty"`
	Title        string                  `json:"title,omitempty"`
	Model        string                  `json:"model,omitempty"`
	Mode         string                  `json:"mode,omitempty"`
	TurnCount    int                     `json:"turnCount,omitempty"`
	Loadable     bool                    `json:"loadable,omitempty"`
	Remote       bool                    `json:"remote,omitempty"`
	CreatedAt    time.Time               `json:"createdAt,omitempty"`
	UpdatedAt    time.Time               `json:"updatedAt,omitempty"`
	Messages     []SessionPreviewMessage `json:"messages,omitempty"`
}

func workspaceHistorySlug(wsKey string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(wsKey)))
	return hex.EncodeToString(sum[:8])
}

func sanitizeHistoryComponent(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	out := strings.Trim(b.String(), ".")
	if out == "" || out == "." || out == ".." {
		return ""
	}
	if len(out) > 96 {
		sum := sha256.Sum256([]byte(s))
		out = out[:64] + "-" + hex.EncodeToString(sum[:6])
	}
	return out
}

func hashedHistoryComponent(raw, fallback string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		if fallback == "" {
			return ""
		}
		raw = fallback
	}
	sum := sha256.Sum256([]byte(raw))
	hash := hex.EncodeToString(sum[:12])
	prefix := sanitizeHistoryComponent(raw)
	if len(prefix) > 48 {
		prefix = prefix[:48]
	}
	if prefix == "" {
		return hash
	}
	return prefix + "-" + hash
}

func sessionRecordDir(baseDir, wsKey, agentID string) string {
	if baseDir == "" {
		return ""
	}
	return filepath.Join(baseDir, workspaceHistorySlug(wsKey), hashedHistoryComponent(agentID, "acp"))
}

func sessionRecordPath(baseDir, wsKey, agentID, sessionID string) string {
	dir := sessionRecordDir(baseDir, wsKey, agentID)
	sid := hashedHistoryComponent(sessionID, "")
	if dir == "" || sid == "" {
		return ""
	}
	return filepath.Join(dir, sid+".json")
}

// SaveSessionRecord atomically persists a local ACP session history record (0600).
func SaveSessionRecord(baseDir string, rec SessionRecord) error {
	if baseDir == "" || strings.TrimSpace(rec.SessionID) == "" || strings.TrimSpace(rec.AgentID) == "" {
		return nil
	}
	path := sessionRecordPath(baseDir, rec.WorkspaceKey, rec.AgentID, rec.SessionID)
	if path == "" {
		return errors.New("invalid acp session history path")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if len(rec.Messages) > maxSavedPreviewMessages {
		rec.Messages = append([]SessionPreviewMessage(nil), rec.Messages[len(rec.Messages)-maxSavedPreviewMessages:]...)
	}
	for i := range rec.Messages {
		if len(rec.Messages[i].Text) > maxSavedMessageChars {
			rec.Messages[i].Text = rec.Messages[i].Text[:maxSavedMessageChars] + "…"
		}
	}
	now := time.Now()
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = now
	}
	if rec.UpdatedAt.IsZero() {
		rec.UpdatedAt = now
	}
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".acp-sess-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return os.Rename(tmpName, path)
}

// LoadSessionRecord loads a single saved ACP session record if present.
func LoadSessionRecord(baseDir, wsKey, agentID, sessionID string) (SessionRecord, bool) {
	path := sessionRecordPath(baseDir, wsKey, agentID, sessionID)
	if path == "" {
		return SessionRecord{}, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return SessionRecord{}, false
	}
	var rec SessionRecord
	if err := json.Unmarshal(data, &rec); err != nil || rec.SessionID == "" {
		return SessionRecord{}, false
	}
	if rec.SessionID != sessionID {
		return SessionRecord{}, false
	}
	if agentID != "" && rec.AgentID != "" && rec.AgentID != agentID {
		return SessionRecord{}, false
	}
	return rec, true
}

// ListSessionRecords returns saved ACP sessions for (wsKey, agentID), newest first.
func ListSessionRecords(baseDir, wsKey, agentID string, limit int) ([]SessionRecord, error) {
	dir := sessionRecordDir(baseDir, wsKey, agentID)
	if dir == "" {
		return nil, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	out := make([]SessionRecord, 0, len(entries))
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, ent.Name()))
		if err != nil {
			continue
		}
		var rec SessionRecord
		if err := json.Unmarshal(data, &rec); err != nil || rec.SessionID == "" {
			continue
		}
		if agentID != "" && rec.AgentID != "" && rec.AgentID != agentID {
			continue
		}
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		return out[i].SessionID > out[j].SessionID
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// RenameSessionRecord updates the title of a saved ACP session record.
func RenameSessionRecord(baseDir, wsKey, agentID, sessionID, title string) error {
	rec, ok := LoadSessionRecord(baseDir, wsKey, agentID, sessionID)
	if !ok {
		rec = SessionRecord{
			SessionID:    sessionID,
			AgentID:      agentID,
			WorkspaceKey: wsKey,
			CreatedAt:    time.Now(),
		}
	}
	rec.Title = strings.TrimSpace(title)
	rec.UpdatedAt = time.Now()
	return SaveSessionRecord(baseDir, rec)
}

// DeleteSessionRecord removes a locally saved ACP session history record.
func DeleteSessionRecord(baseDir, wsKey, agentID, sessionID string) error {
	path := sessionRecordPath(baseDir, wsKey, agentID, sessionID)
	if path == "" {
		return nil
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// MergeRemoteSessions merges live ACP session/list entries with local records,
// keeping local transcript previews/titles while adding newly discovered remote sessions.
func MergeRemoteSessions(local []SessionRecord, remote []SessionInfo, agentID, agentName, wsKey string, loadable bool) []SessionRecord {
	byID := make(map[string]SessionRecord, len(local)+len(remote))
	for _, rec := range local {
		rec.Loadable = rec.Loadable || loadable
		byID[rec.SessionID] = rec
	}
	for _, info := range remote {
		sid := strings.TrimSpace(info.SessionID)
		if sid == "" {
			continue
		}
		ts := parseACPTime(info.UpdatedAt)
		if existing, ok := byID[sid]; ok {
			existing.Remote = true
			existing.Loadable = existing.Loadable || loadable
			if existing.Title == "" && info.Title != "" {
				existing.Title = strings.TrimSpace(info.Title)
			}
			if !ts.IsZero() && ts.After(existing.UpdatedAt) {
				existing.UpdatedAt = ts
			}
			if existing.CWD == "" && info.CWD != "" {
				existing.CWD = info.CWD
			}
			byID[sid] = existing
			continue
		}
		title := strings.TrimSpace(info.Title)
		if title == "" {
			title = "Session " + sid
			if len(sid) > 10 {
				title = "Session " + sid[:8]
			}
		}
		byID[sid] = SessionRecord{
			SessionID:    sid,
			AgentID:      agentID,
			AgentName:    agentName,
			WorkspaceKey: wsKey,
			CWD:          info.CWD,
			Title:        title,
			Loadable:     loadable,
			Remote:       true,
			UpdatedAt:    ts,
		}
	}
	out := make([]SessionRecord, 0, len(byID))
	for _, rec := range byID {
		if rec.Title == "" {
			if len(rec.SessionID) > 10 {
				rec.Title = "Session " + rec.SessionID[:8]
			} else {
				rec.Title = "Session " + rec.SessionID
			}
		}
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].UpdatedAt.After(out[j].UpdatedAt)
		}
		return out[i].SessionID > out[j].SessionID
	})
	return out
}

func parseACPTime(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05"} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t
		}
	}
	return time.Time{}
}
