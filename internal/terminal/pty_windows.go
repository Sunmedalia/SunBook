//go:build windows

package terminal

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	modKernel32ConPTY             = windows.NewLazySystemDLL("kernel32.dll")
	procCreatePseudoConsoleCheck  = modKernel32ConPTY.NewProc("CreatePseudoConsole")
	procUpdateProcThreadAttribute = modKernel32ConPTY.NewProc("UpdateProcThreadAttribute")
)

type localPTY struct {
	mu           sync.Mutex
	hpc          windows.Handle
	inWrite      windows.Handle
	outRead      windows.Handle
	procHandle   windows.Handle
	jobHandle    windows.Handle
	pid          uint32
	hpcClosed    bool
	writeClosed  bool
	readClosed   bool
	hpcCloseOnce sync.Once
	hpcDone      chan struct{}
	handlesDone  sync.Once
	readDone     chan struct{}
}

func (p *localPTY) Read(b []byte) (int, error) {
	if len(b) == 0 {
		return 0, nil
	}
	p.mu.Lock()
	h := p.outRead
	closed := p.readClosed
	p.mu.Unlock()
	if closed || h == 0 || h == windows.InvalidHandle {
		return 0, io.EOF
	}
	var n uint32
	err := windows.ReadFile(h, b, &n, nil)
	if n > 0 {
		return int(n), nil
	}
	if err != nil {
		if errors.Is(err, windows.ERROR_BROKEN_PIPE) || errors.Is(err, windows.ERROR_PIPE_NOT_CONNECTED) || errors.Is(err, windows.ERROR_INVALID_HANDLE) {
			return 0, io.EOF
		}
		return 0, err
	}
	return 0, io.EOF
}

func (p *localPTY) Write(b []byte) (int, error) {
	if len(b) == 0 {
		return 0, nil
	}
	p.mu.Lock()
	h := p.inWrite
	closed := p.writeClosed
	p.mu.Unlock()
	if closed || h == 0 || h == windows.InvalidHandle {
		return 0, io.ErrClosedPipe
	}
	total := 0
	for total < len(b) {
		var n uint32
		if err := windows.WriteFile(h, b[total:], &n, nil); err != nil {
			return total, err
		}
		if n == 0 {
			return total, io.ErrShortWrite
		}
		total += int(n)
	}
	return total, nil
}

func (p *localPTY) closeInput() {
	p.mu.Lock()
	inWrite := p.inWrite
	wClosed := p.writeClosed
	p.writeClosed = true
	p.inWrite = 0
	p.mu.Unlock()

	if !wClosed && inWrite != 0 && inWrite != windows.InvalidHandle {
		_ = windows.CancelIoEx(inWrite, nil)
		_ = windows.CloseHandle(inWrite)
	}
}

func (p *localPTY) closePseudoConsole() {
	p.closeInput()
	p.hpcCloseOnce.Do(func() {
		defer close(p.hpcDone)
		p.mu.Lock()
		hpc := p.hpc
		p.hpcClosed = true
		p.hpc = 0
		p.mu.Unlock()

		if hpc != 0 && hpc != windows.InvalidHandle {
			windows.ClosePseudoConsole(hpc)
		}
	})
}

func (p *localPTY) terminateJob() {
	p.mu.Lock()
	job := p.jobHandle
	proc := p.procHandle
	p.mu.Unlock()

	if job != 0 && job != windows.InvalidHandle {
		_ = windows.TerminateJobObject(job, 1)
	}
	if proc != 0 && proc != windows.InvalidHandle {
		_ = windows.TerminateProcess(proc, 1)
	}
}

