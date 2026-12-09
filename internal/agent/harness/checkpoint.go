package harness

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"sunbook/internal/agent"
)

// FileBaseline captures a file's state right before a turn modifies it.
type FileBaseline struct {
	AbsPath  string `json:"absPath"`
	Existed  bool   `json:"existed"`
	BlobHash string `json:"blobHash,omitempty"`
}

// Checkpoint records the exact pre-turn workspace file baselines and session
// tree node pointer so /rewind can atomically restore both files and context
// without polluting user Git history or stashes.
type Checkpoint struct {
	ID           string                  `json:"id"`
	SessionID    string                  `json:"sessionId,omitempty"`
	TurnID       string                  `json:"turnId"`
	Label        string                  `json:"label"`
	BeforeNodeID string                  `json:"beforeNodeId,omitempty"`
	CreatedAt    time.Time               `json:"createdAt"`
	Files        map[string]FileBaseline `json:"files"`
}

// CheckpointStore manages content-addressed file blobs (shared per workspace)
// and turn checkpoints scoped to a single session (one index file per session),
// so concurrent sessions in the same workspace never see or clobber each
// other's checkpoints.
type CheckpointStore struct {
	mu          sync.Mutex
	rootDir     string
	blobsDir    string
	indexPath   string
	sessionID   string
	checkpoints []Checkpoint
	active      *Checkpoint
}

func defaultCheckpointBaseDir(baseDir string) string {
	if baseDir != "" {
		return baseDir
	}
	ucd, err := os.UserCacheDir()
	if err != nil || ucd == "" {
		ucd = os.TempDir()
	}
	return filepath.Join(ucd, "SunBook", "agent-checkpoints")
}

func checkpointSessionIndexPath(baseDir, workspaceKey, sessionID string) string {
	rootDir := filepath.Join(defaultCheckpointBaseDir(baseDir), hashShort(workspaceKey))
	return filepath.Join(rootDir, "sessions", sessionID+".json")
}

func NewCheckpointStore(baseDir, workspaceKey, sessionID string) (*CheckpointStore, error) {
	if !ValidSessionID(sessionID) {
		return nil, ErrInvalidSessionID
	}
	baseDir = defaultCheckpointBaseDir(baseDir)
	rootDir := filepath.Join(baseDir, hashShort(workspaceKey))
	blobsDir := filepath.Join(rootDir, "blobs")
	sessDir := filepath.Join(rootDir, "sessions")
	for _, d := range []string{blobsDir, sessDir} {
		if err := os.MkdirAll(d, 0700); err != nil {
			return nil, fmt.Errorf("create checkpoint dir: %w", err)
		}
	}
	cs := &CheckpointStore{
		rootDir:   rootDir,
		blobsDir:  blobsDir,
		indexPath: checkpointSessionIndexPath(baseDir, workspaceKey, sessionID),
		sessionID: sessionID,
	}
	_ = cs.loadIndex()
	return cs, nil
}

// BeginTurn prepares a lazy turn checkpoint; it is persisted only if at least
// one file write is recorded during the turn.
func (c *CheckpointStore) BeginTurn(turnID, label, beforeNodeID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.active = &Checkpoint{
		ID:           fmt.Sprintf("cp-%d-%s", len(c.checkpoints)+1, randomHex(3)),
		SessionID:    c.sessionID,
		TurnID:       turnID,
		Label:        strings.TrimSpace(label),
		BeforeNodeID: beforeNodeID,
		CreatedAt:    time.Now().UTC(),
		Files:        make(map[string]FileBaseline),
	}
}

// RecordBeforeWrite captures absPath's pre-turn content once per turn.
func (c *CheckpointStore) RecordBeforeWrite(ctx context.Context, host agent.HostEnv, absPath string) error {
	c.mu.Lock()
	active := c.active
	if active == nil {
		c.mu.Unlock()
		return nil
	}
	if _, already := active.Files[absPath]; already {
		c.mu.Unlock()
		return nil
	}
	c.mu.Unlock()

	content, _, err := host.ReadWorkspaceText(ctx, absPath)
	fb := FileBaseline{AbsPath: absPath}
	if err == nil {
		fb.Existed = true
		hash, werr := c.writeBlob([]byte(content))
		if werr != nil {
			return werr
		}
		fb.BlobHash = hash
	} else if !errors.Is(err, os.ErrNotExist) {
		// Check whether the file actually exists on backend before treating as brand new.
		if _, serr := host.Backend().Stat(ctx, absPath); serr == nil {
			return err
		}
	}

	c.mu.Lock()
	if c.active == active {
		if _, already := c.active.Files[absPath]; !already {
			c.active.Files[absPath] = fb
		}
	}
	c.mu.Unlock()
	return nil
}

// CommitTurn finalizes the active checkpoint if any file was modified.
func (c *CheckpointStore) CommitTurn() (*Checkpoint, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	active := c.active
	c.active = nil
	if active == nil || len(active.Files) == 0 {
		return nil, nil
	}
	c.checkpoints = append(c.checkpoints, *active)
	// Keep at most 64 checkpoints in the rolling index.
	if len(c.checkpoints) > 64 {
		c.checkpoints = c.checkpoints[len(c.checkpoints)-64:]
	}
	if err := c.saveIndexLocked(); err != nil {
		return active, err
	}
	cp := *active
	return &cp, nil
}

// List returns this session's checkpoints newest-first.
func (c *CheckpointStore) List() []Checkpoint {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]Checkpoint, 0, len(c.checkpoints))
	for i := len(c.checkpoints) - 1; i >= 0; i-- {
		if c.checkpoints[i].SessionID == c.sessionID {
			out = append(out, c.checkpoints[i])
		}
	}
	return out
}

type rewindOp struct {
	origPath string
	resolved string
	existed  bool
	blob     []byte
}

