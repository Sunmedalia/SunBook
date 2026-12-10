//go:build windows

package agent

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	iocpKeyJob    uintptr = 1
	iocpKeyOutput uintptr = 2
	iocpKeyAbort  uintptr = 3

	jobObjectMsgActiveProcessZero   uint32 = 4
	jobObjectMsgNewProcess          uint32 = 6
	jobObjectMsgExitProcess         uint32 = 7
	jobObjectMsgAbnormalExitProcess uint32 = 8

	// orphanPipeDrainGrace is the bounded drain window after the primary command
	// exits while background descendants still keep stdout/stderr pipes open.
	orphanPipeDrainGrace = 150 * time.Millisecond
	// jobZeroFallbackGrace handles the rare case where primary exit arrives
	// without active helpers tracked yet before ACTIVE_PROCESS_ZERO fires.
	jobZeroFallbackGrace = 50 * time.Millisecond
)

var (
	modKernel32Runner             = windows.NewLazySystemDLL("kernel32.dll")
	procGetQueuedCompletionStatus = modKernel32Runner.NewProc("GetQueuedCompletionStatus")
	winPipeSeq                    atomic.Uint64

	envBlockCacheMu    sync.Mutex
	envBlockCacheSrc   []string
	envBlockCacheUTF16 []uint16
)

type jobObjectAssociateCompletionPort struct {
	CompletionKey  uintptr
	CompletionPort windows.Handle
}

func getQueuedCompletionStatusRaw(iocp windows.Handle, qty *uint32, key *uintptr, ovRaw *uintptr, timeout uint32) error {
	r1, _, e1 := syscall.SyscallN(
		procGetQueuedCompletionStatus.Addr(),
		uintptr(iocp),
		uintptr(unsafe.Pointer(qty)),
		uintptr(unsafe.Pointer(key)),
		uintptr(unsafe.Pointer(ovRaw)),
		uintptr(timeout),
	)
	if r1 == 0 {
		if e1 != 0 {
			return e1
		}
		return windows.ERROR_GEN_FAILURE
	}
	return nil
}

func buildWindowsEnvBlockCached(env []string) []uint16 {
	envBlockCacheMu.Lock()
	if len(envBlockCacheUTF16) > 0 && slices.Equal(envBlockCacheSrc, env) {
		out := envBlockCacheUTF16
		envBlockCacheMu.Unlock()
		return out
	}
	envBlockCacheMu.Unlock()

	built := BuildWindowsEnvBlock(env)
	snap := append([]string(nil), env...)

	envBlockCacheMu.Lock()
	envBlockCacheSrc = snap
	envBlockCacheUTF16 = built
	envBlockCacheMu.Unlock()
	return built
}

func resolveComspec(env []string) string {
	if v, ok := lookupEnvCI(env, "COMSPEC"); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return `C:\Windows\System32\cmd.exe`
}

// resolveWindowsLaunch chooses either direct CreateProcessW launch for simple
// commands (skipping cmd.exe) or safe `cmd.exe /d /s /c` fallback.
func resolveWindowsLaunch(command, cwd string, env []string) (appPath string, cmdLine string, err error) {
	comspec := resolveComspec(env)
	if prog, args, ok := ParseDirectCommand(command); ok {
		if resolved, rerr := defaultWindowsPathCache.Resolve(prog, cwd, env, ';'); rerr == nil {
			ext := strings.ToLower(filepath.Ext(resolved))
			if ext == ".cmd" || ext == ".bat" {
				if line, berr := BuildCmdBatchCommandLine(comspec, resolved, args); berr == nil {
					return comspec, line, nil
				}
			} else {
				if line, berr := BuildWin32CommandLine(resolved, args); berr == nil {
					return resolved, line, nil
				}
			}
		}
	}
	line, err := BuildCmdRawCommandLine(comspec, command)
	if err != nil {
		return "", "", err
	}
	return comspec, line, nil
}

