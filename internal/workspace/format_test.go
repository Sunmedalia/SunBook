package workspace

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sunbook/internal/config"
)

func TestWorkspaceFormatHelperProcess(t *testing.T) {
	mode := os.Getenv("SUNBOOK_WS_FMT_HELPER")
	if mode == "" {
		return
	}
	switch mode {
	case "upper":
		in, _ := io.ReadAll(os.Stdin)
		_, _ = io.WriteString(os.Stdout, strings.ToUpper(string(in)))
		os.Exit(0)
	case "exit2":
		in, _ := io.ReadAll(os.Stdin)
		_, _ = io.WriteString(os.Stdout, strings.ToUpper(string(in)))
		os.Exit(2)
	case "literal":
		// Echo the last CLI arg verbatim to prove no shell expansion occurs.
		if len(os.Args) > 0 {
			_, _ = io.WriteString(os.Stdout, os.Args[len(os.Args)-1])
		}
		os.Exit(0)
	case "sleep":
		time.Sleep(10 * time.Second)
		os.Exit(0)
	}
	os.Exit(1)
}

func TestLocalBackendFormatExternalSuccessAndCustomExitCode(t *testing.T) {
	dir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	baseArgs := []string{"-test.run=^TestWorkspaceFormatHelperProcess$"}

	b := NewLocalBackend()
	res, err := b.FormatExternal(context.Background(), FormatRequest{
		Root:       dir,
		Filename:   filepath.Join(dir, "a.txt"),
		Content:    "hello\n",
		Command:    exe,
		Args:       baseArgs,
		Env:        map[string]string{"SUNBOOK_WS_FMT_HELPER": "upper"},
		TimeoutSec: 5,
	})
	if err != nil {
		t.Fatalf("FormatExternal failed: %v", err)
	}
	if res.Output != "HELLO\n" || !res.Changed || res.NotFound || res.ExitCode != 0 {
		t.Fatalf("unexpected FormatResult: %+v", res)
	}

	// Custom exit code allowed.
	res2, err := b.FormatExternal(context.Background(), FormatRequest{
		Root:      dir,
		Content:   "abc",
		Command:   exe,
		Args:      baseArgs,
		Env:       map[string]string{"SUNBOOK_WS_FMT_HELPER": "exit2"},
		ExitCodes: []int{0, 2},
	})
	if err != nil || res2.Output != "ABC" || res2.ExitCode != 2 {
		t.Fatalf("expected allowed exit code 2 to succeed, got (%+v, %v)", res2, err)
	}

	// Shell metacharacters must be passed literally without shell expansion.
	res3, err := b.FormatExternal(context.Background(), FormatRequest{
		Root:    dir,
		Content: "",
		Command: exe,
		Args:    append(append([]string(nil), baseArgs...), "--", "$(id);echo_pwn"),
		Env:     map[string]string{"SUNBOOK_WS_FMT_HELPER": "literal"},
	})
	if err != nil || res3.Output != "$(id);echo_pwn" {
		t.Fatalf("expected literal arg without shell expansion, got (%+v, %v)", res3, err)
	}
}

func TestLocalBackendFormatExternalNotFoundTimeoutCancelAndValidation(t *testing.T) {
	b := NewLocalBackend()
	dir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	baseArgs := []string{"-test.run=^TestWorkspaceFormatHelperProcess$"}

	// Missing binary returns NotFound=true, err=nil.
	res, err := b.FormatExternal(context.Background(), FormatRequest{
		Root:    dir,
		Content: "x",
		Command: "definitely-nonexistent-sunbook-formatter-xyz",
	})
	if err != nil || !res.NotFound {
		t.Fatalf("expected NotFound=true and nil err, got (%+v, %v)", res, err)
	}

	// Control character in command rejected before exec.
	if _, err := b.FormatExternal(context.Background(), FormatRequest{
		Root:    dir,
		Content: "x",
		Command: "cat\n",
	}); err == nil {
		t.Fatal("expected validation error for newline in command")
	}

	// Input size cap enforced.
	oversize := strings.Repeat("a", config.MaxFormatterIOBytes+1)
	if _, err := b.FormatExternal(context.Background(), FormatRequest{
		Root:    dir,
		Content: oversize,
		Command: exe,
		Args:    baseArgs,
	}); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Fatalf("expected input size limit error, got %v", err)
	}

	// Timeout kills sleeping formatter cleanly.
	if _, err := b.FormatExternal(context.Background(), FormatRequest{
		Root:       dir,
		Content:    "x",
		Command:    exe,
		Args:       baseArgs,
		Env:        map[string]string{"SUNBOOK_WS_FMT_HELPER": "sleep"},
		TimeoutSec: 1,
	}); err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("expected timeout error, got %v", err)
	}

	// Parent context cancellation terminates sleeping formatter promptly and returns context.Canceled.
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(150 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	_, err = b.FormatExternal(ctx, FormatRequest{
		Root:       dir,
		Content:    "x",
		Command:    exe,
		Args:       baseArgs,
		Env:        map[string]string{"SUNBOOK_WS_FMT_HELPER": "sleep"},
		TimeoutSec: 10,
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled on cancel, got %v", err)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("canceled formatter took too long to terminate: %v", elapsed)
	}
}
