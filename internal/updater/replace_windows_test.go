//go:build windows

package updater

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestWindowsDefaultRenameBinaryRollbackAndCleanup(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "sunbook.exe")
	staged := filepath.Join(dir, ".sunbook-update-1.exe")
	stale := filepath.Join(dir, ".sunbook.exe.old.12345.1")

	if err := os.WriteFile(target, []byte("old-exe"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stale, []byte("stale-backup"), 0755); err != nil {
		t.Fatal(err)
	}

	// Missing staged file must fail and keep target intact (rollback path).
	if err := defaultRenameBinary(filepath.Join(dir, "missing.exe"), target); err == nil {
		t.Fatal("expected error when staged binary is missing")
	}
	if got, err := os.ReadFile(target); err != nil || !bytes.Equal(got, []byte("old-exe")) {
		t.Fatalf("target should be intact after failed rename, got (%q, %v)", got, err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("expected stale backup %s to be cleaned up", stale)
	}

	// Direct replace succeeds cleanly.
	if err := os.WriteFile(staged, []byte("new-exe"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := defaultRenameBinary(staged, target); err != nil {
		t.Fatalf("defaultRenameBinary failed: %v", err)
	}
	if got, err := os.ReadFile(target); err != nil || !bytes.Equal(got, []byte("new-exe")) {
		t.Fatalf("target not replaced, got (%q, %v)", got, err)
	}
}