func createOverlappedOutputPipe() (serverRead, clientWrite windows.Handle, err error) {
	seq := winPipeSeq.Add(1)
	var rnd [8]byte
	_, _ = rand.Read(rnd[:])
	pipeName := fmt.Sprintf(`\\.\pipe\sunbook-agent-%d-%d-%016x`, os.Getpid(), seq, binary.LittleEndian.Uint64(rnd[:]))
	nameUTF16, err := windows.UTF16PtrFromString(pipeName)
	if err != nil {
		return 0, 0, err
	}

	serverRead, err = windows.CreateNamedPipe(
		nameUTF16,
		windows.PIPE_ACCESS_INBOUND|windows.FILE_FLAG_OVERLAPPED|windows.FILE_FLAG_FIRST_PIPE_INSTANCE,
		windows.PIPE_TYPE_BYTE|windows.PIPE_READMODE_BYTE|windows.PIPE_WAIT|windows.PIPE_REJECT_REMOTE_CLIENTS,
		1,
		64*1024,
		64*1024,
		0,
		nil,
	)
	if err != nil {
		return 0, 0, fmt.Errorf("CreateNamedPipe: %w", err)
	}

	saClient := windows.SecurityAttributes{
		Length:        uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
		InheritHandle: 1,
	}
	clientWrite, err = windows.CreateFile(
		nameUTF16,
		windows.GENERIC_WRITE,
		0,
		&saClient,
		windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		_ = windows.CloseHandle(serverRead)
		return 0, 0, fmt.Errorf("CreateFile(pipe client): %w", err)
	}

	connEv, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		_ = windows.CloseHandle(clientWrite)
		_ = windows.CloseHandle(serverRead)
		return 0, 0, fmt.Errorf("CreateEvent(ConnectNamedPipe): %w", err)
	}
	defer windows.CloseHandle(connEv)

	var ov windows.Overlapped
	ov.HEvent = connEv
	if cerr := windows.ConnectNamedPipe(serverRead, &ov); cerr != nil && !errors.Is(cerr, windows.ERROR_PIPE_CONNECTED) {
		if errors.Is(cerr, windows.ERROR_IO_PENDING) {
			var dummy uint32
			if gerr := windows.GetOverlappedResult(serverRead, &ov, &dummy, true); gerr != nil {
				_ = windows.CloseHandle(clientWrite)
				_ = windows.CloseHandle(serverRead)
				return 0, 0, fmt.Errorf("GetOverlappedResult(ConnectNamedPipe): %w", gerr)
			}
		} else {
			_ = windows.CloseHandle(clientWrite)
			_ = windows.CloseHandle(serverRead)
			return 0, 0, fmt.Errorf("ConnectNamedPipe: %w", cerr)
		}
	}
	return serverRead, clientWrite, nil
}

func readWinProcessExitCode(proc windows.Handle) int {
	if proc == 0 || proc == windows.InvalidHandle {
		return 1
	}
	_, _ = windows.WaitForSingleObject(proc, 50)
	var code uint32 = 1
	if err := windows.GetExitCodeProcess(proc, &code); err != nil {
		return 1
	}
	return int(int32(code))
}

func computeWinWaitMs(next time.Time, hasDeadline bool, now time.Time) uint32 {
	if !hasDeadline {
		return windows.INFINITE
	}
	rem := next.Sub(now)
	if rem <= 0 {
		return 0
	}
	ms := rem.Milliseconds()
	if rem%time.Millisecond != 0 {
		ms++
	}
	if ms > 0x7FFFFFFF {
		return 0x7FFFFFFF
	}
	return uint32(ms)
}