func (p *localPTY) closeAllHandles() {
	p.handlesDone.Do(func() {
		p.closeInput()
		p.mu.Lock()
		outRead := p.outRead
		p.outRead = 0
		p.readClosed = true
		job := p.jobHandle
		p.jobHandle = 0
		proc := p.procHandle
		p.procHandle = 0
		p.mu.Unlock()

		if outRead != 0 && outRead != windows.InvalidHandle {
			_ = windows.CancelIoEx(outRead, nil)
			_ = windows.CloseHandle(outRead)
		}
		if job != 0 && job != windows.InvalidHandle {
			_ = windows.CloseHandle(job)
		}
		if proc != 0 && proc != windows.InvalidHandle {
			_ = windows.CloseHandle(proc)
		}
	})
}

func buildWindowsEnvBlock(env []string) []uint16 {
	// Deduplicate case-insensitively (last wins) and sort by upper-cased key as
	// required by Windows CreateProcessW with CREATE_UNICODE_ENVIRONMENT.
	type entry struct {
		key string
		raw string
	}
	byKey := make(map[string]string, len(env))
	for _, kv := range env {
		k, _, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			continue
		}
		byKey[strings.ToUpper(k)] = kv
	}
	entries := make([]entry, 0, len(byKey))
	for k, raw := range byKey {
		entries = append(entries, entry{key: k, raw: raw})
	}
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].key < entries[j].key
	})
	var block []uint16
	for _, e := range entries {
		block = append(block, utf16.Encode([]rune(e.raw))...)
		block = append(block, 0)
	}
	if len(block) == 0 {
		return []uint16{0, 0}
	}
	block = append(block, 0)
	return block
}

