//go:build windows

package search

import (
	"errors"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	winWatchBufBytes = 64 * 1024

	winWatchIOCPKeyDir  uintptr = 1
	winWatchIOCPKeyStop uintptr = 2
)

var nextWinWatcherID atomic.Uint64

type winDirWatcher struct {
	id           uint64
	root         string
	cache        *WorkspaceCache
	dirHandle    windows.Handle
	portMu       sync.Mutex
	port         windows.Handle
	portClosed   bool
	active       atomic.Bool
	treeEpoch    atomic.Uint64
	contentEpoch atomic.Uint64
	stopOnce     sync.Once
	wg           sync.WaitGroup
}

func (w *winDirWatcher) ID() uint64           { return w.id }
func (w *winDirWatcher) Active() bool         { return w.active.Load() }
func (w *winDirWatcher) TreeEpoch() uint64    { return w.treeEpoch.Load() }
func (w *winDirWatcher) ContentEpoch() uint64 { return w.contentEpoch.Load() }
func (w *winDirWatcher) BumpTreeEpoch()       { w.treeEpoch.Add(1) }
func (w *winDirWatcher) BumpContentEpoch()    { w.contentEpoch.Add(1) }

func (w *winDirWatcher) Stop() {
	w.stopOnce.Do(func() {
		w.active.Store(false)
		w.portMu.Lock()
		if !w.portClosed && w.port != 0 && w.port != windows.InvalidHandle {
			_ = windows.PostQueuedCompletionStatus(w.port, 0, winWatchIOCPKeyStop, nil)
		}
		w.portMu.Unlock()
		w.wg.Wait()
	})
}

func startPlatformDirWatcher(canonRoot string, cache *WorkspaceCache) dirWatcher {
	rootUTF16, err := windows.UTF16PtrFromString(canonRoot)
	if err != nil {
		return nil
	}
	dirH, err := windows.CreateFile(
		rootUTF16,
		windows.FILE_LIST_DIRECTORY,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OVERLAPPED,
		0,
	)
	if err != nil || dirH == 0 || dirH == windows.InvalidHandle {
		return nil
	}
	port, err := windows.CreateIoCompletionPort(windows.InvalidHandle, 0, 0, 1)
	if err != nil {
		_ = windows.CloseHandle(dirH)
		return nil
	}
	if _, err := windows.CreateIoCompletionPort(dirH, port, winWatchIOCPKeyDir, 0); err != nil {
		_ = windows.CloseHandle(port)
		_ = windows.CloseHandle(dirH)
		return nil
	}

	w := &winDirWatcher{
		id:        nextWinWatcherID.Add(1),
		root:      canonRoot,
		cache:     cache,
		dirHandle: dirH,
		port:      port,
	}
	w.treeEpoch.Store(1)
	w.contentEpoch.Store(1)
	w.active.Store(true)

	ready := make(chan bool, 1)
	w.wg.Add(1)
	go w.loop(ready)
	if ok := <-ready; !ok {
		w.Stop()
		return nil
	}
	return w
}