func runPlatformCommand(ctx context.Context, _, cwd string, req CommandRequest, baseEnv []string, onOutput func([]byte)) (CommandResult, error) {
	if err := ctx.Err(); err != nil {
		return CommandResult{
			ExitCode: -1,
			TimedOut: errors.Is(err, context.DeadlineExceeded),
		}, nil
	}

	env := InjectPythonUTF8Env(baseEnv)
	appPath, cmdLine, err := resolveWindowsLaunch(req.Command, cwd, env)
	if err != nil {
		return CommandResult{ExitCode: -1}, fmt.Errorf("run command: %w", err)
	}

	iocp, err := windows.CreateIoCompletionPort(windows.InvalidHandle, 0, 0, 1)
	if err != nil {
		return CommandResult{ExitCode: -1}, fmt.Errorf("run command: CreateIoCompletionPort: %w", err)
	}
	var (
		iocpMu     sync.Mutex
		iocpClosed bool
	)
	defer func() {
		iocpMu.Lock()
		iocpClosed = true
		h := iocp
		iocp = 0
		iocpMu.Unlock()
		if h != 0 && h != windows.InvalidHandle {
			_ = windows.CloseHandle(h)
		}
	}()

	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return CommandResult{ExitCode: -1}, fmt.Errorf("run command: CreateJobObject: %w", err)
	}
	defer func() {
		_ = windows.TerminateJobObject(job, 1)
		_ = windows.CloseHandle(job)
	}()

	var limit windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	limit.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&limit)),
		uint32(unsafe.Sizeof(limit)),
	); err != nil {
		return CommandResult{ExitCode: -1}, fmt.Errorf("run command: SetInformationJobObject(limits): %w", err)
	}

	assoc := jobObjectAssociateCompletionPort{
		CompletionKey:  iocpKeyJob,
		CompletionPort: iocp,
	}
	if _, err := windows.SetInformationJobObject(
		job,
		windows.JobObjectAssociateCompletionPortInformation,
		uintptr(unsafe.Pointer(&assoc)),
		uint32(unsafe.Sizeof(assoc)),
	); err != nil {
		return CommandResult{ExitCode: -1}, fmt.Errorf("run command: SetInformationJobObject(iocp): %w", err)
	}

	var stdinRead, stdinWrite windows.Handle
	if err := windows.CreatePipe(&stdinRead, &stdinWrite, nil, 0); err != nil {
		return CommandResult{ExitCode: -1}, fmt.Errorf("run command: CreatePipe(stdin): %w", err)
	}
	// Close parent write end right after spawn (or on error) so child gets immediate stdin EOF.
	closeStdinWrite := func() {
		if stdinWrite != 0 {
			_ = windows.CloseHandle(stdinWrite)
			stdinWrite = 0
		}
	}
	defer closeStdinWrite()

	outRead, outWrite, err := createOverlappedOutputPipe()
	if err != nil {
		_ = windows.CloseHandle(stdinRead)
		return CommandResult{ExitCode: -1}, fmt.Errorf("run command: %w", err)
	}
	closeOutRead := func() {
		if outRead != 0 && outRead != windows.InvalidHandle {
			_ = windows.CloseHandle(outRead)
			outRead = 0
		}
	}
	defer closeOutRead()

	if _, err := windows.CreateIoCompletionPort(outRead, iocp, iocpKeyOutput, 0); err != nil {
		_ = windows.CloseHandle(stdinRead)
		_ = windows.CloseHandle(outWrite)
		return CommandResult{ExitCode: -1}, fmt.Errorf("run command: bind output pipe to IOCP: %w", err)
	}

	if err := windows.SetHandleInformation(stdinRead, windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT); err != nil {
		_ = windows.CloseHandle(stdinRead)
		_ = windows.CloseHandle(outWrite)
		return CommandResult{ExitCode: -1}, fmt.Errorf("run command: SetHandleInformation(stdin): %w", err)
	}
	if err := windows.SetHandleInformation(outWrite, windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT); err != nil {
		_ = windows.CloseHandle(stdinRead)
		_ = windows.CloseHandle(outWrite)
		return CommandResult{ExitCode: -1}, fmt.Errorf("run command: SetHandleInformation(output): %w", err)
	}

	attrList, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		_ = windows.CloseHandle(stdinRead)
		_ = windows.CloseHandle(outWrite)
		return CommandResult{ExitCode: -1}, fmt.Errorf("run command: NewProcThreadAttributeList: %w", err)
	}
	defer attrList.Delete()

	inheritHandles := []windows.Handle{stdinRead, outWrite}
	if err := attrList.Update(
		windows.PROC_THREAD_ATTRIBUTE_HANDLE_LIST,
		unsafe.Pointer(&inheritHandles[0]),
		uintptr(len(inheritHandles))*unsafe.Sizeof(inheritHandles[0]),
	); err != nil {
		_ = windows.CloseHandle(stdinRead)
		_ = windows.CloseHandle(outWrite)
		return CommandResult{ExitCode: -1}, fmt.Errorf("run command: UpdateProcThreadAttribute(HANDLE_LIST): %w", err)
	}

	appUTF16, err := windows.UTF16PtrFromString(appPath)
	if err != nil {
		_ = windows.CloseHandle(stdinRead)
		_ = windows.CloseHandle(outWrite)
		return CommandResult{ExitCode: -1}, fmt.Errorf("run command: encode app path: %w", err)
	}
	cmdUTF16, err := windows.UTF16FromString(cmdLine)
	if err != nil {
		_ = windows.CloseHandle(stdinRead)
		_ = windows.CloseHandle(outWrite)
		return CommandResult{ExitCode: -1}, fmt.Errorf("run command: encode command line: %w", err)
	}
	var cwdUTF16 *uint16
	if cwd != "" {
		cwdUTF16, err = windows.UTF16PtrFromString(cwd)
		if err != nil {
			_ = windows.CloseHandle(stdinRead)
			_ = windows.CloseHandle(outWrite)
			return CommandResult{ExitCode: -1}, fmt.Errorf("run command: encode cwd: %w", err)
		}
	}
	envBlock := buildWindowsEnvBlockCached(env)

	var si windows.StartupInfoEx
	si.StartupInfo.Cb = uint32(unsafe.Sizeof(si))
	si.StartupInfo.Flags = windows.STARTF_USESTDHANDLES
	si.StartupInfo.StdInput = stdinRead
	si.StartupInfo.StdOutput = outWrite
	si.StartupInfo.StdErr = outWrite
	si.ProcThreadAttributeList = attrList.List()

	var pi windows.ProcessInformation
	flags := uint32(windows.EXTENDED_STARTUPINFO_PRESENT | windows.CREATE_SUSPENDED | windows.CREATE_NO_WINDOW | windows.CREATE_UNICODE_ENVIRONMENT)
	start := time.Now()
	createErr := windows.CreateProcess(
		appUTF16,
		&cmdUTF16[0],
		nil,
		nil,
		true,
		flags,
		&envBlock[0],
		cwdUTF16,
		&si.StartupInfo,
		&pi,
	)
	runtime.KeepAlive(inheritHandles)
	runtime.KeepAlive(attrList)
	runtime.KeepAlive(appUTF16)
	runtime.KeepAlive(cmdUTF16)
	runtime.KeepAlive(cwdUTF16)
	runtime.KeepAlive(envBlock)

	// Always close parent copies of child stdio handles immediately.
	_ = windows.CloseHandle(stdinRead)
	_ = windows.CloseHandle(outWrite)
	closeStdinWrite()

	if createErr != nil {
		return CommandResult{ExitCode: -1, Duration: time.Since(start)}, fmt.Errorf("run command: CreateProcess(%q): %w", appPath, createErr)
	}
	defer windows.CloseHandle(pi.Process)

	if err := windows.AssignProcessToJobObject(job, pi.Process); err != nil {
		_ = windows.TerminateProcess(pi.Process, 1)
		_ = windows.CloseHandle(pi.Thread)
		return CommandResult{ExitCode: -1, Duration: time.Since(start)}, fmt.Errorf("run command: AssignProcessToJobObject: %w", err)
	}
	if _, err := windows.ResumeThread(pi.Thread); err != nil {
		_ = windows.TerminateProcess(pi.Process, 1)
		_ = windows.CloseHandle(pi.Thread)
		return CommandResult{ExitCode: -1, Duration: time.Since(start)}, fmt.Errorf("run command: ResumeThread: %w", err)
	}
	_ = windows.CloseHandle(pi.Thread)

	// Wake IOCP immediately when ctx is cancelled or times out.
	stopAbort := context.AfterFunc(ctx, func() {
		iocpMu.Lock()
		defer iocpMu.Unlock()
		if !iocpClosed && iocp != 0 && iocp != windows.InvalidHandle {
			_ = windows.PostQueuedCompletionStatus(iocp, 0, iocpKeyAbort, nil)
		}
	})
	defer stopAbort()

	capBytes := req.OutputCap
	if capBytes <= 0 {
		capBytes = 256 * 1024
	}
	var (
		buf       bytes.Buffer
		truncated bool
	)
	appendChunk := func(p []byte) {
		if len(p) == 0 {
			return
		}
		if buf.Len()+len(p) <= capBytes {
			buf.Write(p)
		} else {
			truncated = true
			rem := capBytes - buf.Len()
			if rem > 0 {
				buf.Write(p[:rem])
			}
		}
		if onOutput != nil {
			onOutput(append([]byte(nil), p...))
		}
	}

	// Keep OVERLAPPED and read buffer heap-allocated and pinned until pending
	// I/O is fully retired on exit.
	readOv := new(windows.Overlapped)
	readBuf := make([]byte, 16*1024)
	readPending := false
	pipeEOF := false

	issueRead := func() {
		if pipeEOF || readPending {
			return
		}
		*readOv = windows.Overlapped{}
		var n uint32
		rerr := windows.ReadFile(outRead, readBuf, &n, readOv)
		if rerr == nil || errors.Is(rerr, windows.ERROR_IO_PENDING) {
			// Because FILE_SKIP_COMPLETION_PORT_ON_SUCCESS is unset, both
			// synchronous success and ERROR_IO_PENDING deliver an IOCP packet.
			readPending = true
			return
		}
		pipeEOF = true
	}
	issueRead()

	var (
		primaryExited        bool
		primaryExitCode      int
		hasPrimaryExitCode   bool
		jobZero              bool
		reaped               bool
		aborted              bool
		helperPIDs           = make(map[uint32]struct{})
		reapDeadline         time.Time
		hasReapDeadline      bool
		zeroFallbackDeadline time.Time
		hasZeroFallback      bool
		postReapDeadline     time.Time
		hasPostReapDeadline  bool
	)

	for !(pipeEOF && jobZero) {
		if ctx.Err() != nil {
			aborted = true
			break
		}

		now := time.Now()
		if hasPostReapDeadline && !now.Before(postReapDeadline) {
			break
		}
		if primaryExited && !jobZero && !reaped {
			if len(helperPIDs) > 0 || !pipeEOF {
				if !hasReapDeadline {
					grace := orphanPipeDrainGrace
					if pipeEOF {
						grace = 10 * time.Millisecond
					}
					reapDeadline = now.Add(grace)
					hasReapDeadline = true
				} else if !now.Before(reapDeadline) {
					reaped = true
					hasReapDeadline = false
					postReapDeadline = now.Add(250 * time.Millisecond)
					hasPostReapDeadline = true
					_ = windows.TerminateJobObject(job, 1)
				}
			} else {
				if !hasZeroFallback {
					zeroFallbackDeadline = now.Add(jobZeroFallbackGrace)
					hasZeroFallback = true
				} else if !now.Before(zeroFallbackDeadline) {
					reaped = true
					hasZeroFallback = false
					postReapDeadline = now.Add(250 * time.Millisecond)
					hasPostReapDeadline = true
					_ = windows.TerminateJobObject(job, 1)
				}
			}
		}

		var nextDL time.Time
		hasDL := false
		if hasReapDeadline {
			nextDL = reapDeadline
			hasDL = true
		}
		if hasZeroFallback && (!hasDL || zeroFallbackDeadline.Before(nextDL)) {
			nextDL = zeroFallbackDeadline
			hasDL = true
		}
		if hasPostReapDeadline && (!hasDL || postReapDeadline.Before(nextDL)) {
			nextDL = postReapDeadline
			hasDL = true
		}
		waitMs := computeWinWaitMs(nextDL, hasDL, now)

		var (
			qty   uint32
			key   uintptr
			ovRaw uintptr
		)
		qerr := getQueuedCompletionStatusRaw(iocp, &qty, &key, &ovRaw, waitMs)
		if qerr != nil && ovRaw == 0 {
			if errors.Is(qerr, windows.WAIT_TIMEOUT) {
				continue
			}
			break
		}

		switch key {
		case iocpKeyAbort:
			aborted = true
		case iocpKeyJob:
			msgPID := uint32(ovRaw)
			switch qty {
			case jobObjectMsgNewProcess:
				if msgPID != 0 && msgPID != pi.ProcessId {
					helperPIDs[msgPID] = struct{}{}
				}
			case jobObjectMsgExitProcess, jobObjectMsgAbnormalExitProcess:
				if msgPID == pi.ProcessId {
					if !primaryExited {
						primaryExited = true
						primaryExitCode = readWinProcessExitCode(pi.Process)
						hasPrimaryExitCode = true
					}
				} else {
					delete(helperPIDs, msgPID)
				}
			case jobObjectMsgActiveProcessZero:
				jobZero = true
				clear(helperPIDs)
				hasReapDeadline = false
				hasZeroFallback = false
				if !primaryExited {
					primaryExited = true
					primaryExitCode = readWinProcessExitCode(pi.Process)
					hasPrimaryExitCode = true
				}
			}
		case iocpKeyOutput:
			readPending = false
			if qerr == nil {
				if qty == 0 {
					pipeEOF = true
				} else {
					n := min(int(qty), len(readBuf))
					appendChunk(readBuf[:n])
					issueRead()
				}
			} else {
				if qty > 0 {
					n := min(int(qty), len(readBuf))
					appendChunk(readBuf[:n])
				}
				pipeEOF = true
			}
		}
		if aborted {
			break
		}
	}

	// Terminate remaining processes in the job and retire any pending overlapped
	// read via IOCP before returning so readOv/readBuf are never touched after return.
	// Note: outRead is bound to iocp with readOv.HEvent == 0, so we must NOT call
	// blocking GetOverlappedResult(..., true) here (which can deadlock on IOCP handles).
	_ = windows.TerminateJobObject(job, 1)
	if aborted {
		_ = windows.TerminateProcess(pi.Process, 1)
	}
	if readPending {
		_ = windows.CancelIoEx(outRead, readOv)
		drainDeadline := time.Now().Add(250 * time.Millisecond)
		for readPending {
			now := time.Now()
			if !now.Before(drainDeadline) {
				break
			}
			var (
				qty   uint32
				key   uintptr
				ovRaw uintptr
			)
			qerr := getQueuedCompletionStatusRaw(iocp, &qty, &key, &ovRaw, computeWinWaitMs(drainDeadline, true, now))
			if qerr != nil && ovRaw == 0 {
				break
			}
			if key == iocpKeyOutput {
				if qty > 0 && int(qty) <= len(readBuf) {
					appendChunk(readBuf[:qty])
				}
				readPending = false
			}
		}
		if readPending {
			// Force-close the server read end to abort any lingering pipe IRP.
			closeOutRead()
			var (
				qty   uint32
				key   uintptr
				ovRaw uintptr
			)
			_ = getQueuedCompletionStatusRaw(iocp, &qty, &key, &ovRaw, 50)
			readPending = false
		}
	}
	closeOutRead()
	runtime.KeepAlive(readOv)
	runtime.KeepAlive(readBuf)

	elapsed := time.Since(start)
	timedOut := aborted && errors.Is(ctx.Err(), context.DeadlineExceeded)
	exitCode := 0
	if timedOut || aborted {
		exitCode = -1
	} else if hasPrimaryExitCode {
		exitCode = primaryExitCode
	} else {
		exitCode = readWinProcessExitCode(pi.Process)
	}

	rawBytes := buf.Bytes()
	if truncated {
		rawBytes = TrimTruncatedUTF8Tail(rawBytes)
	}
	outStr := DecodeCommandOutput(rawBytes)

	return CommandResult{
		Output:    outStr,
		ExitCode:  exitCode,
		TimedOut:  timedOut,
		Truncated: truncated,
		Duration:  elapsed,
	}, nil
}