func startLocalPTY(shell string, args []string, dir string, env []string, w, h int) (io.ReadWriter, *os.File, *exec.Cmd, *localPTY, error) {
	if err := procCreatePseudoConsoleCheck.Find(); err != nil {
		return nil, nil, nil, nil, errors.New("Windows ConPTY is unavailable (requires Windows 10 1809 or newer)")
	}
	if err := procUpdateProcThreadAttribute.Find(); err != nil {
		return nil, nil, nil, nil, fmt.Errorf("Windows UpdateProcThreadAttribute unavailable: %w", err)
	}

	resolvedShell := shell
	if p, err := exec.LookPath(shell); err == nil {
		resolvedShell = p
	}

	var inRead, inWrite, outRead, outWrite windows.Handle
	if err := windows.CreatePipe(&inRead, &inWrite, nil, 0); err != nil {
		return nil, nil, nil, nil, fmt.Errorf("create ConPTY input pipe: %w", err)
	}
	if err := windows.CreatePipe(&outRead, &outWrite, nil, 0); err != nil {
		_ = windows.CloseHandle(inRead)
		_ = windows.CloseHandle(inWrite)
		return nil, nil, nil, nil, fmt.Errorf("create ConPTY output pipe: %w", err)
	}

	coord := windows.Coord{
		X: int16(max(1, min(w, 32767))),
		Y: int16(max(1, min(h, 32767))),
	}
	var hpc windows.Handle
	if err := windows.CreatePseudoConsole(coord, inRead, outWrite, 0, &hpc); err != nil {
		_ = windows.CloseHandle(inRead)
		_ = windows.CloseHandle(inWrite)
		_ = windows.CloseHandle(outRead)
		_ = windows.CloseHandle(outWrite)
		return nil, nil, nil, nil, fmt.Errorf("create Windows pseudo console: %w", err)
	}
	// Close the child-side pipe ends now that ConPTY owns duplicates; otherwise
	// outRead will not observe EOF when the console closes.
	_ = windows.CloseHandle(inRead)
	_ = windows.CloseHandle(outWrite)

	cleanupPTY := func() {
		windows.ClosePseudoConsole(hpc)
		_ = windows.CloseHandle(inWrite)
		_ = windows.CloseHandle(outRead)
	}

	attrList, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		cleanupPTY()
		return nil, nil, nil, nil, fmt.Errorf("init proc thread attribute list: %w", err)
	}
	defer attrList.Delete()

	// PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE expects the HPCON handle value itself
	// passed directly as lpValue (not a pointer to it). Call kernel32 directly to
	// avoid storing a raw OS handle inside ProcThreadAttributeListContainer's
	// GC-scanned unsafe.Pointer slice.
	r1, _, e1 := procUpdateProcThreadAttribute.Call(
		uintptr(unsafe.Pointer(attrList.List())),
		0,
		windows.PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE,
		uintptr(hpc),
		unsafe.Sizeof(hpc),
		0,
		0,
	)
	if r1 == 0 {
		cleanupPTY()
		if e1 != nil && e1 != syscall.Errno(0) {
			return nil, nil, nil, nil, fmt.Errorf("attach pseudo console attribute: %w", e1)
		}
		return nil, nil, nil, nil, errors.New("attach pseudo console attribute failed")
	}

	cmdLineStr := windows.ComposeCommandLine(append([]string{resolvedShell}, args...))
	cmdLineUTF16, err := windows.UTF16FromString(cmdLineStr)
	if err != nil {
		cleanupPTY()
		return nil, nil, nil, nil, fmt.Errorf("encode command line: %w", err)
	}
	var dirPtr *uint16
	if dir != "" {
		dirPtr, err = windows.UTF16PtrFromString(dir)
		if err != nil {
			cleanupPTY()
			return nil, nil, nil, nil, fmt.Errorf("encode working directory: %w", err)
		}
	}
	envBlock := buildWindowsEnvBlock(env)

	var si windows.StartupInfoEx
	si.StartupInfo.Cb = uint32(unsafe.Sizeof(si))
	// Force STARTF_USESTDHANDLES with zero handles so the child binds to the
	// pseudo console instead of inheriting redirected parent stdio pipes
	// (e.g. under go test or piped invocations).
	si.StartupInfo.Flags = windows.STARTF_USESTDHANDLES
	si.StartupInfo.StdInput = 0
	si.StartupInfo.StdOutput = 0
	si.StartupInfo.StdErr = 0
	si.ProcThreadAttributeList = attrList.List()

	var pi windows.ProcessInformation
	creationFlags := uint32(windows.EXTENDED_STARTUPINFO_PRESENT | windows.CREATE_UNICODE_ENVIRONMENT | windows.CREATE_SUSPENDED)
	err = windows.CreateProcess(
		nil,
		&cmdLineUTF16[0],
		nil,
		nil,
		false,
		creationFlags,
		&envBlock[0],
		dirPtr,
		&si.StartupInfo,
		&pi,
	)
	runtime.KeepAlive(attrList)
	runtime.KeepAlive(cmdLineUTF16)
	runtime.KeepAlive(envBlock)
	if err != nil {
		cleanupPTY()
		return nil, nil, nil, nil, fmt.Errorf("start shell %q in ConPTY: %w", shell, err)
	}

	var job windows.Handle
	if j, jErr := windows.CreateJobObject(nil, nil); jErr == nil {
		var limit windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
		limit.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
		if _, sErr := windows.SetInformationJobObject(
			j,
			windows.JobObjectExtendedLimitInformation,
			uintptr(unsafe.Pointer(&limit)),
			uint32(unsafe.Sizeof(limit)),
		); sErr == nil {
			if aErr := windows.AssignProcessToJobObject(j, pi.Process); aErr == nil {
				job = j
			} else {
				_ = windows.CloseHandle(j)
			}
		} else {
			_ = windows.CloseHandle(j)
		}
	}

	if _, rErr := windows.ResumeThread(pi.Thread); rErr != nil {
		_ = windows.TerminateProcess(pi.Process, 1)
		_ = windows.CloseHandle(pi.Thread)
		_ = windows.CloseHandle(pi.Process)
		if job != 0 {
			_ = windows.CloseHandle(job)
		}
		cleanupPTY()
		return nil, nil, nil, nil, fmt.Errorf("resume ConPTY shell process: %w", rErr)
	}
	_ = windows.CloseHandle(pi.Thread)

	lp := &localPTY{
		hpc:        hpc,
		inWrite:    inWrite,
		outRead:    outRead,
		procHandle: pi.Process,
		jobHandle:  job,
		pid:        pi.ProcessId,
		hpcDone:    make(chan struct{}),
		readDone:   make(chan struct{}),
	}
	return lp, nil, nil, lp, nil
}

