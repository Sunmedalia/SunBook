//go:build windows

package updater

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

type swapJournal struct {
	TargetPath   string `json:"targetPath"`
	StagedPath   string `json:"stagedPath"`
	BackupPath   string `json:"backupPath"`
	StagedSHA256 string `json:"stagedSHA256"`
	BackupSHA256 string `json:"backupSHA256"`
}

type swapResult struct {
	OK  bool   `json:"ok"`
	Err string `json:"err,omitempty"`
}

var (
	swapRenameFn         = os.Rename
	forceJournalSwapTest = false
	afterFirstRenameHook func(swapJournal) error
	afterHelperStartHook func(cmd *exec.Cmd, journalPath string)
	swapRetryMaxAttempts = 20
	swapRetryInterval    = 50 * time.Millisecond
)

func swapJournalPath(targetPath string) string {
	return filepath.Join(filepath.Dir(targetPath), "."+filepath.Base(targetPath)+".swap.json")
}

func cleanupStaleOldBackups(targetPath string) {
	dir := filepath.Dir(targetPath)
	oldPrefix := "." + filepath.Base(targetPath) + ".old."
	if entries, err := os.ReadDir(dir); err == nil {
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), oldPrefix) {
				_ = os.Remove(filepath.Join(dir, entry.Name()))
			}
		}
	}
}

func writeJSONAtomic(path string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".sunbook-swap-tmp-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func readSwapJournal(path string) (swapJournal, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return swapJournal{}, err
	}
	var j swapJournal
	if err := json.Unmarshal(data, &j); err != nil {
		return swapJournal{}, fmt.Errorf("parse swap journal %s: %w", path, err)
	}
	if j.TargetPath == "" || j.StagedPath == "" || j.BackupPath == "" {
		return swapJournal{}, fmt.Errorf("incomplete swap journal %s", path)
	}
	return j, nil
}

func isTransientWinFileErr(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, windows.ERROR_ACCESS_DENIED) ||
		errors.Is(err, windows.ERROR_SHARING_VIOLATION) ||
		errors.Is(err, windows.ERROR_LOCK_VIOLATION)
}

func renameWithRetry(ctx context.Context, src, dst string) error {
	attempts := max(1, swapRetryMaxAttempts)
	interval := swapRetryInterval
	if interval <= 0 {
		interval = 20 * time.Millisecond
	}
	var lastErr error
	for i := 0; i < attempts; i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := swapRenameFn(src, dst)
		if err == nil {
			return nil
		}
		lastErr = err
		if os.IsNotExist(err) || !isTransientWinFileErr(err) {
			return err
		}
		if i+1 < attempts {
			if waitErr := sleepWithContext(ctx, interval); waitErr != nil {
				return waitErr
			}
		}
	}
	return lastErr
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func fileMatchesSHA256(path, want string) bool {
	if want == "" {
		return false
	}
	got, err := sha256FileHex(path)
	return err == nil && strings.EqualFold(got, want)
}

func defaultRenameBinary(stagedPath, targetPath string) error {
	ctx := context.Background()
	cleanupStaleOldBackups(targetPath)
	if err := recoverPendingSwap(ctx, targetPath); err != nil {
		return err
	}

	// Fast path: when targetPath is not currently mapped by a running process,
	// os.Rename replaces it atomically in a single syscall without leaving a
	// journal or backup file.
	if !forceJournalSwapTest {
		if err := swapRenameFn(stagedPath, targetPath); err == nil {
			return nil
		} else if os.IsNotExist(err) {
			return err
		}
	}

	// Running Windows executables cannot be overwritten in place, so perform a
	// journaled two-phase swap (ideally inside an independent detached helper
	// process that survives parent exit/termination) with explicit rollback
	// error reporting and crash recovery.
	stagedSum, err := sha256FileHex(stagedPath)
	if err != nil {
		return err
	}
	backupSum, err := sha256FileHex(targetPath)
	if err != nil {
		return err
	}

	dir := filepath.Dir(targetPath)
	base := filepath.Base(targetPath)
	backupPath := filepath.Join(dir, fmt.Sprintf(".%s.old.%d.%d", base, os.Getpid(), time.Now().UnixNano()))
	journalPath := swapJournalPath(targetPath)
	j := swapJournal{
		TargetPath:   targetPath,
		StagedPath:   stagedPath,
		BackupPath:   backupPath,
		StagedSHA256: stagedSum,
		BackupSHA256: backupSum,
	}
	if err := writeJSONAtomic(journalPath, j); err != nil {
		return fmt.Errorf("persist swap journal %s: %w", journalPath, err)
	}

	if helperExe, helperArgs, ok := resolveSwapHelperCommand(); ok {
		return runDetachedSwapHelper(ctx, helperExe, helperArgs, journalPath, j)
	}
	return executeSwapJournal(ctx, journalPath, false)
}

