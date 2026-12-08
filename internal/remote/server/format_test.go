package server

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"sunbook/internal/remote/protocol"
	"sunbook/internal/workspace"
)

func TestServerFormatHelperProcess(t *testing.T) {
	mode := os.Getenv("SUNBOOK_SRV_FMT_HELPER")
	if mode == "" {
		return
	}
	if mode == "sleep_mark" {
		if started := os.Getenv("SUNBOOK_SRV_FMT_STARTED"); started != "" {
			_ = os.WriteFile(started, []byte("started"), 0o644)
		}
		time.Sleep(10 * time.Second)
		if finished := os.Getenv("SUNBOOK_SRV_FMT_FINISHED"); finished != "" {
			_ = os.WriteFile(finished, []byte("finished"), 0o644)
		}
		os.Exit(0)
	}
	os.Exit(1)
}

func TestServerFormatExternalCancelTerminatesSubprocessAndEarlyCancelRace(t *testing.T) {
	dir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	startedFile := filepath.Join(dir, "started.flag")
	finishedFile := filepath.Join(dir, "finished.flag")

	local := workspace.NewLocalBackend()
	sessionCtx, sessionCancel := context.WithCancel(context.Background())
	defer sessionCancel()
	cs := &clientSession{
		ctx:             sessionCtx,
		cancel:          sessionCancel,
		formats:         make(map[uint64]context.CancelFunc),
		canceledFormats: make(map[uint64]struct{}),
	}

	// 1. In-flight cancellation must terminate the server handler & subprocess promptly.
	done := make(chan error, 1)
	start := time.Now()
	go func() {
		_, runErr := cs.formatExternal(sessionCtx, local, protocol.FormatExternalParams{
			FormatID: 42,
			FormatRequest: workspace.FormatRequest{
				Root:       dir,
				Filename:   filepath.Join(dir, "a.py"),
				Content:    "x = 1\n",
				Command:    exe,
				Args:       []string{"-test.run=^TestServerFormatHelperProcess$"},
				Env:        map[string]string{"SUNBOOK_SRV_FMT_HELPER": "sleep_mark", "SUNBOOK_SRV_FMT_STARTED": startedFile, "SUNBOOK_SRV_FMT_FINISHED": finishedFile},
				TimeoutSec: 10,
			},
		})
		done <- runErr
	}()

	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, statErr := os.Stat(startedFile); statErr == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("server formatter subprocess never started")
		}
		time.Sleep(15 * time.Millisecond)
	}

	cs.cancelFormat(42)
	select {
	case runErr := <-done:
		if !errors.Is(runErr, context.Canceled) {
			t.Fatalf("expected context.Canceled from canceled server formatExternal, got %v", runErr)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("server formatExternal handler did not stop after cancelFormat")
	}
	if elapsed := time.Since(start); elapsed > 4*time.Second {
		t.Fatalf("server formatExternal took too long after cancel: %v", elapsed)
	}
	if _, err := os.Stat(finishedFile); err == nil {
		t.Fatal("canceled formatter subprocess ran to completion instead of being killed")
	}

	// 2. Early-cancel race: cancel arrives before formatExternal registers -> immediate cancel without spawning.
	earlyStarted := filepath.Join(dir, "early_started.flag")
	cs.cancelFormat(99)
	_, err = cs.formatExternal(sessionCtx, local, protocol.FormatExternalParams{
		FormatID: 99,
		FormatRequest: workspace.FormatRequest{
			Root:       dir,
			Filename:   filepath.Join(dir, "a.py"),
			Content:    "x = 1\n",
			Command:    exe,
			Args:       []string{"-test.run=^TestServerFormatHelperProcess$"},
			Env:        map[string]string{"SUNBOOK_SRV_FMT_HELPER": "sleep_mark", "SUNBOOK_SRV_FMT_STARTED": earlyStarted},
			TimeoutSec: 10,
		},
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled for pre-canceled formatID, got %v", err)
	}
	if _, err := os.Stat(earlyStarted); err == nil {
		t.Fatal("pre-canceled formatExternal spawned subprocess")
	}
}
