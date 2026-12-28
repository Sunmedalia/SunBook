package editor

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
)

func renameWithBackoff(
	src, dst string,
	renameFn func(string, string) error,
	isRetryable func(error) bool,
	delays []time.Duration,
	sleepFn func(time.Duration),
) error {
	for attempt := 0; ; attempt++ {
		err := renameFn(src, dst)
		if err == nil || attempt >= len(delays) || isRetryable == nil || !isRetryable(err) {
			return err
		}
		if sleepFn != nil {
			sleepFn(delays[attempt])
		}
	}
}

// FileMeta is a portable, JSON-serializable snapshot of a file's stat metadata
// used to detect external changes across both local and remote filesystems.
type FileMeta struct {
	Present         bool   `json:"present,omitempty"`
	Size            int64  `json:"size,omitempty"`
	ModTimeUnixNano int64  `json:"modTimeUnixNano,omitempty"`
	Mode            uint32 `json:"mode,omitempty"`
	Dev             uint64 `json:"dev,omitempty"`
	Ino             uint64 `json:"ino,omitempty"`
	HasFileID       bool   `json:"hasFileID,omitempty"`
}

// FileMetaFromInfo builds a FileMeta from an os.FileInfo.
func FileMetaFromInfo(info os.FileInfo) FileMeta {
	if info == nil {
		return FileMeta{}
	}
	dev, ino, ok := fileIdentity(info)
	return FileMeta{
		Present:         true,
		Size:            info.Size(),
		ModTimeUnixNano: info.ModTime().UnixNano(),
		Mode:            uint32(info.Mode()),
		Dev:             dev,
		Ino:             ino,
		HasFileID:       ok,
	}
}

// DiskState describes the identity and metadata associated with a content hash.
// It is immutable and safe to pass to background workers or serialize over RPC.
type DiskState struct {
	info os.FileInfo
	Meta FileMeta `json:"meta"`
	Hash [32]byte `json:"hash"`
}

// NewDiskState constructs a DiskState from portable metadata and content hash.
func NewDiskState(meta FileMeta, hash [32]byte) DiskState {
	return DiskState{Meta: meta, Hash: hash}
}

func (s DiskState) hasMetadata() bool {
	return s.info != nil || s.Meta.Present
}

func (s DiskState) SameMetadata(other DiskState) bool {
	if !s.hasMetadata() || !other.hasMetadata() {
		return !s.hasMetadata() && !other.hasMetadata()
	}
	if s.info != nil && other.info != nil {
		return os.SameFile(s.info, other.info) &&
			s.info.Size() == other.info.Size() &&
			s.info.ModTime().Equal(other.info.ModTime()) &&
			s.info.Mode() == other.info.Mode()
	}
	a, b := s.Meta, other.Meta
	if !a.Present && s.info != nil {
		a = FileMetaFromInfo(s.info)
	}
	if !b.Present && other.info != nil {
		b = FileMetaFromInfo(other.info)
	}
	if !a.Present || !b.Present {
		return false
	}
	if a.HasFileID && b.HasFileID {
		if a.Dev != b.Dev || a.Ino != b.Ino {
			return false
		}
	} else if a.HasFileID != b.HasFileID {
		return false
	}
	return a.Size == b.Size && a.ModTimeUnixNano == b.ModTimeUnixNano && a.Mode == b.Mode
}

// FileStore abstracts disk access for Document so local and remote SSH
// workspaces share identical open, save, conflict-detection, and polling logic.
type FileStore interface {
	OpenData(path string) (resolvedPath string, data []byte, exists bool, state DiskState, err error)
	InspectDisk(path string, previous DiskState, full bool) (DiskState, error)
	SaveData(path string, content []byte, expectedHash [32]byte, existed bool, force bool) (DiskState, error)
}

// LocalFileStore reads and atomically writes files on the local OS filesystem.
type LocalFileStore struct{}

var diskBuffers = sync.Pool{New: func() any { p := make([]byte, 32*1024); return &p }}

func (LocalFileStore) OpenData(path string) (string, []byte, bool, DiskState, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return "", nil, false, DiskState{}, err
	}
	// Resolve existing symlinks so an atomic save never replaces the link itself.
	if resolved, e := filepath.EvalSymlinks(path); e == nil {
		path = resolved
	}
	var before os.FileInfo
	if st, e := os.Stat(path); e == nil && !st.Mode().IsRegular() {
		return "", nil, false, DiskState{}, fmt.Errorf("%s is not a regular file", filepath.Base(path))
	} else if e != nil && !os.IsNotExist(e) {
		return "", nil, false, DiskState{}, e
	} else {
		before = st
	}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return path, nil, false, DiskState{}, nil
	}
	if err != nil {
		return "", nil, false, DiskState{}, err
	}
	st, err := os.Stat(path)
	if err != nil {
		return "", nil, false, DiskState{}, err
	}
	if !(DiskState{info: before, Meta: FileMetaFromInfo(before)}).SameMetadata(DiskState{info: st, Meta: FileMetaFromInfo(st)}) {
		return "", nil, false, DiskState{}, ErrConflict
	}
	hash := sha256.Sum256(data)
	return path, data, true, DiskState{info: st, Meta: FileMetaFromInfo(st), Hash: hash}, nil
}