func (w *winDirWatcher) loop(ready chan<- bool) {
	defer w.wg.Done()
	defer w.active.Store(false)

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	closeHandles := func() {
		if w.dirHandle != 0 && w.dirHandle != windows.InvalidHandle {
			_ = windows.CloseHandle(w.dirHandle)
			w.dirHandle = 0
		}
		w.portMu.Lock()
		w.portClosed = true
		p := w.port
		w.port = 0
		w.portMu.Unlock()
		if p != 0 && p != windows.InvalidHandle {
			_ = windows.CloseHandle(p)
		}
	}
	defer closeHandles()

	buf := make([]byte, winWatchBufBytes)
	ov := new(windows.Overlapped)
	const notifyMask = windows.FILE_NOTIFY_CHANGE_FILE_NAME |
		windows.FILE_NOTIFY_CHANGE_DIR_NAME |
		windows.FILE_NOTIFY_CHANGE_SIZE |
		windows.FILE_NOTIFY_CHANGE_LAST_WRITE

	signaledReady := false
	signalReady := func(ok bool) {
		if !signaledReady {
			signaledReady = true
			ready <- ok
		}
	}

	readPending := false
	armRead := func() error {
		*ov = windows.Overlapped{}
		rerr := windows.ReadDirectoryChanges(
			w.dirHandle,
			&buf[0],
			uint32(len(buf)),
			true,
			notifyMask,
			nil,
			ov,
			0,
		)
		if rerr == nil || errors.Is(rerr, windows.ERROR_IO_PENDING) {
			readPending = true
			return nil
		}
		return rerr
	}

	// Arm the initial kernel watch before reporting ready so subsequent writes
	// are guaranteed to be observed.
	for {
		rerr := armRead()
		if rerr == nil {
			break
		}
		if errors.Is(rerr, windows.ERROR_NOTIFY_ENUM_DIR) {
			w.BumpTreeEpoch()
			w.BumpContentEpoch()
			w.cache.InvalidatePrefix(w.root)
			continue
		}
		signalReady(false)
		return
	}
	signalReady(true)

	for w.active.Load() {
		var (
			n     uint32
			key   uintptr
			gotOv *windows.Overlapped
		)
		qerr := windows.GetQueuedCompletionStatus(w.port, &n, &key, &gotOv, windows.INFINITE)
		if key == winWatchIOCPKeyStop || !w.active.Load() {
			if key == winWatchIOCPKeyDir {
				readPending = false
			}
			break
		}
		if key != winWatchIOCPKeyDir {
			if qerr != nil && gotOv == nil {
				break
			}
			continue
		}
		readPending = false

		if qerr != nil {
			if errors.Is(qerr, windows.ERROR_OPERATION_ABORTED) || errors.Is(qerr, windows.ERROR_ACCESS_DENIED) {
				break
			}
			if errors.Is(qerr, windows.ERROR_NOTIFY_ENUM_DIR) || errors.Is(qerr, windows.ERROR_MORE_DATA) {
				w.BumpTreeEpoch()
				w.BumpContentEpoch()
				w.cache.InvalidatePrefix(w.root)
				if armErr := armRead(); armErr != nil {
					break
				}
				continue
			}
			break
		}

		if n == 0 {
			// Kernel buffer overflow signaled by zero-byte completion.
			w.BumpTreeEpoch()
			w.BumpContentEpoch()
			w.cache.InvalidatePrefix(w.root)
		} else {
			w.processNotifyBuffer(buf[:min(int(n), len(buf))])
		}

		if armErr := armRead(); armErr != nil {
			if errors.Is(armErr, windows.ERROR_NOTIFY_ENUM_DIR) {
				w.BumpTreeEpoch()
				w.BumpContentEpoch()
				w.cache.InvalidatePrefix(w.root)
				if retryErr := armRead(); retryErr != nil {
					break
				}
				continue
			}
			break
		}
	}

	// Cancel and close the directory handle so any pending ReadDirectoryChangesW
	// IRP aborts promptly, then drain its IOCP completion with a bounded timeout.
	if readPending && w.dirHandle != 0 && w.dirHandle != windows.InvalidHandle {
		_ = windows.CancelIoEx(w.dirHandle, ov)
		_ = windows.CloseHandle(w.dirHandle)
		w.dirHandle = 0
		deadline := time.Now().Add(200 * time.Millisecond)
		for readPending {
			rem := time.Until(deadline)
			if rem <= 0 {
				break
			}
			waitMs := uint32(rem.Milliseconds())
			if waitMs == 0 {
				waitMs = 1
			}
			var (
				n     uint32
				key   uintptr
				gotOv *windows.Overlapped
			)
			qerr := windows.GetQueuedCompletionStatus(w.port, &n, &key, &gotOv, waitMs)
			if key == winWatchIOCPKeyDir {
				readPending = false
				break
			}
			if qerr != nil && gotOv == nil {
				break
			}
		}
	}
	closeHandles()
	runtime.KeepAlive(ov)
	runtime.KeepAlive(buf)
}

func (w *winDirWatcher) processNotifyBuffer(raw []byte) {
	var (
		changedFiles []string
		prefixes     []string
		treeDirty    bool
	)
	offset := 0
	for offset+12 <= len(raw) {
		info := (*windows.FileNotifyInformation)(unsafe.Pointer(&raw[offset]))
		nameBytes := int(info.FileNameLength)
		nameStart := offset + 12
		if nameBytes > 0 && nameStart+nameBytes <= len(raw) {
			u16Len := nameBytes / 2
			u16Slice := unsafe.Slice((*uint16)(unsafe.Pointer(&raw[nameStart])), u16Len)
			rel := string(utf16.Decode(u16Slice))
			full := filepath.Join(w.root, rel)

			// Ignore changes strictly inside .git metadata for search/tree caches
			// unless .gitignore/.ignore changed.
			relSlash := strings.ReplaceAll(rel, `\`, "/")
			if !strings.HasPrefix(strings.ToLower(relSlash), ".git/") && !strings.EqualFold(relSlash, ".git") {
				if info.Action != windows.FILE_ACTION_MODIFIED {
					treeDirty = true
					// A renamed or deleted directory may contain many cached children.
					prefixes = append(prefixes, full)
				} else {
					base := strings.ToLower(filepath.Base(rel))
					if base == ".gitignore" || base == ".ignore" || base == ".rgignore" {
						treeDirty = true
					}
					changedFiles = append(changedFiles, full)
				}
			}
		}
		if info.NextEntryOffset == 0 {
			break
		}
		next := offset + int(info.NextEntryOffset)
		if next <= offset || next >= len(raw) {
			break
		}
		offset = next
	}

	if len(changedFiles) > 0 {
		w.cache.InvalidatePaths(changedFiles, treeDirty)
	}
	for _, p := range prefixes {
		w.cache.InvalidatePrefix(p)
	}
	if treeDirty && len(changedFiles) == 0 && len(prefixes) == 0 {
		w.BumpTreeEpoch()
		w.cache.invalidateTreesCovering(normalizeCacheKey(w.root))
	}
}
