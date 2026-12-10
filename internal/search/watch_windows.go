//go:build windows

package search

import (
	"errors"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

const winWatchBufBytes = 64 * 1024

var nextWinWatcherID atomic.Uint64

type winDirWatcher struct {
	id           uint64
	root         string
	cache        *WorkspaceCache
	dirHandle    windows.Handle
	stopEvent    windows.Handle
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
		if w.stopEvent != 0 && w.stopEvent != windows.InvalidHandle {
			_ = windows.SetEvent(w.stopEvent)
		}
		if w.dirHandle != 0 && w.dirHandle != windows.InvalidHandle {
			_ = windows.CancelIoEx(w.dirHandle, nil)
		}
		w.wg.Wait()
		if w.dirHandle != 0 && w.dirHandle != windows.InvalidHandle {
			_ = windows.CloseHandle(w.dirHandle)
			w.dirHandle = 0
		}
		if w.stopEvent != 0 && w.stopEvent != windows.InvalidHandle {
			_ = windows.CloseHandle(w.stopEvent)
			w.stopEvent = 0
		}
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
	stopEv, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		_ = windows.CloseHandle(dirH)
		return nil
	}

	w := &winDirWatcher{
		id:        nextWinWatcherID.Add(1),
		root:      canonRoot,
		cache:     cache,
		dirHandle: dirH,
		stopEvent: stopEv,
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

	ioEv, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		ready <- false
		return
	}
	defer windows.CloseHandle(ioEv)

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

	for w.active.Load() {
		if err := windows.ResetEvent(ioEv); err != nil {
			signalReady(false)
			return
		}
		*ov = windows.Overlapped{HEvent: ioEv}
		var retLen uint32
		rerr := windows.ReadDirectoryChanges(
			w.dirHandle,
			&buf[0],
			uint32(len(buf)),
			true,
			notifyMask,
			&retLen,
			ov,
			0,
		)
		if rerr != nil && !errors.Is(rerr, windows.ERROR_IO_PENDING) {
			if errors.Is(rerr, windows.ERROR_NOTIFY_ENUM_DIR) {
				w.BumpTreeEpoch()
				w.BumpContentEpoch()
				w.cache.InvalidatePrefix(w.root)
				signalReady(true)
				continue
			}
			signalReady(false)
			return
		}
		// Once the first ReadDirectoryChanges call is armed in the kernel,
		// subsequent filesystem mutations are guaranteed to be observed.
		signalReady(true)

		waitHandles := []windows.Handle{ioEv, w.stopEvent}
		event, werr := windows.WaitForMultipleObjects(waitHandles, false, windows.INFINITE)
		if werr != nil || event == windows.WAIT_OBJECT_0+1 || !w.active.Load() {
			_ = windows.CancelIoEx(w.dirHandle, ov)
			var dummy uint32
			_ = windows.GetOverlappedResult(w.dirHandle, ov, &dummy, true)
			runtime.KeepAlive(ov)
			runtime.KeepAlive(buf)
			return
		}

		var bytesReturned uint32
		gerr := windows.GetOverlappedResult(w.dirHandle, ov, &bytesReturned, false)
		runtime.KeepAlive(ov)
		if gerr != nil {
			if errors.Is(gerr, windows.ERROR_NOTIFY_ENUM_DIR) {
				w.BumpTreeEpoch()
				w.BumpContentEpoch()
				w.cache.InvalidatePrefix(w.root)
				continue
			}
			return
		}
		if bytesReturned == 0 {
			// Kernel buffer overflow signaled by zero-byte completion.
			w.BumpTreeEpoch()
			w.BumpContentEpoch()
			w.cache.InvalidatePrefix(w.root)
			continue
		}
		w.processNotifyBuffer(buf[:min(int(bytesReturned), len(buf))])
	}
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