func (s *Session) waitLocalPTY(readDone <-chan struct{}) (int, error) {
	lp := s.local
	if lp == nil {
		<-readDone
		return 0, nil
	}
	lp.mu.Lock()
	proc := lp.procHandle
	lp.mu.Unlock()

	code := 0
	var waitErr error
	if proc != 0 && proc != windows.InvalidHandle {
		_, err := windows.WaitForSingleObject(proc, windows.INFINITE)
		if err != nil {
			code = -1
			waitErr = err
		} else {
			var exitCode uint32
			if err := windows.GetExitCodeProcess(proc, &exitCode); err != nil {
				code = -1
				waitErr = err
			} else {
				code = int(exitCode)
				if exitCode != 0 {
					waitErr = fmt.Errorf("exit status %d", exitCode)
				}
			}
		}
	}

	// Give ConPTY a brief drain window for final shell output before closing the
	// pseudo console, which closes conhost's output pipe end and unblocks Read.
	select {
	case <-readDone:
	case <-s.sendStop:
	case <-time.After(100 * time.Millisecond):
	}
	go lp.closePseudoConsole()
	select {
	case <-readDone:
	case <-time.After(time.Second):
	}
	close(lp.readDone)
	return code, waitErr
}

func (s *Session) resizeLocalPTY(w, h int) error {
	lp := s.local
	if lp == nil {
		return nil
	}
	lp.mu.Lock()
	hpc := lp.hpc
	closed := lp.hpcClosed
	lp.mu.Unlock()
	if closed || hpc == 0 || hpc == windows.InvalidHandle {
		return nil
	}
	coord := windows.Coord{
		X: int16(max(1, min(w, 32767))),
		Y: int16(max(1, min(h, 32767))),
	}
	return windows.ResizePseudoConsole(hpc, coord)
}

func (s *Session) detachLocalPTY() {
	lp := s.local
	if lp == nil {
		return
	}
	s.closeStart = time.Now()
	s.fdMu.Lock()
	s.fdClosed = true
	s.fdMu.Unlock()
	// Only close the ConPTY input pipe synchronously on the UI thread so pending
	// writers unblock and detachIO returns immediately. ClosePseudoConsole can
	// block on Windows builds prior to 11 24H2 while attached processes exit, so
	// it is coordinated asynchronously in reapLocalPTY alongside the 500ms Job
	// Object escalation while readLoop keeps draining outRead.
	lp.closeInput()
}

func (s *Session) reapLocalPTY() {
	lp := s.local
	if lp == nil {
		select {
		case <-s.done:
		case <-time.After(time.Second):
		}
		return
	}
	// Run ClosePseudoConsole in its own goroutine so a blocking pseudo-console
	// teardown on older Windows releases never delays the 500ms Job Object kill
	// escalation, while readLoop continues draining outRead.
	go lp.closePseudoConsole()

	grace := time.Until(s.closeStart.Add(500 * time.Millisecond))
	if grace > 0 {
		timer := time.NewTimer(grace)
		select {
		case <-s.done:
			timer.Stop()
		case <-timer.C:
		}
	}
	// Terminate the Job Object to reap any remaining child processes cleanly
	// and unblock ClosePseudoConsole if a client ignored CTRL_CLOSE_EVENT.
	lp.terminateJob()
	select {
	case <-s.done:
	case <-time.After(time.Second):
	}
	select {
	case <-lp.hpcDone:
	case <-time.After(time.Second):
	}
	select {
	case <-lp.readDone:
	case <-time.After(200 * time.Millisecond):
	}
	lp.closeAllHandles()
}