func resolveSwapHelperCommand() (exe string, prefixArgs []string, ok bool) {
	swapHelperMu.RLock()
	enabled := swapHelperEnabled
	customExe := swapHelperExec
	customArgs := append([]string(nil), swapHelperArgs...)
	swapHelperMu.RUnlock()
	if !enabled {
		return "", nil, false
	}
	if customExe != "" {
		return customExe, customArgs, true
	}
	self, err := os.Executable()
	if err != nil || self == "" {
		return "", nil, false
	}
	return self, []string{SwapHelperArg}, true
}

func startDetachedSwapCommand(exe string, args []string) (*exec.Cmd, error) {
	baseFlags := uint32(windows.CREATE_NEW_PROCESS_GROUP | windows.DETACHED_PROCESS | windows.CREATE_NO_WINDOW)
	cmd := exec.Command(exe, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: baseFlags | windows.CREATE_BREAKAWAY_FROM_JOB,
	}
	if err := cmd.Start(); err != nil {
		// Retry without CREATE_BREAKAWAY_FROM_JOB when the current Job Object
		// does not grant breakaway permission.
		cmd = exec.Command(exe, args...)
		cmd.SysProcAttr = &syscall.SysProcAttr{
			CreationFlags: baseFlags,
		}
		if err2 := cmd.Start(); err2 != nil {
			return nil, err2
		}
	}
	return cmd, nil
}

func runDetachedSwapHelper(ctx context.Context, helperExe string, prefixArgs []string, journalPath string, j swapJournal) error {
	resultPath := filepath.Join(filepath.Dir(journalPath), fmt.Sprintf(".%s.swap-result.%d.%d.json", filepath.Base(j.TargetPath), os.Getpid(), time.Now().UnixNano()))
	defer os.Remove(resultPath)

	args := append(append([]string(nil), prefixArgs...), journalPath, resultPath)
	cmd, err := startDetachedSwapCommand(helperExe, args)
	if err != nil {
		// Fall back to in-process journal execution if helper launch fails
		// before touching targetPath.
		return executeSwapJournal(ctx, journalPath, false)
	}
	if afterHelperStartHook != nil {
		afterHelperStartHook(cmd, journalPath)
	}

	waitDone := make(chan error, 1)
	go func() {
		waitDone <- cmd.Wait()
	}()

	waitTimer := time.NewTimer(20 * time.Second)
	defer waitTimer.Stop()
	var waitErr error
	select {
	case waitErr = <-waitDone:
	case <-ctx.Done():
		return ctx.Err()
	case <-waitTimer.C:
		return fmt.Errorf("timed out waiting for detached swap helper for %s", j.TargetPath)
	}

	if data, readErr := os.ReadFile(resultPath); readErr == nil {
		var res swapResult
		if json.Unmarshal(data, &res) == nil {
			if res.OK {
				return nil
			}
			if res.Err != "" {
				return errors.New(res.Err)
			}
		}
	}

	// Helper exited without writing a result (e.g. terminated mid-swap):
	// recover directly from the journal and verify whether targetPath reached
	// the staged version.
	if recErr := recoverPendingSwap(ctx, j.TargetPath); recErr != nil {
		if waitErr != nil {
			return fmt.Errorf("swap helper failed (%v) and recovery failed: %w", waitErr, recErr)
		}
		return recErr
	}
	if fileMatchesSHA256(j.TargetPath, j.StagedSHA256) {
		return nil
	}
	if waitErr != nil {
		return fmt.Errorf("swap helper exited without completing replacement (previous executable intact): %w", waitErr)
	}
	return fmt.Errorf("swap helper exited without completing replacement of %s", j.TargetPath)
}

