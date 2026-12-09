//go:build linux

package plugin

import (
	"fmt"
	"os"
	"os/exec"
	"sync"
	"syscall"

	"github.com/landlock-lsm/go-landlock/landlock"
	llsys "github.com/landlock-lsm/go-landlock/landlock/syscall"
)

var (
	linuxABIOne sync.Once
	linuxABI    int
)

func init() {
	// Any SunBook binary (including test binaries) automatically serves as the
	// unprivileged Landlock re-exec helper before main() or testing.Main() runs.
	if len(os.Args) >= 3 && os.Args[1] == sandboxExecArg {
		if err := runLinuxSandboxExec(os.Args[2]); err != nil {
			fmt.Fprintln(os.Stderr, "sunbook linux sandbox:", err)
			os.Exit(126)
		}
		os.Exit(0)
	}
}

func detectedLandlockABI() int {
	linuxABIOne.Do(func() {
		if v, err := llsys.LandlockGetABIVersion(); err == nil && v > 0 {
			linuxABI = v
		}
	})
	return linuxABI
}

func platformIsolationDescription(m Manifest) string {
	return linuxIsolationDescription(detectedLandlockABI(), m)
}

func FileAccessDescription() string {
	return linuxFileAccessDescription(detectedLandlockABI())
}

// HasOSSandbox reports whether the host enforces an OS-level filesystem sandbox.
func HasOSSandbox() bool {
	return detectedLandlockABI() >= 1
}

func isolatedCommand(entry Entry, executable string, args []string, scratch string) (*exec.Cmd, error) {
	if detectedLandlockABI() < 1 {
		return exec.Command(executable, args...), nil
	}
	self, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("locate sunbook executable for Landlock sandbox: %w", err)
	}
	policy := buildLinuxSandboxPolicy(entry, executable, args, scratch)
	encoded, err := policy.encode()
	if err != nil {
		return nil, err
	}
	return exec.Command(self, sandboxExecArg, encoded), nil
}

func runLinuxSandboxExec(encoded string) error {
	policy, err := decodeLinuxSandboxPolicy(encoded)
	if err != nil {
		return err
	}
	if err := applyLinuxLandlock(policy); err != nil {
		return err
	}
	return syscall.Exec(policy.ExecPath, policy.Argv, os.Environ())
}

func applyLinuxLandlock(policy linuxSandboxPolicy) error {
	abi := detectedLandlockABI()
	if abi < 1 {
		return fmt.Errorf("kernel Landlock ABI unavailable")
	}
	var fsRules []landlock.Rule
	if len(policy.RODirs) > 0 {
		fsRules = append(fsRules, landlock.RODirs(policy.RODirs...).IgnoreIfMissing())
	}
	if len(policy.ROFiles) > 0 {
		fsRules = append(fsRules, landlock.ROFiles(policy.ROFiles...).IgnoreIfMissing())
	}
	if len(policy.RWDirs) > 0 {
		fsRules = append(fsRules, landlock.RWDirs(policy.RWDirs...).WithRefer().IgnoreIfMissing())
	}
	if len(policy.RWFiles) > 0 {
		fsRules = append(fsRules, landlock.RWFiles(policy.RWFiles...).IgnoreIfMissing())
	}
	if err := landlock.V11.BestEffort().RestrictPaths(fsRules...); err != nil {
		return fmt.Errorf("apply Landlock filesystem rules: %w", err)
	}
	if !policy.AllowNetwork && abi >= 4 {
		if err := landlock.V11.BestEffort().RestrictNet(); err != nil {
			return fmt.Errorf("apply Landlock network rules: %w", err)
		}
	}
	if abi >= 6 {
		if err := landlock.V11.BestEffort().RestrictScoped(); err != nil {
			return fmt.Errorf("apply Landlock IPC scope rules: %w", err)
		}
	}
	return nil
}
