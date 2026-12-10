package editor

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRenameWithBackoff(t *testing.T) {
	transient := errors.New("sharing violation")
	permanent := errors.New("not found")
	delays := []time.Duration{10 * time.Millisecond, 25 * time.Millisecond, 50 * time.Millisecond}

	// Succeeds after 2 transient retries.
	attempts := 0
	var slept []time.Duration
	err := renameWithBackoff("a", "b",
		func(_, _ string) error {
			attempts++
			if attempts < 3 {
				return transient
			}
			return nil
		},
		func(e error) bool { return errors.Is(e, transient) },
		delays,
		func(d time.Duration) { slept = append(slept, d) },
	)
	if err != nil || attempts != 3 || len(slept) != 2 {
		t.Fatalf("transient recovery failed: err=%v attempts=%d slept=%v", err, attempts, slept)
	}

	// Permanent error stops immediately without sleeping.
	attempts = 0
	slept = nil
	err = renameWithBackoff("a", "b",
		func(_, _ string) error {
			attempts++
			return permanent
		},
		func(e error) bool { return errors.Is(e, transient) },
		delays,
		func(d time.Duration) { slept = append(slept, d) },
	)
	if !errors.Is(err, permanent) || attempts != 1 || len(slept) != 0 {
		t.Fatalf("permanent error should not retry: err=%v attempts=%d slept=%v", err, attempts, slept)
	}

	// Exhausted retries returns final transient error.
	attempts = 0
	slept = nil
	err = renameWithBackoff("a", "b",
		func(_, _ string) error {
			attempts++
			return transient
		},
		func(e error) bool { return errors.Is(e, transient) },
		delays,
		func(d time.Duration) { slept = append(slept, d) },
	)
	if !errors.Is(err, transient) || attempts != 4 || len(slept) != 3 {
		t.Fatalf("exhausted retry mismatch: err=%v attempts=%d slept=%v", err, attempts, slept)
	}
}

func TestInspectDiskMetadataFullAndReplacement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, []byte("first"), 0600); err != nil {
		t.Fatal(err)
	}
	first, err := InspectDisk(path, DiskState{}, true)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("other"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	poll, err := InspectDisk(path, first, false)
	if err != nil {
		t.Fatal(err)
	}
	if poll.Hash != first.Hash {
		t.Fatal("metadata poll read unchanged metadata")
	}
	full, err := InspectDisk(path, first, true)
	if err != nil {
		t.Fatal(err)
	}
	if full.Hash == first.Hash {
		t.Fatal("full check missed modified content")
	}
	replacement := path + ".new"
	if err := os.WriteFile(replacement, []byte("third"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(replacement, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	replaced, err := InspectDisk(path, full, false)
	if err != nil {
		t.Fatal(err)
	}
	if replaced.SameMetadata(full) || replaced.Hash == full.Hash {
		t.Fatal("identity replacement was missed")
	}
}