func runSwapHelperPlatform(args []string) error {
	if len(args) < 1 || strings.TrimSpace(args[0]) == "" {
		return errors.New("swap helper requires journal path")
	}
	journalPath := args[0]
	var resultPath string
	if len(args) >= 2 {
		resultPath = args[1]
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	err := executeSwapJournal(ctx, journalPath, false)
	if resultPath != "" {
		res := swapResult{OK: err == nil}
		if err != nil {
			res.Err = err.Error()
		}
		_ = writeJSONAtomic(resultPath, res)
	}
	return err
}

func recoverPendingSwap(ctx context.Context, targetPath string) error {
	if targetPath == "" {
		return nil
	}
	journalPath := swapJournalPath(targetPath)
	if _, err := os.Stat(journalPath); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	return executeSwapJournal(ctx, journalPath, true)
}

func stagedReferencedByJournal(targetPath, stagedPath string) bool {
	if targetPath == "" || stagedPath == "" {
		return false
	}
	j, err := readSwapJournal(swapJournalPath(targetPath))
	if err != nil {
		return false
	}
	return strings.EqualFold(filepath.Clean(j.StagedPath), filepath.Clean(stagedPath))
}

func executeSwapJournal(ctx context.Context, journalPath string, recovering bool) error {
	initial, err := readSwapJournal(journalPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}

	return withLockFile(ctx, swapLockPath(initial.TargetPath), func() error {
		// Re-read journal under swap lock in case an active detached helper
		// already finished and removed it while we waited for the lock.
		j, err := readSwapJournal(journalPath)
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}

		targetExists := fileExists(j.TargetPath)
		backupExists := fileExists(j.BackupPath)
		stagedExists := fileExists(j.StagedPath)

		// State 3/4: Both target and backup exist (crash after rename 2 or rollback,
		// before journal removal).
		if targetExists && backupExists {
			if fileMatchesSHA256(j.TargetPath, j.StagedSHA256) {
				_ = os.Remove(journalPath)
				_ = os.Remove(j.BackupPath)
				return nil
			}
			if fileMatchesSHA256(j.TargetPath, j.BackupSHA256) {
				_ = os.Remove(journalPath)
				return nil
			}
			_ = os.Remove(journalPath)
			return nil
		}

		// State 1: Target exists and backup does not yet exist.
		if targetExists && !backupExists {
			if fileMatchesSHA256(j.TargetPath, j.StagedSHA256) {
				_ = os.Remove(journalPath)
				return nil
			}
			if !stagedExists {
				_ = os.Remove(journalPath)
				if recovering {
					return nil
				}
				return fmt.Errorf("staged executable %s is missing", j.StagedPath)
			}
			if !fileMatchesSHA256(j.StagedPath, j.StagedSHA256) {
				_ = os.Remove(journalPath)
				if recovering {
					return nil
				}
				return fmt.Errorf("staged executable %s failed SHA-256 verification before swap", j.StagedPath)
			}
			if err := renameWithRetry(ctx, j.TargetPath, j.BackupPath); err != nil {
				_ = os.Remove(journalPath)
				return fmt.Errorf("move active executable %s to backup %s: %w", j.TargetPath, j.BackupPath, err)
			}
			if afterFirstRenameHook != nil {
				if hookErr := afterFirstRenameHook(j); hookErr != nil {
					return hookErr
				}
			}
			targetExists = false
			backupExists = true
		}

		// State 2: Target is missing while backup exists (either directly after
		// rename 1, or recovering from an interruption between rename 1 and 2).
		if !targetExists && backupExists {
			var swapErr error
			if fileExists(j.StagedPath) && fileMatchesSHA256(j.StagedPath, j.StagedSHA256) {
				swapErr = renameWithRetry(ctx, j.StagedPath, j.TargetPath)
				if swapErr == nil {
					_ = os.Remove(journalPath)
					// Best-effort removal of old image; succeeds once older
					// process exits or is swept on the next update.
					_ = os.Remove(j.BackupPath)
					return nil
				}
			} else {
				swapErr = fmt.Errorf("staged executable %s missing or failed SHA-256 verification", j.StagedPath)
			}

			// Rename 2 failed (or staged is unavailable during recovery): restore
			// backup to targetPath and NEVER discard rollback errors.
			rbErr := renameWithRetry(ctx, j.BackupPath, j.TargetPath)
			if rbErr != nil {
				return fmt.Errorf("replace %s failed (%w); rollback from %s also failed (%v); recovery journal retained at %s", j.TargetPath, swapErr, j.BackupPath, rbErr, journalPath)
			}
			_ = os.Remove(journalPath)
			if recovering {
				return nil
			}
			return fmt.Errorf("replace %s failed (restored previous executable): %w", j.TargetPath, swapErr)
		}

		// State 5: Neither target nor backup exists.
		if stagedExists && fileMatchesSHA256(j.StagedPath, j.StagedSHA256) {
			if err := renameWithRetry(ctx, j.StagedPath, j.TargetPath); err != nil {
				return fmt.Errorf("recover missing %s from staged %s: %w", j.TargetPath, j.StagedPath, err)
			}
			_ = os.Remove(journalPath)
			return nil
		}
		return fmt.Errorf("cannot recover %s: neither backup %s nor verified staged binary %s exists", j.TargetPath, j.BackupPath, j.StagedPath)
	})
}