// Rewind restores all files modified in checkpointID and any subsequent
// checkpoints back to their earliest captured pre-edit baselines, returning
// the target BeforeNodeID and list of restored paths.
//
// Everything is validated before any file is touched: the workspace must be
// writable, nodeExists must accept the target conversation node, every path
// must resolve inside the workspace via PathGuard.ResolveWrite, and every
// referenced blob must be readable.
func (c *CheckpointStore) Rewind(ctx context.Context, host agent.HostEnv, checkpointID, agentName string, nodeExists func(string) bool) (beforeNodeID string, restored []string, err error) {
	if host.ReadOnly() {
		return "", nil, errors.New("cannot rewind in a read-only workspace")
	}
	c.mu.Lock()
	targetIdx := -1
	if checkpointID == "" {
		for i := len(c.checkpoints) - 1; i >= 0; i-- {
			if c.checkpoints[i].SessionID == c.sessionID {
				targetIdx = i
				break
			}
		}
	} else {
		for i := range c.checkpoints {
			if c.checkpoints[i].ID == checkpointID && c.checkpoints[i].SessionID == c.sessionID {
				targetIdx = i
				break
			}
		}
	}
	if targetIdx < 0 {
		c.mu.Unlock()
		return "", nil, fmt.Errorf("checkpoint %q not found in this session", checkpointID)
	}
	target := c.checkpoints[targetIdx]
	beforeNodeID = target.BeforeNodeID
	// Earliest baseline across [targetIdx .. end] wins for each path.
	toRestore := make(map[string]FileBaseline)
	var order []string
	for i := targetIdx; i < len(c.checkpoints); i++ {
		if c.checkpoints[i].SessionID != c.sessionID {
			continue
		}
		for p, fb := range c.checkpoints[i].Files {
			if _, exists := toRestore[p]; !exists {
				toRestore[p] = fb
				order = append(order, p)
			}
		}
	}
	c.mu.Unlock()

	if nodeExists != nil && !nodeExists(beforeNodeID) {
		return "", nil, fmt.Errorf("checkpoint %s references conversation node %q which is not present in the current session", target.ID, beforeNodeID)
	}

	// Phase 1: validate every path and blob before mutating anything.
	guard := host.PathGuard()
	root := host.WorkspaceRoot()
	ops := make([]rewindOp, 0, len(order))
	for _, absPath := range order {
		fb := toRestore[absPath]
		resolved, rerr := guard.ResolveWrite(ctx, root, absPath)
		if rerr != nil {
			return "", nil, fmt.Errorf("refusing to rewind %s: %w", absPath, rerr)
		}
		op := rewindOp{origPath: absPath, resolved: resolved, existed: fb.Existed}
		if fb.Existed {
			blob, berr := c.readBlob(fb.BlobHash)
			if berr != nil {
				return "", nil, fmt.Errorf("read checkpoint blob for %s: %w", absPath, berr)
			}
			op.blob = blob
		}
		ops = append(ops, op)
	}

	// Phase 2: apply.
	for _, op := range ops {
		if op.existed {
			if _, werr := host.WriteWorkspaceText(ctx, op.resolved, string(op.blob), agentName+" (rewind)"); werr != nil {
				return "", restored, fmt.Errorf("restore %s: %w", op.origPath, werr)
			}
		} else {
			if rerr := host.Backend().Remove(ctx, op.resolved, nil); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
				return "", restored, fmt.Errorf("remove newly created %s: %w", op.origPath, rerr)
			}
		}
		restored = append(restored, op.origPath)
	}

	c.mu.Lock()
	// Drop the target and every later checkpoint (all belong to this session's index).
	for i := range c.checkpoints {
		if c.checkpoints[i].ID == target.ID {
			c.checkpoints = c.checkpoints[:i]
			break
		}
	}
	serr := c.saveIndexLocked()
	c.mu.Unlock()
	if serr != nil {
		return beforeNodeID, restored, fmt.Errorf("files restored but checkpoint index update failed: %w", serr)
	}
	return beforeNodeID, restored, nil
}

func (c *CheckpointStore) writeBlob(data []byte) (string, error) {
	sum := sha256.Sum256(data)
	hash := hex.EncodeToString(sum[:])
	dst := filepath.Join(c.blobsDir, hash)
	if _, err := os.Stat(dst); err == nil {
		return hash, nil
	}
	tmp, err := os.CreateTemp(c.blobsDir, ".blob-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	_ = tmp.Chmod(0600)
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(tmp.Name(), dst); err != nil {
		return "", err
	}
	return hash, nil
}

func (c *CheckpointStore) readBlob(hash string) ([]byte, error) {
	if len(hash) != 64 {
		return nil, fmt.Errorf("invalid blob hash %q", hash)
	}
	if _, err := hex.DecodeString(hash); err != nil {
		return nil, fmt.Errorf("invalid blob hash %q", hash)
	}
	data, err := os.ReadFile(filepath.Join(c.blobsDir, hash))
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != hash {
		return nil, fmt.Errorf("checkpoint blob %s is corrupted", hash)
	}
	return data, nil
}

func (c *CheckpointStore) loadIndex() error {
	data, err := os.ReadFile(c.indexPath)
	if err != nil {
		return err
	}
	var list []Checkpoint
	if err := json.Unmarshal(data, &list); err != nil {
		return err
	}
	kept := list[:0]
	for _, cp := range list {
		if cp.SessionID == c.sessionID {
			kept = append(kept, cp)
		}
	}
	c.checkpoints = kept
	return nil
}

func (c *CheckpointStore) saveIndexLocked() error {
	data, err := json.MarshalIndent(c.checkpoints, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(c.indexPath), ".cp-index-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_ = tmp.Chmod(0600)
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), c.indexPath)
}
