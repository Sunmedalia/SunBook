//go:build windows

package updater

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func copyFile(t *testing.T, src, dst string, suffix []byte) {
	t.Helper()
	in, err := os.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		t.Fatal(err)
	}
	if len(suffix) > 0 {
		if _, err := out.Write(suffix); err != nil {
			_ = out.Close()
			t.Fatal(err)
		}
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}

func waitForFile(t *testing.T, path string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for marker file %s", path)
}

// TestWindowsUpdaterHelperProcess acts as the subprocess entrypoint for
// real-process Windows LockFileEx, running-.exe, and detached-swap-helper tests.
func TestWindowsUpdaterHelperProcess(t *testing.T) {
	for i, arg := range os.Args {
		if arg == SwapHelperArg && i+1 < len(os.Args) {
			if delay := os.Getenv("SUNBOOK_WIN_SWAP_DELAY_MS"); delay != "" {
				if d, err := time.ParseDuration(delay + "ms"); err == nil && d > 0 {
					time.Sleep(d)
				}
			}
			if err := RunSwapHelper(os.Args[i+1:]); err != nil {
				os.Exit(1)
			}
			os.Exit(0)
		}
	}

	mode := os.Getenv("SUNBOOK_WIN_HELPER")
	switch mode {
	case "":
		return
	case "hold-lock":
		target := os.Getenv("SUNBOOK_WIN_TARGET")
		ready := os.Getenv("SUNBOOK_WIN_READY")
		_ = withTargetLock(context.Background(), target, func() error {
			_ = os.WriteFile(ready, []byte("locked"), 0600)
			// Use time.Sleep instead of select{} so the Go runtime deadlock
			// detector does not terminate the subprocess immediately.
			time.Sleep(time.Hour)
			return nil
		})
		os.Exit(0)
	case "stay-alive":
		ready := os.Getenv("SUNBOOK_WIN_READY")
		if ready != "" {
			_ = os.WriteFile(ready, []byte("alive"), 0600)
		}
		time.Sleep(time.Hour)
		os.Exit(0)
	case "parent-launch-and-stall":
		target := os.Getenv("SUNBOOK_WIN_TARGET")
		staged := os.Getenv("SUNBOOK_WIN_STAGED")
		ready := os.Getenv("SUNBOOK_WIN_READY")
		helperExe := os.Getenv("SUNBOOK_WIN_HELPER_EXE")
		restore := setSwapHelperCommandForTest(helperExe, []string{"-test.run=^TestWindowsUpdaterHelperProcess$", "--", SwapHelperArg})
		defer restore()
		afterHelperStartHook = func(_ *exec.Cmd, _ string) {
			_ = os.WriteFile(ready, []byte("helper-started"), 0600)
			// Stall until the parent process is abruptly killed by the test.
			time.Sleep(time.Hour)
		}
		_ = defaultRenameBinary(staged, target)
		os.Exit(0)
	}
}

func startRunningTargetExe(t *testing.T, targetPath string) (*exec.Cmd, func()) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	copyFile(t, self, targetPath, nil)
	ready := filepath.Join(filepath.Dir(targetPath), ".target-ready")
	_ = os.Remove(ready)

	cmd := exec.Command(targetPath, "-test.run=^TestWindowsUpdaterHelperProcess$")
	cmd.Env = append(os.Environ(),
		"SUNBOOK_WIN_HELPER=stay-alive",
		"SUNBOOK_WIN_READY="+ready,
	)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start running target exe %s: %v", targetPath, err)
	}
	stop := func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}
	t.Cleanup(stop)
	waitForFile(t, ready, 5*time.Second)
	return cmd, stop
}

func TestWindowsLockFileExReleasedOnAbruptProcessKill(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	target := filepath.Join(dir, "sunbook.exe")
	ready := filepath.Join(dir, "lock-ready")

	cmd := exec.Command(self, "-test.run=^TestWindowsUpdaterHelperProcess$")
	cmd.Env = append(os.Environ(),
		"SUNBOOK_WIN_HELPER=hold-lock",
		"SUNBOOK_WIN_TARGET="+target,
		"SUNBOOK_WIN_READY="+ready,
	)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start lock holder: %v", err)
	}
	defer func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	waitForFile(t, ready, 5*time.Second)

	// While child holds the LockFileEx lock, parent must fail to acquire within a short timeout.
	shortCtx, cancel := context.WithTimeout(context.Background(), 120*time.Millisecond)
	err = withTargetLock(shortCtx, target, func() error { return nil })
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded while child holds lock, got %v", err)
	}

	// Force-kill child without running any defer; Windows kernel must release LockFileEx immediately.
	if err := cmd.Process.Kill(); err != nil {
		t.Fatalf("kill lock holder: %v", err)
	}
	_ = cmd.Wait()

	acqCtx, acqCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer acqCancel()
	acquired := false
	if err := withTargetLock(acqCtx, target, func() error {
		acquired = true
		return nil
	}); err != nil || !acquired {
		t.Fatalf("expected immediate lock acquisition after abrupt holder kill, acquired=%v err=%v", acquired, err)
	}
}

