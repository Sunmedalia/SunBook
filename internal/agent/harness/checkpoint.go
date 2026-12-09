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
	TurnID       string                  `json:"turnId"`
	Label        string                  `json:"label"`
	BeforeNodeID string                  `json:"beforeNodeId,omitempty"`
	CreatedAt    time.Time               `json:"createdAt"`
	Files        map[string]FileBaseline `json:"files"`
}

// CheckpointStore manages content-addressed file blobs and turn checkpoints.
type CheckpointStore struct {
	mu          sync.Mutex
	rootDir     string
	blobsDir    string
	indexPath   string
	checkpoints []Checkpoint
	active      *Checkpoint
}

func NewCheckpointStore(baseDir, workspaceKey string) (*CheckpointStore, error) {
	if baseDir == "" {
		ucd, err := os.UserCacheDir()
		if err != nil || ucd == "" {
			ucd = os.TempDir()
		}
		baseDir = filepath.Join(ucd, "SunBook", "agent-checkpoints")
	}
	rootDir := filepath.Join(baseDir, hashShort(workspaceKey))
	blobsDir := filepath.Join(rootDir, "blobs")
	if err := os.MkdirAll(blobsDir, 0700); err != nil {
		return nil, fmt.Errorf("create checkpoint dir: %w", err)
	}
	cs := &CheckpointStore{
		rootDir:   rootDir,
		blobsDir:  blobsDir,
		indexPath: filepath.Join(rootDir, "checkpoints.json"),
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

// List returns checkpoints newest-first.
func (c *CheckpointStore) List() []Checkpoint {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]Checkpoint, len(c.checkpoints))
	for i := range c.checkpoints {
		out[len(c.checkpoints)-1-i] = c.checkpoints[i]
	}
	return out
}

// Rewind restores all files modified in checkpointID and any subsequent
// checkpoints back to their earliest captured pre-edit baselines, returning
// the target BeforeNodeID and list of restored paths.
func (c *CheckpointStore) Rewind(ctx context.Context, host agent.HostEnv, checkpointID, agentName string) (beforeNodeID string, restored []string, err error) {
	c.mu.Lock()
	targetIdx := -1
	if checkpointID == "" && len(c.checkpoints) > 0 {
		targetIdx = len(c.checkpoints) - 1
	} else {
		for i := range c.checkpoints {
			if c.checkpoints[i].ID == checkpointID {
				targetIdx = i
				break
			}
		}
	}
	if targetIdx < 0 {
		c.mu.Unlock()
		return "", nil, fmt.Errorf("checkpoint %q not found", checkpointID)
	}
	beforeNodeID = c.checkpoints[targetIdx].BeforeNodeID
	// Earliest baseline across [targetIdx .. end] wins for each path.
	toRestore := make(map[string]FileBaseline)
	for i := targetIdx; i < len(c.checkpoints); i++ {
		for p, fb := range c.checkpoints[i].Files {
			if _, exists := toRestore[p]; !exists {
				toRestore[p] = fb
			}
		}
	}
	c.mu.Unlock()

	for absPath, fb := range toRestore {
		if fb.Existed {
			blob, rerr := c.readBlob(fb.BlobHash)
			if rerr != nil {
				return "", restored, fmt.Errorf("read checkpoint blob for %s: %w", absPath, rerr)
			}
			if _, werr := host.WriteWorkspaceText(ctx, absPath, string(blob), agentName+" (rewind)"); werr != nil {
				return "", restored, fmt.Errorf("restore %s: %w", absPath, werr)
			}
		} else {
			if rerr := host.Backend().Remove(ctx, absPath, nil); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
				return "", restored, fmt.Errorf("remove newly created %s: %w", absPath, rerr)
			}
		}
		restored = append(restored, absPath)
	}

	c.mu.Lock()
	if targetIdx < len(c.checkpoints) {
		c.checkpoints = c.checkpoints[:targetIdx]
		_ = c.saveIndexLocked()
	}
	c.mu.Unlock()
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
	return os.ReadFile(filepath.Join(c.blobsDir, hash))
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
	c.checkpoints = list
	return nil
}

func (c *CheckpointStore) saveIndexLocked() error {
	data, err := json.MarshalIndent(c.checkpoints, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(c.rootDir, ".cp-index-*")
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