func (LocalFileStore) InspectDisk(path string, previous DiskState, full bool) (DiskState, error) {
	return InspectDisk(path, previous, full)
}

func (LocalFileStore) SaveData(path string, content []byte, expectedHash [32]byte, existed bool, force bool) (DiskState, error) {
	if st, e := os.Lstat(path); e == nil && !st.Mode().IsRegular() {
		return DiskState{}, errors.New("save target is no longer a regular file; reopen the target")
	}
	var preWriteState DiskState
	var hasPreWrite bool
	if !force {
		state, err := InspectDisk(path, DiskState{}, true)
		if err != nil {
			if existed {
				return DiskState{}, ErrConflict
			}
		} else {
			if !existed || state.Hash != expectedHash {
				return DiskState{}, ErrConflict
			}
			preWriteState = state
			hasPreWrite = true
		}
	}
	mode := os.FileMode(0644)
	if hasPreWrite && preWriteState.info != nil {
		mode = preWriteState.info.Mode().Perm()
		if mode&0222 == 0 {
			return DiskState{}, errors.New("file is read-only")
		}
	} else if st, err := os.Stat(path); err == nil {
		mode = st.Mode().Perm()
		if mode&0222 == 0 {
			return DiskState{}, errors.New("file is read-only")
		}
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".sunbook-save-*")
	if err != nil {
		return DiskState{}, err
	}
	name := f.Name()
	defer os.Remove(name)
	if err = f.Chmod(mode); err == nil {
		_, err = f.Write(content)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return DiskState{}, err
	}
	if !force {
		if hasPreWrite {
			// Fast metadata check: only re-hash if the target file's stat metadata
			// actually changed while we wrote the temporary file.
			state, err := InspectDisk(path, preWriteState, false)
			if err != nil || state.Hash != expectedHash {
				return DiskState{}, ErrConflict
			}
		} else {
			if _, err := os.Stat(path); err == nil {
				return DiskState{}, ErrConflict
			}
		}
	}
	if err = renameAtomic(name, path); err != nil {
		return DiskState{}, err
	}
	if dir, e := os.Open(filepath.Dir(path)); e == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
	hash := sha256.Sum256(content)
	state := DiskState{Hash: hash}
	if st, e := os.Stat(path); e == nil {
		state.info = st
		state.Meta = FileMetaFromInfo(st)
	}
	return state, nil
}

// InspectDisk avoids opening unchanged files on metadata-only polls. Full
// inspections stream content and reject files that change during the read.
func InspectDisk(path string, previous DiskState, full bool) (DiskState, error) {
	info, err := os.Stat(path)
	if err != nil {
		return DiskState{}, err
	}
	state := DiskState{info: info, Meta: FileMetaFromInfo(info), Hash: previous.Hash}
	if !full && state.SameMetadata(previous) {
		return state, nil
	}
	if !info.Mode().IsRegular() {
		return DiskState{}, &os.PathError{Op: "inspect", Path: path, Err: os.ErrInvalid}
	}
	f, err := os.Open(path)
	if err != nil {
		return DiskState{}, err
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil {
		return DiskState{}, err
	}
	hash := sha256.New()
	buf := diskBuffers.Get().(*[]byte)
	_, err = io.CopyBuffer(hash, struct{ io.Reader }{f}, *buf)
	diskBuffers.Put(buf)
	if err != nil {
		return DiskState{}, err
	}
	after, err := os.Stat(path)
	if err != nil {
		return DiskState{}, err
	}
	if !(DiskState{info: before, Meta: FileMetaFromInfo(before)}).SameMetadata(DiskState{info: after, Meta: FileMetaFromInfo(after)}) {
		return DiskState{}, ErrConflict
	}
	state.info = after
	state.Meta = FileMetaFromInfo(after)
	copy(state.Hash[:], hash.Sum(nil))
	return state, nil
}

func (d *Document) DiskState() DiskState         { return d.diskState }
func (d *Document) SaveGeneration() uint64       { return d.saveGeneration }
func (d *Document) MatchesDisk(s DiskState) bool { return d.Exists && d.diskHash == s.Hash }
