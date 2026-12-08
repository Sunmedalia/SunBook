package updater

import (
	"context"
	"sync"
)

// SwapHelperArg is the internal CLI flag dispatched early by cmd/sunbook when
// executing a crash-recoverable binary swap in an independent helper process
// on Windows.
const SwapHelperArg = "--internal-updater-swap"

var (
	swapHelperMu      sync.RWMutex
	swapHelperEnabled bool
	swapHelperExec    string
	swapHelperArgs    []string
)

// EnableSwapHelper registers the current executable (with SwapHelperArg) as the
// detached swap helper for in-use binary replacement on Windows.
func EnableSwapHelper() {
	swapHelperMu.Lock()
	swapHelperEnabled = true
	swapHelperExec = ""
	swapHelperArgs = nil
	swapHelperMu.Unlock()
}

// setSwapHelperCommandForTest overrides the helper binary and prefix arguments
// used to execute swap journals in tests.
func setSwapHelperCommandForTest(exe string, args []string) func() {
	swapHelperMu.Lock()
	prevEnabled := swapHelperEnabled
	prevExec := swapHelperExec
	prevArgs := swapHelperArgs
	swapHelperEnabled = true
	swapHelperExec = exe
	swapHelperArgs = append([]string(nil), args...)
	swapHelperMu.Unlock()
	return func() {
		swapHelperMu.Lock()
		swapHelperEnabled = prevEnabled
		swapHelperExec = prevExec
		swapHelperArgs = prevArgs
		swapHelperMu.Unlock()
	}
}

// RunSwapHelper executes a persisted swap journal from an independent helper
// process (invoked with SwapHelperArg <journalPath> [resultPath]).
func RunSwapHelper(args []string) error {
	return runSwapHelperPlatform(args)
}

// RecoverPendingSwap checks for an unfinished swap journal for targetPath and
// either completes the verified replacement or restores the backup executable.
func RecoverPendingSwap(ctx context.Context, targetPath string) error {
	return recoverPendingSwap(ctx, targetPath)
}