func TestWindowsReplaceRunningExecutableWithDetachedHelper(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	target := filepath.Join(dir, "sunbook.exe")
	staged := filepath.Join(dir, ".sunbook-update-new.exe")
	trailer := []byte("SUNBOOK_NEW_VERSION_TRAILER_V2")

	_, stopTarget := startRunningTargetExe(t, target)
	copyFile(t, self, staged, trailer)

	// Confirm direct os.Rename is genuinely blocked by Windows while target is executing.
	if directErr := os.Rename(staged, target); directErr == nil {
		t.Fatal("expected direct os.Rename onto a running Windows .exe to fail")
	}

	restoreHelper := setSwapHelperCommandForTest(self, []string{"-test.run=^TestWindowsUpdaterHelperProcess$", "--", SwapHelperArg})
	defer restoreHelper()

	if err := defaultRenameBinary(staged, target); err != nil {
		t.Fatalf("defaultRenameBinary on running .exe failed: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("read replaced target: %v", err)
	}
	if !bytes.HasSuffix(got, trailer) {
		t.Fatal("target executable was not replaced with staged payload")
	}
	if fileExists(swapJournalPath(target)) {
		t.Fatal("swap journal was not removed after successful replacement")
	}

	// Stop the old running process and verify stale .old.* backup is swept cleanly.
	stopTarget()
	cleanupStaleOldBackups(target)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".sunbook.exe.old.") {
			t.Fatalf("stale backup %s remained after old process exited", entry.Name())
		}
	}
}

func TestWindowsSwapInterruptedBetweenRenamesRecovers(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	trailer := []byte("SUNBOOK_RECOVERED_V2_TRAILER")

	t.Run("completes replacement when verified staged binary exists", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "sunbook.exe")
		staged := filepath.Join(dir, ".sunbook-update-rec1.exe")
		_, stopTarget := startRunningTargetExe(t, target)
		defer stopTarget()
		copyFile(t, self, staged, trailer)
		if directErr := os.Rename(staged, target); directErr == nil {
			t.Fatal("expected direct os.Rename onto running target exe to fail")
		}

		// Simulate abrupt interruption right after rename 1 (target -> backup)
		// and before rename 2 (staged -> target).
		prevHook := afterFirstRenameHook
		afterFirstRenameHook = func(j swapJournal) error {
			return errors.New("simulated crash between rename 1 and rename 2")
		}
		err := defaultRenameBinary(staged, target)
		afterFirstRenameHook = prevHook
		if err == nil || !strings.Contains(err.Error(), "simulated crash") {
			t.Fatalf("expected simulated crash error, got %v", err)
		}
		if fileExists(target) {
			t.Fatal("expected target to be missing immediately after simulated interruption between renames")
		}
		if !fileExists(swapJournalPath(target)) {
			t.Fatal("expected swap journal to remain on disk after interruption")
		}

		// Recovery (also invoked automatically by ResolveTargetBinary) must
		// finish moving verified staged -> target and remove the journal.
		u := Updater{ExecutablePath: target}
		if _, err := u.ResolveTargetBinary(); err != nil {
			t.Fatalf("ResolveTargetBinary failed to recover pending swap: %v", err)
		}
		got, err := os.ReadFile(target)
		if err != nil || !bytes.HasSuffix(got, trailer) {
			t.Fatalf("expected target to contain recovered staged binary, err=%v", err)
		}
		if fileExists(swapJournalPath(target)) {
			t.Fatal("swap journal remained after recovery")
		}
	})

	t.Run("restores backup when staged binary is missing after interruption", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "sunbook.exe")
		staged := filepath.Join(dir, ".sunbook-update-rec2.exe")
		_, stopTarget := startRunningTargetExe(t, target)
		defer stopTarget()
		origSum, err := sha256FileHex(target)
		if err != nil {
			t.Fatal(err)
		}
		copyFile(t, self, staged, trailer)
		if directErr := os.Rename(staged, target); directErr == nil {
			t.Fatal("expected direct os.Rename onto running target exe to fail")
		}

		prevHook := afterFirstRenameHook
		afterFirstRenameHook = func(j swapJournal) error {
			return errors.New("simulated crash between rename 1 and rename 2")
		}
		_ = defaultRenameBinary(staged, target)
		afterFirstRenameHook = prevHook

		// Remove staged binary before recovery so recovery must restore backup -> target.
		if err := os.Remove(staged); err != nil {
			t.Fatal(err)
		}
		if err := RecoverPendingSwap(context.Background(), target); err != nil {
			t.Fatalf("RecoverPendingSwap failed to restore backup: %v", err)
		}
		if !fileMatchesSHA256(target, origSum) {
			t.Fatal("target was not restored to original backup executable")
		}
		if fileExists(swapJournalPath(target)) {
			t.Fatal("swap journal remained after backup restoration")
		}
	})
}

func TestWindowsDetachedSwapHelperSurvivesParentKill(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	target := filepath.Join(dir, "sunbook.exe")
	staged := filepath.Join(dir, ".sunbook-update-detached.exe")
	ready := filepath.Join(dir, "parent-helper-started")
	trailer := []byte("SUNBOOK_DETACHED_HELPER_V2")

	_, stopTarget := startRunningTargetExe(t, target)
	defer stopTarget()
	copyFile(t, self, staged, trailer)

	parent := exec.Command(self, "-test.run=^TestWindowsUpdaterHelperProcess$")
	parent.Env = append(os.Environ(),
		"SUNBOOK_WIN_HELPER=parent-launch-and-stall",
		"SUNBOOK_WIN_HELPER_EXE="+self,
		"SUNBOOK_WIN_TARGET="+target,
		"SUNBOOK_WIN_STAGED="+staged,
		"SUNBOOK_WIN_READY="+ready,
		"SUNBOOK_WIN_SWAP_DELAY_MS=250",
	)
	if err := parent.Start(); err != nil {
		t.Fatalf("start parent updater process: %v", err)
	}
	waitForFile(t, ready, 5*time.Second)

	// Abruptly terminate the parent updater while the detached helper is delayed mid-swap.
	if err := parent.Process.Kill(); err != nil {
		t.Fatalf("kill parent updater: %v", err)
	}
	_ = parent.Wait()

	// The detached helper must survive parent termination and finish replacing target.
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(target); err == nil && bytes.HasSuffix(data, trailer) && !fileExists(swapJournalPath(target)) {
			// Ensure the detached helper has released the swap lock before TempDir cleanup.
			lockCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = withLockFile(lockCtx, swapLockPath(target), func() error { return nil })
			cancel()
			time.Sleep(50 * time.Millisecond)
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatalf("detached helper did not finish replacing %s after parent termination (targetExists=%v journalExists=%v)",
		target, fileExists(target), fileExists(swapJournalPath(target)))
}

func TestWindowsSwapPropagatesRollbackError(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "sunbook.exe")
	staged := filepath.Join(dir, ".sunbook-update-rb.exe")
	if err := os.WriteFile(target, []byte("old-exe"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staged, []byte("new-exe"), 0755); err != nil {
		t.Fatal(err)
	}

	prevForce := forceJournalSwapTest
	prevRename := swapRenameFn
	prevAttempts := swapRetryMaxAttempts
	forceJournalSwapTest = true
	swapRetryMaxAttempts = 1
	swapRenameFn = func(src, dst string) error {
		if src == target {
			return os.Rename(src, dst)
		}
		if src == staged {
			return errors.New("injected rename-2 failure")
		}
		if dst == target {
			return errors.New("injected rollback failure")
		}
		return os.Rename(src, dst)
	}
	t.Cleanup(func() {
		forceJournalSwapTest = prevForce
		swapRenameFn = prevRename
		swapRetryMaxAttempts = prevAttempts
	})

	err := defaultRenameBinary(staged, target)
	if err == nil {
		t.Fatal("expected error when both rename-2 and rollback fail")
	}
	if !strings.Contains(err.Error(), "injected rename-2 failure") || !strings.Contains(err.Error(), "injected rollback failure") {
		t.Fatalf("expected error to report both swap and rollback failures, got: %v", err)
	}
	if !fileExists(swapJournalPath(target)) {
		t.Fatal("expected swap journal to be retained after rollback failure for recovery")
	}

	// Restore real os.Rename and verify RecoverPendingSwap recovers cleanly.
	swapRenameFn = os.Rename
	forceJournalSwapTest = false
	if err := RecoverPendingSwap(context.Background(), target); err != nil {
		t.Fatalf("RecoverPendingSwap failed: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil || !bytes.Equal(got, []byte("new-exe")) {
		t.Fatalf("expected RecoverPendingSwap to finish replacing target, got (%q, %v)", got, err)
	}
}
